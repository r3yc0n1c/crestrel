package policy

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/crestrel/crestrel/services/gateway/internal/canonical"
	"github.com/crestrel/crestrel/services/gateway/internal/config"
	"github.com/crestrel/crestrel/services/gateway/internal/pii"
	"github.com/crestrel/crestrel/services/gateway/internal/store"
	"github.com/google/uuid"
)

type Effect string

const (
	EffectAllow           Effect = "ALLOW"
	EffectRequireApproval Effect = "REQUIRE_APPROVAL"
	EffectDeny            Effect = "DENY"
)

type Evaluation struct {
	ToolName string `json:"tool_name"`
	Tier     string `json:"tier"`
	Effect   Effect `json:"effect"`
	Rule     string `json:"rule"`
}

type IssuedApproval struct {
	Approval    store.Approval `json:"approval"`
	ResumeToken string         `json:"resume_token"`
}

type Engine struct {
	policy        config.Policy
	hmacSecret    []byte
	store         *store.Store
	httpClient    *http.Client
	compiledRules []map[string]*regexp.Regexp
}

func NewEngine(pol config.Policy, hmacSecret string, st *store.Store) *Engine {
	return &Engine{
		policy:        pol,
		hmacSecret:    []byte(hmacSecret),
		store:         st,
		httpClient:    &http.Client{Timeout: 5 * time.Second},
		compiledRules: compilePolicyPatterns(pol.Capabilities.Rules),
	}
}

func (e *Engine) Policy() config.Policy {
	return e.policy
}

// EvaluateTool classifies a tool call against declarative YAML capability rules.
func (e *Engine) EvaluateTool(toolName, argsJSON string, override *config.CapabilitiesPolicy) Evaluation {
	caps := e.policy.Capabilities
	compiled := e.compiledRules
	if override != nil {
		caps = *override
		compiled = compilePolicyPatterns(caps.Rules)
	}

	var args map[string]any
	if strings.TrimSpace(argsJSON) != "" {
		_ = json.Unmarshal([]byte(argsJSON), &args)
	}

	for i, rule := range caps.Rules {
		if !matchGlob(rule.Tool, toolName) {
			continue
		}
		var pre map[string]*regexp.Regexp
		if i < len(compiled) {
			pre = compiled[i]
		}
		if len(rule.ArgPatterns) > 0 && !matchArgPatterns(pre, rule.ArgPatterns, args) {
			continue
		}
		eff := Effect(strings.ToUpper(strings.TrimSpace(rule.Effect)))
		if eff == "" {
			eff = EffectRequireApproval
		}
		tier := strings.ToUpper(strings.TrimSpace(rule.Tier))
		if tier == "" {
			tier = "UNKNOWN"
		}
		return Evaluation{
			ToolName: toolName,
			Tier:     tier,
			Effect:   eff,
			Rule:     rule.Tool,
		}
	}

	def := Effect(strings.ToUpper(strings.TrimSpace(caps.DefaultEffect)))
	if def == "" {
		def = EffectRequireApproval
	}
	return Evaluation{
		ToolName: toolName,
		Tier:     "UNCLASSIFIED",
		Effect:   def,
		Rule:     "default_effect",
	}
}

// IssueApproval creates a cryptographic single-use HMAC resume token, stores its SHA-256 hash, and dispatches webhook.
func (e *Engine) IssueApproval(ctx context.Context, runID, eventID uuid.UUID, toolName, argsJSON string) (IssuedApproval, error) {
	argsHash := canonical.HashToolCall(toolName, argsJSON)
	ttl := time.Duration(e.policy.HITL.ApprovalTTLSeconds) * time.Second
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	expiresAt := time.Now().UTC().Add(ttl)

	token, err := e.signToken(runID, eventID, argsHash, expiresAt.Unix())
	if err != nil {
		return IssuedApproval{}, err
	}
	tokenHash := HashToken(token)

	var toolArgs json.RawMessage = json.RawMessage(`{}`)
	if strings.TrimSpace(argsJSON) != "" && json.Valid([]byte(argsJSON)) {
		toolArgs = json.RawMessage(argsJSON)
	}
	ap, err := e.store.CreateApproval(ctx, store.Approval{
		RunID:        runID,
		EventID:      eventID,
		ToolName:     toolName,
		ToolArgsHash: argsHash,
		ToolArgs:     toolArgs,
		TokenHash:    tokenHash,
		WebhookURL:   e.policy.HITL.WebhookURL,
		ExpiresAt:    expiresAt,
	})
	if err != nil {
		return IssuedApproval{}, err
	}

	if e.policy.HITL.WebhookURL != "" {
		go e.dispatchWebhook(e.policy.HITL.WebhookURL, ap, token, argsJSON)
	}
	return IssuedApproval{Approval: ap, ResumeToken: token}, nil
}

// VerifyAndResolve validates the HMAC token signature, expiry, and single-use DB lock atomically.
func (e *Engine) VerifyAndResolve(ctx context.Context, rawToken, decision, resolvedBy string) (store.Approval, error) {
	if err := e.verifyTokenSignature(rawToken); err != nil {
		return store.Approval{}, err
	}
	status := "APPROVED"
	if strings.EqualFold(decision, "reject") || strings.EqualFold(decision, "rejected") {
		status = "REJECTED"
	}
	if resolvedBy == "" {
		resolvedBy = "operator"
	}
	ap, err := e.store.ResolveApprovalAtomic(ctx, HashToken(rawToken), status, resolvedBy)
	if err != nil {
		return store.Approval{}, fmt.Errorf("resolve approval: %w", err)
	}

	nextRunStatus := "RUNNING"
	if status == "REJECTED" {
		nextRunStatus = "REJECTED"
	}
	_ = e.store.UpdateRunStatus(ctx, ap.RunID, nextRunStatus)
	return ap, nil
}

func (e *Engine) signToken(runID, eventID uuid.UUID, argsHash string, expUnix int64) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	payload := fmt.Sprintf("%s:%s:%s:%d:%s", runID.String(), eventID.String(), argsHash[:16], expUnix, hex.EncodeToString(nonce))
	encoded := base64.RawURLEncoding.EncodeToString([]byte(payload))
	mac := hmac.New(sha256.New, e.hmacSecret)
	mac.Write([]byte(encoded))
	sig := hex.EncodeToString(mac.Sum(nil))
	return encoded + "." + sig, nil
}

func (e *Engine) verifyTokenSignature(rawToken string) error {
	encoded, sigHex, ok := strings.Cut(rawToken, ".")
	if !ok || encoded == "" || sigHex == "" {
		return fmt.Errorf("malformed resume token")
	}
	mac := hmac.New(sha256.New, e.hmacSecret)
	mac.Write([]byte(encoded))
	expectedSig := mac.Sum(nil)
	gotSig, err := hex.DecodeString(sigHex)
	if err != nil || !hmac.Equal(expectedSig, gotSig) {
		return fmt.Errorf("invalid resume token signature")
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return fmt.Errorf("corrupt token payload")
	}
	parts := strings.Split(string(rawPayload), ":")
	if len(parts) != 5 {
		return fmt.Errorf("unexpected token payload format")
	}
	expUnix, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || time.Now().UTC().Unix() > expUnix {
		return fmt.Errorf("resume token expired")
	}
	return nil
}

func (e *Engine) dispatchWebhook(webhookURL string, ap store.Approval, token, argsJSON string) {
	body, _ := json.Marshal(map[string]any{
		"event":        "crestrel.approval_required",
		"approval_id":  ap.ApprovalID,
		"run_id":       ap.RunID,
		"tool_name":    ap.ToolName,
		"args_hash":    ap.ToolArgsHash,
		"arguments":    json.RawMessage(argsJSON),
		"resume_token": token,
		"expires_at":   ap.ExpiresAt,
	})
	mac := hmac.New(sha256.New, e.hmacSecret)
	mac.Write(body)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	for attempt := 0; attempt < 3; attempt++ {
		req, err := http.NewRequest(http.MethodPost, webhookURL, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Crestrel-Signature-256", sig)
		resp, err := e.httpClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode < 500 {
				return
			}
		}
		time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
	}
}

func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func matchGlob(pattern, name string) bool {
	if pattern == "*" {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(name, strings.TrimSuffix(pattern, "*"))
	}
	if strings.HasPrefix(pattern, "*") {
		return strings.HasSuffix(name, strings.TrimPrefix(pattern, "*"))
	}
	return pattern == name
}

// SuspendForApproval scrubs PII in tool args, logs APPROVAL_REQUESTED, issues an HMAC token, and returns a client payload.
func (e *Engine) SuspendForApproval(
	ctx context.Context,
	scanner *pii.Scanner,
	devReturnToken bool,
	runID uuid.UUID,
	parentEvID *uuid.UUID,
	eval Evaluation,
	toolCall *canonical.ToolCall,
	rawArgs string,
) (map[string]any, error) {
	sanitizedArgs := rawArgs
	if scanner != nil {
		sanitizedArgs, _ = scanner.ScanJSONPayload(rawArgs)
	}
	argsHash := canonical.HashToolCall(eval.ToolName, rawArgs)

	var argPayload any = sanitizedArgs
	if json.Valid([]byte(sanitizedArgs)) {
		argPayload = json.RawMessage(sanitizedArgs)
	}

	var issued IssuedApproval
	if e.store != nil {
		ev, err := e.store.AppendEvent(ctx, store.Event{
			RunID:         runID,
			ParentEventID: parentEvID,
			NodeType:      "APPROVAL_REQUESTED",
			CanonicalHash: argsHash,
			Payload: canonical.MustJSON(map[string]any{
				"tool_name": eval.ToolName,
				"arguments": argPayload,
				"tier":      eval.Tier,
			}),
		})
		if err != nil {
			return nil, err
		}
		issued, err = e.IssueApproval(ctx, runID, ev.EventID, eval.ToolName, sanitizedArgs)
		if err != nil {
			return nil, err
		}
		_ = e.store.UpdateRunStatus(ctx, runID, "AWAITING_APPROVAL")
	}

	body := map[string]any{
		"status":      "AWAITING_APPROVAL",
		"run_id":      runID,
		"approval_id": issued.Approval.ApprovalID,
		"evaluation":  eval,
	}
	if toolCall != nil {
		tc := *toolCall
		tc.Arguments = sanitizedArgs
		body["tool_call"] = tc
	}
	if devReturnToken {
		body["resume_token"] = issued.ResumeToken
		body["approval_url"] = fmt.Sprintf("/v1/approvals/%s/resolve", issued.ResumeToken)
	}
	return body, nil
}

func compilePolicyPatterns(rules []config.CapabilityRule) []map[string]*regexp.Regexp {
	out := make([]map[string]*regexp.Regexp, len(rules))
	for i, rule := range rules {
		if len(rule.ArgPatterns) == 0 {
			continue
		}
		m := make(map[string]*regexp.Regexp, len(rule.ArgPatterns))
		for k, pat := range rule.ArgPatterns {
			re, err := regexp.Compile(pat)
			if err != nil {
				log.Printf("invalid arg_pattern for tool %q key %q: %v", rule.Tool, k, err)
				continue
			}
			m[k] = re
		}
		out[i] = m
	}
	return out
}

func matchArgPatterns(pre map[string]*regexp.Regexp, patterns map[string]string, args map[string]any) bool {
	if args == nil {
		return false
	}
	for k := range patterns {
		val, ok := args[k]
		if !ok {
			return false
		}
		re := pre[k]
		if re == nil || !re.MatchString(fmt.Sprint(val)) {
			return false
		}
	}
	return true
}
