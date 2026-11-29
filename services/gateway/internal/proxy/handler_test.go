package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crestrel/crestrel/services/gateway/internal/cache"
	"github.com/crestrel/crestrel/services/gateway/internal/config"
	"github.com/crestrel/crestrel/services/gateway/internal/pii"
	"github.com/crestrel/crestrel/services/gateway/internal/policy"
	"github.com/crestrel/crestrel/services/gateway/internal/store"
)

func TestEndToEndProxyPIIFallbackAndCache(t *testing.T) {
	var upstreamHits atomic.Int32
	var sawRawPII atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := upstreamHits.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b, _ := json.Marshal(body)
		if strings.Contains(string(b), "alice@secret.org") {
			sawRawPII.Store(true)
		}

		// Simulate invalid JSON on attempt 1 for json_schema trigger, then valid JSON on repair retry.
		if strings.Contains(string(b), "strict_schema_test") && n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "bad-1",
				"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": "not json"}}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "ok-1",
			"model":   "mock-3b",
			"choices": []map[string]any{{"finish_reason": "stop", "message": map[string]any{"content": `{"ok":true}`}}},
			"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 5},
		})
	}))
	defer upstream.Close()

	pol := config.DefaultPolicy()
	cfg := config.Config{UpstreamURL: upstream.URL}
	sc := pii.NewScanner("regex", []string{"EMAIL"}, nil)
	semCache := cache.NewSemanticCache(nil, cache.HashEmbedder{}, pol.Cache)
	polEng := policy.NewEngine(pol, "sec", nil)

	var st *store.Store
	if dbURL := os.Getenv("CRESTREL_DATABASE_URL"); dbURL != "" {
		st, _ = store.New(context.Background(), dbURL)
		if st != nil {
			defer st.Close()
		}
	}

	h := NewHandler(cfg, pol, st, sc, nil, semCache, polEng)
	defer h.Close()

	// 1. OpenAI request with PII + JSON schema triggers redaction and automatic repair retry.
	reqBody := `{
		"model": "mock-3b",
		"temperature": 0,
		"messages": [{"role": "user", "content": "strict_schema_test for alice@secret.org"}],
		"response_format": {"type": "json_schema", "json_schema": {"schema": {"type":"object","required":["ok"],"properties":{"ok":{"type":"boolean"}}}}}
	}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(reqBody))
	h.HandleOpenAIChat(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if sawRawPII.Load() {
		t.Fatalf("upstream observed unredacted PII!")
	}
	if rec.Header().Get("X-Crestrel-PII-Redactions") != "1" {
		t.Fatalf("expected 1 redaction header, got %q", rec.Header().Get("X-Crestrel-PII-Redactions"))
	}
	if upstreamHits.Load() != 2 {
		t.Fatalf("expected 2 upstream hits due to JSON schema repair retry, got %d", upstreamHits.Load())
	}

	// 2. Plain Anthropic request warms cache on call 1, then hits L1 cache on repeat without hitting upstream.
	anthBody := `{"model":"mock-3b","temperature":0,"max_tokens":64,"messages":[{"role":"user","content":"strict_schema_test for alice@secret.org"}]}`
	rec2a := httptest.NewRecorder()
	h.HandleAnthropicMessages(rec2a, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(anthBody)))
	if rec2a.Code != http.StatusOK || rec2a.Header().Get("X-Crestrel-Cache") != "MISS" {
		t.Fatalf("expected anthropic cache MISS on different specHash, got code=%d cache=%q", rec2a.Code, rec2a.Header().Get("X-Crestrel-Cache"))
	}

	rec2b := httptest.NewRecorder()
	h.HandleAnthropicMessages(rec2b, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(anthBody)))
	if rec2b.Code != http.StatusOK {
		t.Fatalf("anthropic cache hit failed %d: %s", rec2b.Code, rec2b.Body.String())
	}
	if !strings.HasPrefix(rec2b.Header().Get("X-Crestrel-Cache"), "HIT:") {
		t.Fatalf("expected cache hit header, got %q", rec2b.Header().Get("X-Crestrel-Cache"))
	}
	if upstreamHits.Load() != 3 {
		t.Fatalf("expected upstream hit count 3 after cache hit, got %d hits", upstreamHits.Load())
	}

	// 3. Same prompt WITH a json_schema must NOT hit plain-text cache (specHash isolation) and returns 502 if repair fails.
	badSchemaReq := `{
		"model": "mock-3b",
		"temperature": 0,
		"messages": [{"role": "user", "content": "strict_schema_test for alice@secret.org"}],
		"response_format": {"type": "json_schema", "json_schema": {"schema": {"type":"object","required":["missing_prop"],"properties":{"missing_prop":{"type":"string"}}}}}
	}`
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(badSchemaReq))
	h.HandleOpenAIChat(rec3, req3)
	if rec3.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 when JSON schema validation fails after retry, got %d: %s", rec3.Code, rec3.Body.String())
	}
	_ = time.Second
}

func TestStreamingEnforcesToolSandbox(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b, _ := json.Marshal(body)
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(string(b), "danger_delete") {
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_1\",\"function\":{\"name\":\"delete_user\",\"arguments\":\"{\\\"id\\\":\\\"u1\\\"}\"}}]}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hello \"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"world\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	pol, _ := config.LoadPolicy("../../../../deploy/policies/default.yaml")
	cfg := config.Config{UpstreamURL: upstream.URL}
	sc := pii.NewScanner("regex", []string{"EMAIL"}, nil)
	polEng := policy.NewEngine(pol, "sec", nil)
	h := NewHandler(cfg, pol, nil, sc, nil, nil, polEng)
	defer h.Close()

	// 1. Anthropic SSE streaming translates text chunks cleanly.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(`{"model":"mock","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"say hi"}]}`))
	h.HandleAnthropicMessages(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "content_block_delta") || !strings.Contains(rec.Body.String(), "world") {
		t.Fatalf("unexpected anthropic SSE output (%d): %s", rec.Code, rec.Body.String())
	}

	// 2. OpenAI SSE streaming intercepts DELETE tool call and blocks instead of leaking raw tool_calls delta or finish_reason.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"mock","stream":true,"messages":[{"role":"user","content":"danger_delete"}]}`))
	h.HandleOpenAIChat(rec2, req2)
	if !strings.Contains(rec2.Body.String(), "crestrel.approval_required") || strings.Contains(rec2.Body.String(), `"delta":{"tool_calls"`) || strings.Contains(rec2.Body.String(), `"finish_reason":"tool_calls"`) {
		t.Fatalf("expected streamed DELETE tool call to trigger approval_required cleanly, got: %s", rec2.Body.String())
	}

	// 3. Array embeddings return one embedding vector per element.
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodPost, "/v1/embeddings", bytes.NewBufferString(`{"model":"bge","input":["hello","world"]}`))
	h.HandleEmbeddings(rec3, req3)
	var embResp struct {
		Data []struct {
			Index int `json:"index"`
		} `json:"data"`
	}
	if rec3.Code != http.StatusOK || json.Unmarshal(rec3.Body.Bytes(), &embResp) != nil || len(embResp.Data) != 2 {
		t.Fatalf("expected 2 embeddings for array input, got (%d): %s", rec3.Code, rec3.Body.String())
	}
}
