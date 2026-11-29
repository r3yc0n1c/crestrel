package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/crestrel/crestrel/services/gateway/internal/canonical"
	"github.com/crestrel/crestrel/services/gateway/internal/config"
	"github.com/crestrel/crestrel/services/gateway/internal/pii"
	"github.com/crestrel/crestrel/services/gateway/internal/policy"
	"github.com/crestrel/crestrel/services/gateway/internal/replay"
	"github.com/crestrel/crestrel/services/gateway/internal/store"
)

func TestCORSStrictExactOriginAndAdminAuth(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := WithCORS("https://crestrel.vercel.app, https://demo.crestrel.io", inner)

	// Spoofed suffix domain must NOT be reflected.
	recBad := httptest.NewRecorder()
	reqBad := httptest.NewRequest(http.MethodGet, "/v1/runs", nil)
	reqBad.Header.Set("Origin", "https://crestrel.vercel.app.evil.com")
	h.ServeHTTP(recBad, reqBad)
	if recBad.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("spoofed origin leaked ACAO header: %q", recBad.Header().Get("Access-Control-Allow-Origin"))
	}

	// Exact configured origin succeeds.
	recOK := httptest.NewRecorder()
	reqOK := httptest.NewRequest(http.MethodGet, "/v1/runs", nil)
	reqOK.Header.Set("Origin", "https://demo.crestrel.io")
	h.ServeHTTP(recOK, reqOK)
	if recOK.Header().Get("Access-Control-Allow-Origin") != "https://demo.crestrel.io" {
		t.Fatalf("expected exact ACAO match, got %q", recOK.Header().Get("Access-Control-Allow-Origin"))
	}

	// Admin token gate rejects unauthorized requests.
	ctrl := NewControl(config.Config{AdminToken: "top-secret"}, nil, nil, nil, nil)
	protected := ctrl.RequireAdminAuth(inner)
	recUnauth := httptest.NewRecorder()
	protected.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodGet, "/v1/runs", nil))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without admin token, got %d", recUnauth.Code)
	}
}

func TestControlExecuteToolReplaySafetyAndApprovalArgs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st, err := store.New(ctx, config.LoadFromEnv().DatabaseURL)
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	defer st.Close()

	pol, err := config.LoadPolicy("../../../../deploy/policies/default.yaml")
	if err != nil {
		t.Fatalf("LoadPolicy: %v", err)
	}
	cfg := config.Config{DevReturnResumeToken: false}
	sc := pii.NewScanner("regex", []string{"EMAIL"}, nil)
	polEng := policy.NewEngine(pol, "hmac-test-secret", st)
	repEng := replay.NewEngine(st, sc, polEng, func(_ context.Context, r canonical.Request) (canonical.Response, error) {
		return canonical.Response{ID: "rep-1", Model: r.Model, Content: "replayed"}, nil
	}, ExecuteSandboxTool)
	ctrl := NewControl(cfg, st, sc, polEng, repEng)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/tools/execute", ctrl.ExecuteTool)
	mux.HandleFunc("POST /v1/approvals/{token}/resolve", ctrl.ResolveApproval)
	mux.HandleFunc("POST /v1/runs/{id}/fork", ctrl.ForkRun)

	// 1. replay_mode=true with no recorded execution must return 409 Conflict (never run live tool).
	recReplayMiss := httptest.NewRecorder()
	mux.ServeHTTP(recReplayMiss, httptest.NewRequest(http.MethodPost, "/v1/tools/execute", bytes.NewBufferString(`{
		"tenant_id":"t-ctrl","tool_name":"get_order","arguments":{"order_id":"ORD-999"},"replay_mode":true
	}`)))
	if recReplayMiss.Code != http.StatusConflict {
		t.Fatalf("expected 409 on replay miss, got %d: %s", recReplayMiss.Code, recReplayMiss.Body.String())
	}

	// 2. WRITE tool call suspends and MUST NOT return resume_token when DevReturnResumeToken=false.
	recWrite := httptest.NewRecorder()
	mux.ServeHTTP(recWrite, httptest.NewRequest(http.MethodPost, "/v1/tools/execute", bytes.NewBufferString(`{
		"tenant_id":"t-ctrl","tool_name":"write_refund","arguments":{"order_id":"ORD-4092","amount":149}
	}`)))
	if recWrite.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on WRITE tool, got %d: %s", recWrite.Code, recWrite.Body.String())
	}
	if strings.Contains(recWrite.Body.String(), "resume_token") {
		t.Fatalf("resume_token leaked to untrusted caller when DevReturnResumeToken=false: %s", recWrite.Body.String())
	}

	var writeBody struct {
		RunID string `json:"run_id"`
	}
	_ = json.Unmarshal(recWrite.Body.Bytes(), &writeBody)

	// 3. Cross-tenant access to same run_id via ExecuteTool must return 403 Forbidden.
	recTenant := httptest.NewRecorder()
	mux.ServeHTTP(recTenant, httptest.NewRequest(http.MethodPost, "/v1/tools/execute", bytes.NewBufferString(`{
		"run_id":"`+writeBody.RunID+`","tenant_id":"attacker-tenant","tool_name":"get_order","arguments":{"order_id":"ORD-4092"}
	}`)))
	if recTenant.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-tenant run access, got %d: %s", recTenant.Code, recTenant.Body.String())
	}

	// 4. DevReturnResumeToken=true issues token for operator resolve, preserving original tool_args.
	ctrlDev := NewControl(config.Config{DevReturnResumeToken: true}, st, sc, polEng, repEng)
	muxDev := http.NewServeMux()
	muxDev.HandleFunc("POST /v1/tools/execute", ctrlDev.ExecuteTool)
	muxDev.HandleFunc("POST /v1/approvals/{token}/resolve", ctrlDev.ResolveApproval)
	muxDev.HandleFunc("POST /v1/runs/{id}/fork", ctrlDev.ForkRun)

	recDevWrite := httptest.NewRecorder()
	muxDev.ServeHTTP(recDevWrite, httptest.NewRequest(http.MethodPost, "/v1/tools/execute", bytes.NewBufferString(`{
		"tenant_id":"t-ctrl","tool_name":"write_refund","arguments":{"order_id":"ORD-777"}
	}`)))
	var devBody struct {
		RunID       string `json:"run_id"`
		ResumeToken string `json:"resume_token"`
	}
	_ = json.Unmarshal(recDevWrite.Body.Bytes(), &devBody)
	if devBody.ResumeToken == "" {
		t.Fatalf("expected resume_token in dev mode")
	}

	recRes := httptest.NewRecorder()
	muxDev.ServeHTTP(recRes, httptest.NewRequest(http.MethodPost, "/v1/approvals/"+devBody.ResumeToken+"/resolve", bytes.NewBufferString(`{"decision":"approve","resolved_by":"sec-admin"}`)))
	if recRes.Code != http.StatusOK || !strings.Contains(recRes.Body.String(), "ORD-777") {
		t.Fatalf("expected resolved tool output preserving ORD-777 args (%d): %s", recRes.Code, recRes.Body.String())
	}

	// 5. Fork endpoint returns 201 Created.
	recFork := httptest.NewRecorder()
	muxDev.ServeHTTP(recFork, httptest.NewRequest(http.MethodPost, "/v1/runs/"+devBody.RunID+"/fork", bytes.NewBufferString(`{"step_seq":1}`)))
	if recFork.Code != http.StatusCreated {
		t.Fatalf("expected 201 on HTTP fork, got %d: %s", recFork.Code, recFork.Body.String())
	}
}
