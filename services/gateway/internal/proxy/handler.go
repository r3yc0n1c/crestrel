package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crestrel/crestrel/services/gateway/internal/cache"
	"github.com/crestrel/crestrel/services/gateway/internal/canonical"
	"github.com/crestrel/crestrel/services/gateway/internal/config"
	"github.com/crestrel/crestrel/services/gateway/internal/pii"
	"github.com/crestrel/crestrel/services/gateway/internal/policy"
	"github.com/crestrel/crestrel/services/gateway/internal/ratelimit"
	"github.com/crestrel/crestrel/services/gateway/internal/store"
	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

type auditJob struct {
	runCreate   bool
	runID       uuid.UUID
	tenantID    string
	proto       string
	model       string
	finalStatus string
	events      []store.Event
}

type Handler struct {
	cfg         config.Config
	pol         config.Policy
	store       *store.Store
	scanner     *pii.Scanner
	limiter     *ratelimit.Limiter
	cache       *cache.SemanticCache
	policyEng   *policy.Engine
	httpClient  *http.Client
	auditCh     chan auditJob
	auditWg     sync.WaitGroup
	schemaCache sync.Map
}

func NewHandler(
	cfg config.Config,
	pol config.Policy,
	st *store.Store,
	sc *pii.Scanner,
	lim *ratelimit.Limiter,
	scCache *cache.SemanticCache,
	polEng *policy.Engine,
) *Handler {
	h := &Handler{
		cfg:       cfg,
		pol:       pol,
		store:     st,
		scanner:   sc,
		limiter:   lim,
		cache:     scCache,
		policyEng: polEng,
		httpClient: &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        256,
				MaxIdleConnsPerHost: 256,
				IdleConnTimeout:     90 * time.Second,
			},
		},
	}
	if cfg.AsyncAudit && st != nil {
		h.auditCh = make(chan auditJob, 32768)
		for range 2 {
			h.auditWg.Add(1)
			go h.auditWorker()
		}
	}
	return h
}

func (h *Handler) Close() {
	if h.auditCh != nil {
		close(h.auditCh)
		h.auditWg.Wait()
	}
}

func batchToAuditRows(batch []auditJob) ([]store.Run, []store.Event) {
	var runs []store.Run
	var events []store.Event
	for _, job := range batch {
		if job.runCreate {
			st := job.finalStatus
			if st == "" {
				st = "COMPLETED"
			}
			runs = append(runs, store.Run{
				RunID:    job.runID,
				TenantID: job.tenantID,
				Protocol: job.proto,
				Model:    job.model,
				Status:   st,
			})
		}
		for i, ev := range job.events {
			ev.SeqNo = i + 1
			events = append(events, ev)
		}
	}
	return runs, events
}

func (h *Handler) auditWorker() {
	defer h.auditWg.Done()
	for first := range h.auditCh {
		batch := []auditJob{first}
	drain:
		for len(batch) < 256 {
			select {
			case j, ok := <-h.auditCh:
				if !ok {
					break drain
				}
				batch = append(batch, j)
			default:
				break drain
			}
		}

		runs, events := batchToAuditRows(batch)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := h.store.BatchWriteAudit(ctx, runs, events); err != nil {
			log.Printf("async audit batch error (%d jobs), retrying per run: %v", len(batch), err)
			for _, job := range batch {
				jRuns, jEvents := batchToAuditRows([]auditJob{job})
				if jErr := h.store.BatchWriteAudit(ctx, jRuns, jEvents); jErr != nil {
					log.Printf("async audit job failed (run=%s): %v", job.runID, jErr)
				}
			}
		}
		cancel()
	}
}

func (h *Handler) HandleOpenAIChat(w http.ResponseWriter, r *http.Request) {
	h.handleChat(w, r, canonical.ProtocolOpenAI)
}

func (h *Handler) HandleAnthropicMessages(w http.ResponseWriter, r *http.Request) {
	h.handleChat(w, r, canonical.ProtocolAnthropic)
}

func (h *Handler) HandleModels(w http.ResponseWriter, r *http.Request) {
	canonical.WriteJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data": []map[string]any{
			{"id": "llama-3.2-3b-instruct", "object": "model", "owned_by": "crestrel-local"},
			{"id": "phi-4-mini-instruct", "object": "model", "owned_by": "crestrel-local"},
			{"id": "qwen3.5-4b", "object": "model", "owned_by": "crestrel-local"},
		},
	})
}

func (h *Handler) HandleEmbeddings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Input json.RawMessage `json:"input"`
		Model string          `json:"model"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&body); err != nil {
		canonical.WriteErr(w, http.StatusBadRequest, err.Error())
		return
	}
	inputs, err := parseEmbeddingInputs(body.Input)
	if err != nil {
		canonical.WriteErr(w, http.StatusBadRequest, err.Error())
		return
	}
	data := make([]map[string]any, 0, len(inputs))
	for i, text := range inputs {
		redacted, _ := h.scanner.ScanText(text)
		emb, err := h.cache.Embed(redacted)
		if err != nil {
			canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		data = append(data, map[string]any{"object": "embedding", "index": i, "embedding": emb})
	}
	canonical.WriteJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"model":  "BAAI/bge-small-en-v1.5",
		"data":   data,
	})
}

func parseEmbeddingInputs(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, fmt.Errorf("input is required")
	}
	var single string
	if json.Unmarshal(raw, &single) == nil {
		return []string{single}, nil
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		if len(many) == 0 {
			return nil, fmt.Errorf("input array must not be empty")
		}
		return many, nil
	}
	var anyList []any
	if json.Unmarshal(raw, &anyList) == nil {
		if len(anyList) == 0 {
			return nil, fmt.Errorf("input array must not be empty")
		}
		out := make([]string, len(anyList))
		for i, v := range anyList {
			out[i] = fmt.Sprint(v)
		}
		return out, nil
	}
	return []string{strings.TrimSpace(string(raw))}, nil
}

func (h *Handler) handleChat(w http.ResponseWriter, r *http.Request, proto canonical.Protocol) {
	start := time.Now()
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		canonical.WriteErr(w, http.StatusBadRequest, "read request body failed")
		return
	}

	var req canonical.Request
	if proto == canonical.ProtocolAnthropic {
		req, err = canonical.ParseAnthropicRequest(rawBody)
	} else {
		req, err = canonical.ParseOpenAIRequest(rawBody)
	}
	if err != nil {
		canonical.WriteErr(w, http.StatusBadRequest, err.Error())
		return
	}

	tenantID := strings.TrimSpace(r.Header.Get("X-Crestrel-Tenant"))
	if tenantID == "" {
		tenantID = "default"
	}

	// 1. Sub-5ms Hybrid PII Firewall redaction before logging, caching, or forwarding.
	sanitizedMsgs, findings := h.scanner.ScanMessages(req.Messages)
	req.Messages = sanitizedMsgs
	promptText := req.PromptText()
	promptHash := req.PromptHash()
	specHash := req.SpecHash()
	w.Header().Set("X-Crestrel-PII-Redactions", strconv.Itoa(len(findings)))

	// 2. Atomic Redis Lua token bucket + daily budget check.
	estTokens := int64(len(promptText)/4 + 32)
	if h.limiter != nil {
		dec, err := h.limiter.Allow(r.Context(), tenantID, estTokens)
		if err != nil {
			canonical.WriteErr(w, http.StatusServiceUnavailable, "rate limiter error: "+err.Error())
			return
		}
		if !dec.Allowed {
			w.Header().Set("Retry-After", strconv.FormatInt(max(1, dec.RetryMs/1000), 10))
			canonical.WriteErr(w, http.StatusTooManyRequests, dec.Reason)
			return
		}
	}

	// Create or validate tenant ownership for run in Postgres DAG.
	var runID uuid.UUID
	runCreatedSync := false
	hasRunHeader := strings.TrimSpace(r.Header.Get("X-Crestrel-Run-ID")) != ""
	if h.auditCh != nil && !hasRunHeader {
		runID = uuid.New()
	} else {
		runID, err = h.resolveOrCreateRun(r, tenantID, string(proto), req.Model)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, store.ErrTenantMismatch) {
				status = http.StatusForbidden
			}
			canonical.WriteErr(w, status, err.Error())
			return
		}
		runCreatedSync = true
	}
	w.Header().Set("X-Crestrel-Run-ID", runID.String())

	var lastEvID *uuid.UUID
	var bufferedEvents []store.Event
	buildEv := func(nodeType, pHash, cHash string, payload any, audit any, latMs float64, tin, tout int) store.Event {
		pBytes, _ := json.Marshal(payload)
		aBytes := []byte("[]")
		if audit != nil {
			aBytes, _ = json.Marshal(audit)
		}
		cost := (int64(tin)*h.pol.Budgets.CostPer1kInputMicros + int64(tout)*h.pol.Budgets.CostPer1kOutputMicros) / 1000
		return store.Event{
			RunID:          runID,
			ParentEventID:  lastEvID,
			NodeType:       nodeType,
			PromptHash:     pHash,
			CanonicalHash:  cHash,
			Payload:        pBytes,
			RedactionAudit: aBytes,
			LatencyMs:      latMs,
			TokensIn:       tin,
			TokensOut:      tout,
			CostMicros:     cost,
		}
	}
	appendEvCtx := func(ctx context.Context, nodeType, pHash, cHash string, payload any, audit any, latMs float64, tin, tout int) *uuid.UUID {
		if h.store == nil {
			return nil
		}
		ev := buildEv(nodeType, pHash, cHash, payload, audit, latMs, tin, tout)
		if h.auditCh != nil && !runCreatedSync {
			ev.EventID = uuid.New()
			id := ev.EventID
			lastEvID = &id
			bufferedEvents = append(bufferedEvents, ev)
			return lastEvID
		}
		stored, err := h.store.AppendEvent(ctx, ev)
		if err != nil {
			log.Printf("append event %s (run=%s) failed: %v", nodeType, runID, err)
			return lastEvID
		}
		id := stored.EventID
		lastEvID = &id
		return lastEvID
	}
	appendEv := func(nodeType, pHash, cHash string, payload any, audit any, latMs float64, tin, tout int) *uuid.UUID {
		return appendEvCtx(r.Context(), nodeType, pHash, cHash, payload, audit, latMs, tin, tout)
	}
	flushAsync := func(finalStatus string) {
		if h.auditCh == nil || runCreatedSync {
			if h.store != nil && finalStatus != "" {
				_ = h.store.UpdateRunStatus(context.Background(), runID, finalStatus)
			}
			return
		}
		select {
		case h.auditCh <- auditJob{
			runCreate:   true,
			runID:       runID,
			tenantID:    tenantID,
			proto:       string(proto),
			model:       req.Model,
			finalStatus: finalStatus,
			events:      bufferedEvents,
		}:
		default:
			log.Printf("async audit queue full; dropping run=%s", runID)
		}
	}
	flushSyncBeforeHITL := func() error {
		if h.store == nil || runCreatedSync {
			return nil
		}
		if err := h.store.EnsureRunForTenant(r.Context(), runID, tenantID, string(proto), req.Model); err != nil {
			return err
		}
		runCreatedSync = true
		for _, ev := range bufferedEvents {
			ev.ParentEventID = lastEvID
			stored, err := h.store.AppendEvent(r.Context(), ev)
			if err != nil {
				return err
			}
			id := stored.EventID
			lastEvID = &id
		}
		bufferedEvents = nil
		return nil
	}

	if len(findings) > 0 {
		appendEv("PII_REDACTED", promptHash, "", map[string]any{"count": len(findings)}, findings, 0, 0, 0)
	}

	// 3. Semantic Cache check (strictly on redacted text + specHash).
	var precomputedEmb []float32
	if h.cache != nil && h.cache.IsCacheable(req.Temperature, req.Stream) {
		hit, emb, found, err := h.cache.Lookup(r.Context(), tenantID, req.Model, specHash, promptHash, promptText)
		precomputedEmb = emb
		if err == nil && found {
			var cachedResp canonical.Response
			if json.Unmarshal(hit.Payload, &cachedResp) == nil {
				w.Header().Set("X-Crestrel-Cache", "HIT:"+hit.Tier)
				overheadUs := time.Since(start).Microseconds()
				w.Header().Set("X-Crestrel-Overhead-Us", strconv.FormatInt(overheadUs, 10))
				appendEv("CACHE_HIT", promptHash, "", map[string]any{"tier": hit.Tier, "similarity": hit.Similarity}, nil, float64(overheadUs)/1000.0, 0, 0)
				flushAsync("COMPLETED")
				writeProtocolResponse(w, proto, cachedResp)
				return
			}
		}
	}
	w.Header().Set("X-Crestrel-Cache", "MISS")

	appendEv("LLM_REQUEST", promptHash, "", req, nil, 0, 0, 0)

	// 4. Streaming SSE path (enforces tool sandbox before releasing tool_calls).
	if req.Stream {
		if err := flushSyncBeforeHITL(); err != nil {
			canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		h.handleStreaming(w, r, proto, req, runID, appendEvCtx, start)
		return
	}

	// 5. Non-streaming upstream call with automatic fallback & strict JSON schema check.
	overheadBeforeUpstream := time.Since(start)
	resp, fallbackReason, err := h.CallUpstreamWithFallback(r.Context(), req)
	if err != nil {
		appendEv("ERROR", promptHash, "", map[string]string{"error": err.Error()}, nil, 0, 0, 0)
		flushAsync("FAILED")
		canonical.WriteErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if fallbackReason != "" {
		appendEv("FALLBACK_TRIGGERED", promptHash, "", map[string]string{"reason": fallbackReason}, nil, 0, 0, 0)
	}

	totalMs := float64(time.Since(start).Microseconds()) / 1000.0
	appendEv("LLM_RESPONSE", promptHash, "", resp, nil, totalMs, resp.TokensIn, resp.TokensOut)

	// Reconcile actual token spend delta in Redis.
	if h.limiter != nil {
		estCost := (estTokens * h.pol.Budgets.CostPer1kInputMicros) / 1000
		actualCost := (int64(resp.TokensIn)*h.pol.Budgets.CostPer1kInputMicros + int64(resp.TokensOut)*h.pol.Budgets.CostPer1kOutputMicros) / 1000
		h.limiter.ReconcileBudget(r.Context(), tenantID, actualCost-estCost)
	}

	// 6. Inspect tool_calls against capability sandbox.
	for _, tc := range resp.ToolCalls {
		eval := h.policyEng.EvaluateTool(tc.Name, tc.Arguments, nil)
		argsHash := canonical.HashToolCall(tc.Name, tc.Arguments)
		switch eval.Effect {
		case policy.EffectDeny:
			if err := flushSyncBeforeHITL(); err != nil {
				canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			appendEv("POLICY_DENIED", promptHash, argsHash, eval, nil, 0, 0, 0)
			if h.store != nil {
				_ = h.store.UpdateRunStatus(r.Context(), runID, "FAILED")
			}
			canonical.WriteJSON(w, http.StatusForbidden, map[string]any{
				"error":      "tool_denied_by_policy",
				"run_id":     runID,
				"evaluation": eval,
			})
			return
		case policy.EffectRequireApproval:
			if err := flushSyncBeforeHITL(); err != nil {
				canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			body, err := h.policyEng.SuspendForApproval(r.Context(), h.scanner, h.cfg.DevReturnResumeToken, runID, lastEvID, eval, &tc, tc.Arguments)
			if err != nil {
				canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			w.Header().Set("X-Crestrel-Status", "AWAITING_APPROVAL")
			canonical.WriteJSON(w, http.StatusAccepted, body)
			return
		}
	}

	// Store in semantic cache only on schema-valid non-tool completion.
	if h.cache != nil && h.cache.IsCacheable(req.Temperature, req.Stream) && len(resp.ToolCalls) == 0 {
		if b, err := json.Marshal(resp); err == nil {
			_ = h.cache.Put(r.Context(), tenantID, req.Model, specHash, promptHash, promptText, b, precomputedEmb)
		}
	}

	status := "COMPLETED"
	if len(resp.ToolCalls) > 0 {
		status = "RUNNING"
	}
	flushAsync(status)

	w.Header().Set("X-Crestrel-Overhead-Us", strconv.FormatInt(overheadBeforeUpstream.Microseconds(), 10))
	writeProtocolResponse(w, proto, resp)
}

func (h *Handler) CallUpstreamWithFallback(ctx context.Context, req canonical.Request) (canonical.Response, string, error) {
	specHash := req.SpecHash()
	validSchema := func(resp canonical.Response) error {
		if len(req.ResponseSchema) == 0 {
			return nil
		}
		return h.validateSchema(specHash, req.ResponseSchema, resp.Content)
	}

	resp, err := h.callSingleUpstream(ctx, h.cfg.UpstreamURL, req)
	if err == nil {
		if sErr := validSchema(resp); sErr == nil {
			return resp, "", nil
		}
		reason := "json_schema_validation_failed"
		if h.cfg.FallbackURL != "" {
			if fbResp, fbErr := h.callSingleUpstream(ctx, h.cfg.FallbackURL, req); fbErr == nil && validSchema(fbResp) == nil {
				return fbResp, reason, nil
			}
		}
		if h.pol.Fallback.RetryOnInvalidJSON {
			repairedReq := req
			repairedReq.Messages = append(append([]canonical.Message(nil), req.Messages...), canonical.Message{
				Role:    "user",
				Content: "Your previous response violated the required JSON schema. Return ONLY raw valid JSON matching the schema.",
			})
			if repResp, repErr := h.callSingleUpstream(ctx, h.cfg.UpstreamURL, repairedReq); repErr == nil && validSchema(repResp) == nil {
				return repResp, reason, nil
			}
		}
		return canonical.Response{}, reason, fmt.Errorf("response failed json_schema validation after fallback/repair")
	}

	if h.pol.Fallback.RetryOn5xx && h.cfg.FallbackURL != "" {
		fbResp, fbErr := h.callSingleUpstream(ctx, h.cfg.FallbackURL, req)
		if fbErr == nil {
			if sErr := validSchema(fbResp); sErr != nil {
				return canonical.Response{}, "primary_upstream_error", fmt.Errorf("fallback response failed json_schema validation: %w", sErr)
			}
			return fbResp, "primary_upstream_error: " + err.Error(), nil
		}
	}
	return canonical.Response{}, "", err
}

func (h *Handler) callSingleUpstream(ctx context.Context, baseURL string, req canonical.Request) (canonical.Response, error) {
	tctx, cancel := context.WithTimeout(ctx, h.pol.Fallback.Timeout())
	defer cancel()

	bodyBytes, err := req.ToOpenAIRequest()
	if err != nil {
		return canonical.Response{}, err
	}
	httpReq, err := http.NewRequestWithContext(tctx, http.MethodPost, baseURL+"/v1/chat/completions", bytes.NewReader(bodyBytes))
	if err != nil {
		return canonical.Response{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if h.cfg.UpstreamAPIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+h.cfg.UpstreamAPIKey)
	}

	httpResp, err := h.httpClient.Do(httpReq)
	if err != nil {
		return canonical.Response{}, err
	}
	defer httpResp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(httpResp.Body, 8<<20))
	if err != nil {
		return canonical.Response{}, err
	}
	if httpResp.StatusCode >= 400 {
		return canonical.Response{}, fmt.Errorf("upstream status %d: %s", httpResp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	return canonical.ParseOpenAIResponse(respBytes)
}

type sseToolAccum struct {
	ID   string
	Name string
	Args strings.Builder
}

func (h *Handler) handleStreaming(
	w http.ResponseWriter,
	r *http.Request,
	proto canonical.Protocol,
	req canonical.Request,
	runID uuid.UUID,
	appendEvCtx func(context.Context, string, string, string, any, any, float64, int, int) *uuid.UUID,
	start time.Time,
) {
	bodyBytes, err := req.ToOpenAIRequest()
	if err != nil {
		canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	doStreamReq := func(baseURL string) (*http.Response, error) {
		upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, baseURL+"/v1/chat/completions", bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, err
		}
		upReq.Header.Set("Content-Type", "application/json")
		if h.cfg.UpstreamAPIKey != "" {
			upReq.Header.Set("Authorization", "Bearer "+h.cfg.UpstreamAPIKey)
		}
		return h.httpClient.Do(upReq)
	}

	upResp, err := doStreamReq(h.cfg.UpstreamURL)
	if (err != nil || upResp.StatusCode >= 500) && h.pol.Fallback.RetryOn5xx && h.cfg.FallbackURL != "" {
		if upResp != nil {
			_ = upResp.Body.Close()
		}
		upResp, err = doStreamReq(h.cfg.FallbackURL)
		if err == nil {
			appendEvCtx(r.Context(), "FALLBACK_TRIGGERED", req.PromptHash(), "", map[string]string{"reason": "stream_primary_error"}, nil, 0, 0, 0)
		}
	}
	if err != nil {
		canonical.WriteErr(w, http.StatusBadGateway, err.Error())
		return
	}
	defer upResp.Body.Close()

	if upResp.StatusCode >= 400 {
		b, _ := io.ReadAll(upResp.Body)
		canonical.WriteErr(w, upResp.StatusCode, string(b))
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	var textAccum strings.Builder
	toolMap := make(map[int]*sseToolAccum)
	var bufferedToolPayloads []string

	scanner := bufio.NewScanner(upResp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2<<20)

	if proto == canonical.ProtocolAnthropic {
		fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":%q,\"role\":\"assistant\",\"model\":%q}}\n\n", "msg_"+runID.String()[:8], req.Model)
		fmt.Fprintf(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}

	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			break
		}

		var chunk struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(payload), &chunk) == nil && len(chunk.Choices) > 0 {
			ch := chunk.Choices[0]
			delta := ch.Delta
			if len(delta.ToolCalls) > 0 {
				for _, tc := range delta.ToolCalls {
					acc, ok := toolMap[tc.Index]
					if !ok {
						acc = &sseToolAccum{}
						toolMap[tc.Index] = acc
					}
					if tc.ID != "" {
						acc.ID = tc.ID
					}
					if tc.Function.Name != "" {
						acc.Name = tc.Function.Name
					}
					if tc.Function.Arguments != "" {
						acc.Args.WriteString(tc.Function.Arguments)
					}
				}
				bufferedToolPayloads = append(bufferedToolPayloads, payload)
				continue
			}

			// Hold trailing finish_reason/usage chunks while tool calls await policy verification.
			if len(toolMap) > 0 && (delta.Content == "" || ch.FinishReason != "") {
				bufferedToolPayloads = append(bufferedToolPayloads, payload)
				continue
			}

			if delta.Content != "" {
				textAccum.WriteString(delta.Content)
				if proto == canonical.ProtocolAnthropic {
					dBytes, _ := json.Marshal(map[string]any{
						"type":  "content_block_delta",
						"index": 0,
						"delta": map[string]string{"type": "text_delta", "text": delta.Content},
					})
					fmt.Fprintf(w, "event: content_block_delta\ndata: %s\n\n", dBytes)
					if flusher != nil {
						flusher.Flush()
					}
					continue
				}
			}
		}

		if len(toolMap) > 0 {
			bufferedToolPayloads = append(bufferedToolPayloads, payload)
			continue
		}

		if proto == canonical.ProtocolOpenAI {
			fmt.Fprintf(w, "data: %s\n\n", payload)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}

	bgCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if scanErr := scanner.Err(); scanErr != nil {
		appendEvCtx(bgCtx, "ERROR", req.PromptHash(), "", map[string]string{"error": scanErr.Error()}, nil, 0, 0, 0)
		if h.store != nil {
			_ = h.store.UpdateRunStatus(bgCtx, runID, "FAILED")
		}
		return
	}

	var toolCalls []canonical.ToolCall
	if len(toolMap) > 0 {
		indices := make([]int, 0, len(toolMap))
		for idx := range toolMap {
			indices = append(indices, idx)
		}
		sort.Ints(indices)
		for _, idx := range indices {
			acc := toolMap[idx]
			toolCalls = append(toolCalls, canonical.ToolCall{
				ID:        acc.ID,
				Name:      acc.Name,
				Arguments: acc.Args.String(),
			})
		}
	}

	totalMs := float64(time.Since(start).Microseconds()) / 1000.0
	respEvID := appendEvCtx(bgCtx, "LLM_RESPONSE", req.PromptHash(), "", canonical.Response{
		ID:        "stream_" + runID.String()[:8],
		Model:     req.Model,
		Content:   textAccum.String(),
		ToolCalls: toolCalls,
	}, nil, totalMs, int(len(req.PromptText())/4), textAccum.Len()/4)

	// Enforce capability sandbox on streamed tool calls before releasing them downstream.
	for _, tc := range toolCalls {
		eval := h.policyEng.EvaluateTool(tc.Name, tc.Arguments, nil)
		argsHash := canonical.HashToolCall(tc.Name, tc.Arguments)
		switch eval.Effect {
		case policy.EffectDeny:
			appendEvCtx(bgCtx, "POLICY_DENIED", req.PromptHash(), argsHash, eval, nil, 0, 0, 0)
			if h.store != nil {
				_ = h.store.UpdateRunStatus(bgCtx, runID, "FAILED")
			}
			dBytes, _ := json.Marshal(map[string]any{"error": "tool_denied_by_policy", "run_id": runID, "evaluation": eval})
			fmt.Fprintf(w, "event: crestrel.policy_denied\ndata: %s\n\n", dBytes)
			if flusher != nil {
				flusher.Flush()
			}
			return
		case policy.EffectRequireApproval:
			evtBody, err := h.policyEng.SuspendForApproval(bgCtx, h.scanner, h.cfg.DevReturnResumeToken, runID, respEvID, eval, &tc, tc.Arguments)
			if err != nil {
				evtBody = map[string]any{"status": "AWAITING_APPROVAL", "run_id": runID, "error": err.Error(), "evaluation": eval}
			}
			b, _ := json.Marshal(evtBody)
			fmt.Fprintf(w, "event: crestrel.approval_required\ndata: %s\n\n", b)
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
	}

	// Flush allowed READ tool call deltas.
	if proto == canonical.ProtocolOpenAI {
		for _, p := range bufferedToolPayloads {
			fmt.Fprintf(w, "data: %s\n\n", p)
		}
		fmt.Fprintf(w, "data: [DONE]\n\n")
	} else {
		fmt.Fprintf(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		for i, tc := range toolCalls {
			var inputObj any = map[string]any{}
			if tc.Arguments != "" {
				_ = json.Unmarshal([]byte(tc.Arguments), &inputObj)
			}
			blk, _ := json.Marshal(map[string]any{
				"type":  "content_block_start",
				"index": i + 1,
				"content_block": map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Name,
					"input": inputObj,
				},
			})
			fmt.Fprintf(w, "event: content_block_start\ndata: %s\n\n", blk)
			fmt.Fprintf(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":%d}\n\n", i+1)
		}
		fmt.Fprintf(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}
	if flusher != nil {
		flusher.Flush()
	}

	if h.store != nil {
		status := "COMPLETED"
		if len(toolCalls) > 0 {
			status = "RUNNING"
		}
		_ = h.store.UpdateRunStatus(bgCtx, runID, status)
	}
}

func (h *Handler) resolveOrCreateRun(r *http.Request, tenantID, proto, model string) (uuid.UUID, error) {
	if h.store == nil {
		return uuid.New(), nil
	}
	if hdr := strings.TrimSpace(r.Header.Get("X-Crestrel-Run-ID")); hdr != "" {
		id, err := uuid.Parse(hdr)
		if err != nil {
			return uuid.Nil, fmt.Errorf("invalid X-Crestrel-Run-ID header")
		}
		if err := h.store.EnsureRunForTenant(r.Context(), id, tenantID, proto, model); err != nil {
			return uuid.Nil, err
		}
		return id, nil
	}
	run, err := h.store.CreateRun(r.Context(), tenantID, proto, model, "RUNNING", nil, nil, nil)
	if err != nil {
		return uuid.Nil, err
	}
	return run.RunID, nil
}

func (h *Handler) validateSchema(specHash string, rawSchema json.RawMessage, content string) error {
	var sch *jsonschema.Schema
	if specHash != "" {
		if cached, ok := h.schemaCache.Load(specHash); ok {
			sch = cached.(*jsonschema.Schema)
		}
	}
	if sch == nil {
		var schemaDoc any
		if err := json.Unmarshal(rawSchema, &schemaDoc); err != nil {
			return fmt.Errorf("invalid schema definition: %w", err)
		}
		c := jsonschema.NewCompiler()
		if err := c.AddResource("schema.json", schemaDoc); err != nil {
			return err
		}
		compiled, err := c.Compile("schema.json")
		if err != nil {
			return err
		}
		sch = compiled
		if specHash != "" {
			actual, _ := h.schemaCache.LoadOrStore(specHash, sch)
			sch = actual.(*jsonschema.Schema)
		}
	}
	var inst any
	if err := json.Unmarshal([]byte(content), &inst); err != nil {
		return err
	}
	return sch.Validate(inst)
}

func writeProtocolResponse(w http.ResponseWriter, proto canonical.Protocol, resp canonical.Response) {
	var b []byte
	var err error
	if proto == canonical.ProtocolAnthropic {
		b, err = resp.ToAnthropicResponse()
	} else {
		b, err = resp.ToOpenAIResponse()
	}
	if err != nil {
		canonical.WriteErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}
