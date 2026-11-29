package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/crestrel/crestrel/services/gateway/internal/canonical"
	"github.com/crestrel/crestrel/services/gateway/internal/config"
	"github.com/crestrel/crestrel/services/gateway/internal/pii"
	"github.com/crestrel/crestrel/services/gateway/internal/policy"
	"github.com/crestrel/crestrel/services/gateway/internal/replay"
	"github.com/crestrel/crestrel/services/gateway/internal/store"
	"github.com/google/uuid"
)

type Control struct {
	cfg       config.Config
	store     *store.Store
	scanner   *pii.Scanner
	policyEng *policy.Engine
	replayEng *replay.Engine
}

func NewControl(cfg config.Config, st *store.Store, sc *pii.Scanner, pol *policy.Engine, rep *replay.Engine) *Control {
	return &Control{
		cfg:       cfg,
		store:     st,
		scanner:   sc,
		policyEng: pol,
		replayEng: rep,
	}
}

func (c *Control) RequireAdminAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if c.cfg.AdminToken == "" {
			next(w, r)
			return
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(c.cfg.AdminToken)) != 1 {
			canonical.WriteErr(w, http.StatusUnauthorized, "unauthorized control-plane request")
			return
		}
		next(w, r)
	}
}

func (c *Control) Healthz(w http.ResponseWriter, r *http.Request) {
	pgOK := false
	if c.store != nil && c.store.Ping(r.Context()) == nil {
		pgOK = true
	}
	canonical.WriteJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"postgres": pgOK,
		"ner_onnx": c.scanner != nil && c.scanner.HasNER(),
	})
}

func (c *Control) ListRuns(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 {
		limit = l
	}
	runs, err := c.store.ListRuns(r.Context(), limit)
	if err != nil {
		canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if runs == nil {
		runs = []store.Run{}
	}
	canonical.WriteJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (c *Control) GetRunDAG(w http.ResponseWriter, r *http.Request) {
	runID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		canonical.WriteErr(w, http.StatusBadRequest, "invalid run_id")
		return
	}
	dag, err := c.store.GetRunDAG(r.Context(), runID)
	if err != nil {
		canonical.WriteErr(w, http.StatusNotFound, err.Error())
		return
	}
	canonical.WriteJSON(w, http.StatusOK, dag)
}

func (c *Control) ForkRun(w http.ResponseWriter, r *http.Request) {
	runID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		canonical.WriteErr(w, http.StatusBadRequest, "invalid run_id")
		return
	}
	var req replay.ForkRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		canonical.WriteErr(w, http.StatusBadRequest, "invalid fork payload: "+err.Error())
		return
	}
	res, err := c.replayEng.ForkRun(r.Context(), runID, req)
	if err != nil {
		canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	canonical.WriteJSON(w, http.StatusCreated, res)
}

func (c *Control) ExecuteTool(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RunID      string          `json:"run_id"`
		TenantID   string          `json:"tenant_id"`
		ToolName   string          `json:"tool_name"`
		Arguments  json.RawMessage `json:"arguments"`
		ReplayMode bool            `json:"replay_mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		canonical.WriteErr(w, http.StatusBadRequest, "invalid tool payload: "+err.Error())
		return
	}
	if in.ToolName == "" {
		canonical.WriteErr(w, http.StatusBadRequest, "tool_name is required")
		return
	}
	if in.TenantID == "" {
		in.TenantID = "default"
	}
	argsStr := string(in.Arguments)
	if argsStr == "" {
		argsStr = "{}"
	}

	var runID uuid.UUID
	standalone := in.RunID == ""
	if !standalone {
		parsed, err := uuid.Parse(in.RunID)
		if err != nil {
			canonical.WriteErr(w, http.StatusBadRequest, "invalid run_id")
			return
		}
		if err := c.store.EnsureRunForTenant(r.Context(), parsed, in.TenantID, "tool", "tool-gateway"); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, store.ErrTenantMismatch) {
				status = http.StatusForbidden
			}
			canonical.WriteErr(w, status, err.Error())
			return
		}
		runID = parsed
	} else {
		run, err := c.store.CreateRun(r.Context(), in.TenantID, "tool", "tool-gateway", "RUNNING", nil, nil, nil)
		if err != nil {
			canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		runID = run.RunID
	}

	argsHash := canonical.HashToolCall(in.ToolName, argsStr)

	// Deterministic replay path: strictly return recorded outputs from Postgres, never run live tools.
	if in.ReplayMode {
		rec, found, drifted, err := c.store.FindRecordedToolOutput(r.Context(), runID, in.ToolName, argsHash)
		if err != nil {
			canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if !found {
			_, _ = c.store.AppendEvent(r.Context(), store.Event{
				RunID:         runID,
				NodeType:      "ERROR",
				CanonicalHash: argsHash,
				Payload:       canonical.MustJSON(map[string]string{"error": "no_recorded_tool_output_for_replay", "tool_name": in.ToolName}),
			})
			canonical.WriteJSON(w, http.StatusConflict, map[string]any{
				"error":     "no_recorded_tool_output_for_replay",
				"tool_name": in.ToolName,
				"run_id":    runID,
			})
			return
		}
		var payload struct {
			Output json.RawMessage `json:"output"`
		}
		_ = json.Unmarshal(rec.Payload, &payload)
		_, _ = c.store.AppendEvent(r.Context(), store.Event{
			RunID:         runID,
			NodeType:      "TOOL_MOCKED",
			CanonicalHash: argsHash,
			Payload:       canonical.MustJSON(map[string]any{"tool_name": in.ToolName, "output": payload.Output, "source_event_id": rec.EventID, "arg_drift": drifted}),
		})
		canonical.WriteJSON(w, http.StatusOK, map[string]any{
			"status":          "MOCKED",
			"mocked":          true,
			"arg_drift":       drifted,
			"source_event_id": rec.EventID,
			"run_id":          runID,
			"output":          payload.Output,
		})
		return
	}

	// Live policy evaluation + inbound PII scan on tool arguments/outputs.
	eval := c.policyEng.EvaluateTool(in.ToolName, argsStr, nil)
	sanitizedArgs, findings := c.scanner.ScanJSONPayload(argsStr)

	switch eval.Effect {
	case policy.EffectDeny:
		_, _ = c.store.AppendEvent(r.Context(), store.Event{
			RunID:         runID,
			NodeType:      "POLICY_DENIED",
			CanonicalHash: argsHash,
			Payload:       canonical.MustJSON(eval),
		})
		_ = c.store.UpdateRunStatus(r.Context(), runID, "FAILED")
		canonical.WriteJSON(w, http.StatusForbidden, map[string]any{"status": "DENIED", "run_id": runID, "evaluation": eval})
		return
	case policy.EffectRequireApproval:
		resp, err := c.policyEng.SuspendForApproval(r.Context(), c.scanner, c.cfg.DevReturnResumeToken, runID, nil, eval, nil, argsStr)
		if err != nil {
			canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		canonical.WriteJSON(w, http.StatusAccepted, resp)
		return
	}

	start := time.Now()
	output := ExecuteSandboxTool(in.ToolName, sanitizedArgs)
	redactedOut, outFindings := c.scanner.ScanJSONPayload(string(output))
	findings = append(findings, outFindings...)
	auditBytes, _ := json.Marshal(findings)

	ev, err := c.store.AppendEvent(r.Context(), store.Event{
		RunID:          runID,
		NodeType:       "TOOL_EXECUTED",
		CanonicalHash:  argsHash,
		Payload:        canonical.MustJSON(map[string]any{"tool_name": in.ToolName, "arguments": json.RawMessage(sanitizedArgs), "output": json.RawMessage(redactedOut)}),
		RedactionAudit: auditBytes,
		LatencyMs:      float64(time.Since(start).Microseconds()) / 1000.0,
	})
	if err != nil {
		canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if standalone {
		_ = c.store.UpdateRunStatus(r.Context(), runID, "COMPLETED")
	}
	canonical.WriteJSON(w, http.StatusOK, map[string]any{
		"status":   "EXECUTED",
		"mocked":   false,
		"run_id":   runID,
		"event_id": ev.EventID,
		"output":   json.RawMessage(redactedOut),
	})
}

func (c *Control) ListApprovals(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	aps, err := c.store.ListApprovals(r.Context(), status, 50)
	if err != nil {
		canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if aps == nil {
		aps = []store.Approval{}
	}
	canonical.WriteJSON(w, http.StatusOK, map[string]any{"approvals": aps})
}

func (c *Control) ResolveApproval(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	var in struct {
		Decision   string `json:"decision"`
		ResolvedBy string `json:"resolved_by"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	if in.Decision == "" {
		in.Decision = "approve"
	}

	ap, err := c.policyEng.VerifyAndResolve(r.Context(), token, in.Decision, in.ResolvedBy)
	if err != nil {
		canonical.WriteErr(w, http.StatusBadRequest, err.Error())
		return
	}

	_, _ = c.store.AppendEvent(r.Context(), store.Event{
		RunID:         ap.RunID,
		NodeType:      "APPROVAL_RESOLVED",
		CanonicalHash: ap.ToolArgsHash,
		Payload:       canonical.MustJSON(ap),
	})
	var out json.RawMessage
	if ap.Status == "APPROVED" {
		argsStr := string(ap.ToolArgs)
		if strings.TrimSpace(argsStr) == "" {
			argsStr = "{}"
		}
		rawOut := ExecuteSandboxTool(ap.ToolName, argsStr)
		redactedOut, _ := c.scanner.ScanJSONPayload(string(rawOut))
		out = json.RawMessage(redactedOut)
		_, _ = c.store.AppendEvent(r.Context(), store.Event{
			RunID:         ap.RunID,
			NodeType:      "TOOL_EXECUTED",
			CanonicalHash: ap.ToolArgsHash,
			Payload:       canonical.MustJSON(map[string]any{"tool_name": ap.ToolName, "arguments": json.RawMessage(argsStr), "approved_by": ap.ResolvedBy, "output": out}),
		})
		_ = c.store.UpdateRunStatus(r.Context(), ap.RunID, "COMPLETED")
	}
	canonical.WriteJSON(w, http.StatusOK, map[string]any{"approval": ap, "output": out})
}

func (c *Control) GetPolicies(w http.ResponseWriter, r *http.Request) {
	canonical.WriteJSON(w, http.StatusOK, c.policyEng.Policy())
}

func (c *Control) GetMetricsSummary(w http.ResponseWriter, r *http.Request) {
	m, err := c.store.GetMetricsSummary(r.Context())
	if err != nil {
		canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	canonical.WriteJSON(w, http.StatusOK, m)
}

// WithCORS validates browser origins using exact comma-separated matches (no substring matching).
func WithCORS(origins string, next http.Handler) http.Handler {
	var allowAll bool
	var allowedList []string
	trimmed := strings.TrimSpace(origins)
	if trimmed == "" || trimmed == "*" {
		allowAll = true
	} else {
		for _, part := range strings.Split(trimmed, ",") {
			if p := strings.TrimSpace(part); p != "" {
				allowedList = append(allowedList, p)
			}
		}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if allowAll {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		} else if origin != "" {
			for _, allowed := range allowedList {
				if strings.EqualFold(allowed, origin) {
					w.Header().Set("Access-Control-Allow-Origin", origin)
					w.Header().Add("Vary", "Origin")
					break
				}
			}
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Crestrel-Tenant, X-Crestrel-Run-ID, X-Crestrel-PII-Mode, x-api-key, anthropic-version")
		w.Header().Set("Access-Control-Expose-Headers", "X-Crestrel-Run-ID, X-Crestrel-Cache, X-Crestrel-Overhead-Us, X-Crestrel-PII-Redactions, X-Crestrel-Status")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func ExecuteSandboxTool(toolName, argsJSON string) json.RawMessage {
	switch {
	case strings.HasPrefix(toolName, "get_order"):
		return json.RawMessage(`{"order_id":"ORD-4092","status":"delivered","amount_usd":149.00,"items":["NVMe SSD 1TB"]}`)
	case strings.HasPrefix(toolName, "search_"):
		return json.RawMessage(`{"matches":[{"id":"DOC-17","title":"Refund SLA Policy","summary":"Orders under $500 qualify for instant credit within 30 days."}]}`)
	case toolName == "exec_sql":
		return json.RawMessage(`{"rows":[{"id":42,"plan":"enterprise","status":"active"}],"row_count":1}`)
	default:
		var parsed any = map[string]any{}
		if json.Valid([]byte(argsJSON)) {
			parsed = json.RawMessage(argsJSON)
		}
		return canonical.MustJSON(map[string]any{"tool": toolName, "executed": true, "args": parsed})
	}
}
