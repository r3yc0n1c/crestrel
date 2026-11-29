package replay

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/crestrel/crestrel/services/gateway/internal/canonical"
	"github.com/crestrel/crestrel/services/gateway/internal/config"
	"github.com/crestrel/crestrel/services/gateway/internal/pii"
	"github.com/crestrel/crestrel/services/gateway/internal/policy"
	"github.com/crestrel/crestrel/services/gateway/internal/store"
	"github.com/google/uuid"
)

type ForkRequest struct {
	StepSeq        int                        `json:"step_seq"`
	SystemPrompt   string                     `json:"system_prompt,omitempty"`
	Model          string                     `json:"model,omitempty"`
	Temperature    *float64                   `json:"temperature,omitempty"`
	Seed           *int64                     `json:"seed,omitempty"`
	PolicyOverride *config.CapabilitiesPolicy `json:"policy_override,omitempty"`
	Mode           string                     `json:"mode,omitempty"` // deterministic (default) | side_effects_mocked
}

type MockedToolResult struct {
	ToolCallID    string          `json:"tool_call_id"`
	ToolName      string          `json:"tool_name"`
	Arguments     string          `json:"arguments"`
	Output        json.RawMessage `json:"output"`
	Mocked        bool            `json:"mocked"`
	SourceEventID uuid.UUID       `json:"source_event_id,omitempty"`
	ArgDrift      bool            `json:"arg_drift"`
}

type ForkResult struct {
	ForkedRun   store.Run          `json:"forked_run"`
	Response    canonical.Response `json:"response"`
	MockedTools []MockedToolResult `json:"mocked_tools,omitempty"`
	DAG         store.RunDAG       `json:"dag"`
}

type UpstreamCaller func(ctx context.Context, req canonical.Request) (canonical.Response, error)
type ToolRunner func(toolName, argsJSON string) json.RawMessage

type Engine struct {
	store      *store.Store
	scanner    *pii.Scanner
	policy     *policy.Engine
	caller     UpstreamCaller
	toolRunner ToolRunner
}

func NewEngine(st *store.Store, sc *pii.Scanner, pol *policy.Engine, caller UpstreamCaller, toolRunner ToolRunner) *Engine {
	return &Engine{
		store:      st,
		scanner:    sc,
		policy:     pol,
		caller:     caller,
		toolRunner: toolRunner,
	}
}

// ForkRun clones immutable events 1..StepSeq-1 into a branched run and replays from StepSeq.
func (e *Engine) ForkRun(ctx context.Context, sourceRunID uuid.UUID, req ForkRequest) (ForkResult, error) {
	sourceDAG, err := e.store.GetRunDAG(ctx, sourceRunID)
	if err != nil {
		return ForkResult{}, fmt.Errorf("load source run: %w", err)
	}
	if len(sourceDAG.Events) == 0 {
		return ForkResult{}, fmt.Errorf("source run %s has no events", sourceRunID)
	}
	stepSeq := req.StepSeq
	if stepSeq <= 0 || stepSeq > len(sourceDAG.Events) {
		stepSeq = len(sourceDAG.Events)
	}

	model := req.Model
	if model == "" {
		model = sourceDAG.Run.Model
	}
	mode := fallbackStr(req.Mode, "deterministic")

	forkedRun, err := e.store.CreateRun(
		ctx,
		sourceDAG.Run.TenantID,
		sourceDAG.Run.Protocol,
		model,
		"RUNNING",
		&sourceRunID,
		&stepSeq,
		map[string]any{
			"replay_mode":   mode,
			"system_prompt": req.SystemPrompt,
		},
	)
	if err != nil {
		return ForkResult{}, fmt.Errorf("create forked run: %w", err)
	}

	var lastEventID *uuid.UUID
	for _, ev := range sourceDAG.Events {
		if ev.SeqNo >= stepSeq {
			break
		}
		srcID := ev.EventID
		cloned, err := e.store.AppendEvent(ctx, store.Event{
			RunID:             forkedRun.RunID,
			ParentEventID:     lastEventID,
			ForkSourceEventID: &srcID,
			NodeType:          ev.NodeType,
			PromptHash:        ev.PromptHash,
			CanonicalHash:     ev.CanonicalHash,
			Payload:           ev.Payload,
			RedactionAudit:    ev.RedactionAudit,
			LatencyMs:         0,
		})
		if err != nil {
			_ = e.store.UpdateRunStatus(ctx, forkedRun.RunID, "FAILED")
			return ForkResult{}, fmt.Errorf("clone prefix event seq %d: %w", ev.SeqNo, err)
		}
		id := cloned.EventID
		lastEventID = &id
	}

	replayReq := extractRequestAtStep(sourceDAG, stepSeq, model)
	if req.SystemPrompt != "" {
		replayReq = overrideSystemPrompt(replayReq, req.SystemPrompt)
	}
	if req.Temperature != nil {
		replayReq.Temperature = req.Temperature
	}
	if req.Seed != nil {
		replayReq.Seed = req.Seed
	}
	replayReq.Stream = false

	if e.scanner != nil {
		sanitizedMsgs, findings := e.scanner.ScanMessages(replayReq.Messages)
		replayReq.Messages = sanitizedMsgs
		if len(findings) > 0 {
			auditBytes, _ := json.Marshal(findings)
			ev, err := e.store.AppendEvent(ctx, store.Event{
				RunID:          forkedRun.RunID,
				ParentEventID:  lastEventID,
				NodeType:       "PII_REDACTED",
				PromptHash:     replayReq.PromptHash(),
				Payload:        canonical.MustJSON(map[string]any{"findings": len(findings)}),
				RedactionAudit: auditBytes,
			})
			if err != nil {
				_ = e.store.UpdateRunStatus(ctx, forkedRun.RunID, "FAILED")
				return ForkResult{}, err
			}
			lastEventID = &ev.EventID
		}
	}

	reqEv, err := e.store.AppendEvent(ctx, store.Event{
		RunID:         forkedRun.RunID,
		ParentEventID: lastEventID,
		NodeType:      "LLM_REQUEST",
		PromptHash:    replayReq.PromptHash(),
		Payload:       canonical.MustJSON(replayReq),
	})
	if err != nil {
		_ = e.store.UpdateRunStatus(ctx, forkedRun.RunID, "FAILED")
		return ForkResult{}, err
	}
	lastEventID = &reqEv.EventID

	start := time.Now()
	resp, err := e.caller(ctx, replayReq)
	if err != nil {
		_, _ = e.store.AppendEvent(ctx, store.Event{
			RunID:         forkedRun.RunID,
			ParentEventID: lastEventID,
			NodeType:      "ERROR",
			Payload:       canonical.MustJSON(map[string]string{"error": err.Error()}),
			LatencyMs:     float64(time.Since(start).Microseconds()) / 1000.0,
		})
		_ = e.store.UpdateRunStatus(ctx, forkedRun.RunID, "FAILED")
		return ForkResult{}, fmt.Errorf("replay upstream call: %w", err)
	}

	respEv, err := e.store.AppendEvent(ctx, store.Event{
		RunID:         forkedRun.RunID,
		ParentEventID: lastEventID,
		NodeType:      "LLM_RESPONSE",
		PromptHash:    replayReq.PromptHash(),
		Payload:       canonical.MustJSON(resp),
		LatencyMs:     float64(time.Since(start).Microseconds()) / 1000.0,
		TokensIn:      resp.TokensIn,
		TokensOut:     resp.TokensOut,
	})
	if err != nil {
		_ = e.store.UpdateRunStatus(ctx, forkedRun.RunID, "FAILED")
		return ForkResult{}, err
	}
	lastEventID = &respEv.EventID

	var mockedTools []MockedToolResult
	finalStatus := "COMPLETED"

	if len(resp.ToolCalls) > 0 {
		suspended := false
		for _, tc := range resp.ToolCalls {
			eval := e.policy.EvaluateTool(tc.Name, tc.Arguments, req.PolicyOverride)
			argsHash := canonical.HashToolCall(tc.Name, tc.Arguments)

			if eval.Effect == policy.EffectDeny {
				denyEv, err := e.store.AppendEvent(ctx, store.Event{
					RunID:         forkedRun.RunID,
					ParentEventID: lastEventID,
					NodeType:      "POLICY_DENIED",
					CanonicalHash: argsHash,
					Payload:       canonical.MustJSON(eval),
				})
				if err != nil {
					_ = e.store.UpdateRunStatus(ctx, forkedRun.RunID, "FAILED")
					return ForkResult{}, err
				}
				lastEventID = &denyEv.EventID
				finalStatus = "FAILED"
				suspended = true
				break
			}

			// In side_effects_mocked mode, safe READ tools execute live while WRITE/DELETE mock from lineage.
			if mode == "side_effects_mocked" && eval.Tier == "READ" && eval.Effect == policy.EffectAllow && e.toolRunner != nil {
				out := e.toolRunner(tc.Name, tc.Arguments)
				execEv, err := e.store.AppendEvent(ctx, store.Event{
					RunID:         forkedRun.RunID,
					ParentEventID: lastEventID,
					NodeType:      "TOOL_EXECUTED",
					CanonicalHash: argsHash,
					Payload:       canonical.MustJSON(map[string]any{"tool_name": tc.Name, "arguments": tc.Arguments, "output": out}),
				})
				if err != nil {
					_ = e.store.UpdateRunStatus(ctx, forkedRun.RunID, "FAILED")
					return ForkResult{}, err
				}
				lastEventID = &execEv.EventID
				mockedTools = append(mockedTools, MockedToolResult{
					ToolCallID:    tc.ID,
					ToolName:      tc.Name,
					Arguments:     tc.Arguments,
					Output:        out,
					Mocked:        false,
					SourceEventID: execEv.EventID,
				})
				continue
			}

			rec, found, drifted, err := e.store.FindRecordedToolOutput(ctx, forkedRun.RunID, tc.Name, argsHash)
			if err != nil {
				_ = e.store.UpdateRunStatus(ctx, forkedRun.RunID, "FAILED")
				return ForkResult{}, err
			}
			if !found {
				// Never fabricate a mocked success for an unrecorded WRITE/DELETE tool call.
				if eval.Effect == policy.EffectRequireApproval {
					if _, err := e.policy.SuspendForApproval(ctx, e.scanner, false, forkedRun.RunID, lastEventID, eval, nil, tc.Arguments); err != nil {
						_ = e.store.UpdateRunStatus(ctx, forkedRun.RunID, "FAILED")
						return ForkResult{}, err
					}
					finalStatus = "AWAITING_APPROVAL"
					suspended = true
					break
				}
				if errEv, err := e.store.AppendEvent(ctx, store.Event{
					RunID:         forkedRun.RunID,
					ParentEventID: lastEventID,
					NodeType:      "ERROR",
					CanonicalHash: argsHash,
					Payload:       canonical.MustJSON(map[string]string{"error": "no recorded tool output in lineage", "tool_name": tc.Name}),
				}); err == nil {
					lastEventID = &errEv.EventID
				}
				finalStatus = "FAILED"
				suspended = true
				break
			}

			var recPayload struct {
				Output json.RawMessage `json:"output"`
			}
			output := rec.Payload
			if json.Unmarshal(rec.Payload, &recPayload) == nil && len(recPayload.Output) > 0 {
				output = recPayload.Output
			}
			mRes := MockedToolResult{
				ToolCallID:    tc.ID,
				ToolName:      tc.Name,
				Arguments:     tc.Arguments,
				Output:        output,
				Mocked:        true,
				SourceEventID: rec.EventID,
				ArgDrift:      drifted,
			}
			mockedTools = append(mockedTools, mRes)

			mockEv, err := e.store.AppendEvent(ctx, store.Event{
				RunID:         forkedRun.RunID,
				ParentEventID: lastEventID,
				NodeType:      "TOOL_MOCKED",
				CanonicalHash: argsHash,
				Payload:       canonical.MustJSON(mRes),
			})
			if err != nil {
				_ = e.store.UpdateRunStatus(ctx, forkedRun.RunID, "FAILED")
				return ForkResult{}, err
			}
			lastEventID = &mockEv.EventID
		}

		if !suspended && len(mockedTools) > 0 {
			followUp := replayReq
			followUp.Messages = append(append([]canonical.Message(nil), replayReq.Messages...), canonical.Message{
				Role:      "assistant",
				Content:   resp.Content,
				ToolCalls: resp.ToolCalls,
			})
			for _, mt := range mockedTools {
				followUp.Messages = append(followUp.Messages, canonical.Message{
					Role:       "tool",
					ToolCallID: mt.ToolCallID,
					Name:       mt.ToolName,
					Content:    string(mt.Output),
				})
			}
			t2Start := time.Now()
			finalResp, err := e.caller(ctx, followUp)
			if err != nil {
				_, _ = e.store.AppendEvent(ctx, store.Event{
					RunID:         forkedRun.RunID,
					ParentEventID: lastEventID,
					NodeType:      "ERROR",
					PromptHash:    followUp.PromptHash(),
					Payload:       canonical.MustJSON(map[string]string{"error": err.Error()}),
					LatencyMs:     float64(time.Since(t2Start).Microseconds()) / 1000.0,
				})
				_ = e.store.UpdateRunStatus(ctx, forkedRun.RunID, "FAILED")
				return ForkResult{}, fmt.Errorf("replay follow-up upstream call: %w", err)
			}
			resp = finalResp
			if _, err := e.store.AppendEvent(ctx, store.Event{
				RunID:         forkedRun.RunID,
				ParentEventID: lastEventID,
				NodeType:      "LLM_RESPONSE",
				PromptHash:    followUp.PromptHash(),
				Payload:       canonical.MustJSON(finalResp),
				LatencyMs:     float64(time.Since(t2Start).Microseconds()) / 1000.0,
				TokensIn:      finalResp.TokensIn,
				TokensOut:     finalResp.TokensOut,
			}); err != nil {
				_ = e.store.UpdateRunStatus(ctx, forkedRun.RunID, "FAILED")
				return ForkResult{}, err
			}
		}
	}

	_ = e.store.UpdateRunStatus(ctx, forkedRun.RunID, finalStatus)
	dag, err := e.store.GetRunDAG(ctx, forkedRun.RunID)
	if err != nil {
		return ForkResult{}, err
	}
	return ForkResult{
		ForkedRun:   dag.Run,
		Response:    resp,
		MockedTools: mockedTools,
		DAG:         dag,
	}, nil
}

func extractRequestAtStep(dag store.RunDAG, stepSeq int, model string) canonical.Request {
	for i := len(dag.Events) - 1; i >= 0; i-- {
		ev := dag.Events[i]
		if ev.SeqNo <= stepSeq && ev.NodeType == "LLM_REQUEST" {
			var req canonical.Request
			if json.Unmarshal(ev.Payload, &req) == nil && len(req.Messages) > 0 {
				req.Model = model
				return req
			}
		}
	}
	return canonical.Request{
		Protocol: canonical.Protocol(dag.Run.Protocol),
		Model:    model,
		Messages: []canonical.Message{{Role: "user", Content: "Replay step " + fmt.Sprint(stepSeq)}},
	}
}

func overrideSystemPrompt(req canonical.Request, sys string) canonical.Request {
	msgs := make([]canonical.Message, 0, len(req.Messages)+1)
	replaced := false
	for _, m := range req.Messages {
		if m.Role == "system" && !replaced {
			msgs = append(msgs, canonical.Message{Role: "system", Content: sys})
			replaced = true
			continue
		}
		msgs = append(msgs, m)
	}
	if !replaced {
		msgs = append([]canonical.Message{{Role: "system", Content: sys}}, msgs...)
	}
	req.Messages = msgs
	return req
}

func fallbackStr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}
