package replay

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crestrel/crestrel/services/gateway/internal/canonical"
	"github.com/crestrel/crestrel/services/gateway/internal/config"
	"github.com/crestrel/crestrel/services/gateway/internal/pii"
	"github.com/crestrel/crestrel/services/gateway/internal/policy"
	"github.com/crestrel/crestrel/services/gateway/internal/store"
)

func TestTimeTravelForkMocksSideEffectsWithoutLiveToolCall(t *testing.T) {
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

	// Seed an original run that executed a side-effecting write_refund tool call and then failed at step 3.
	origRun, err := st.CreateRun(ctx, "tenant-replay", "openai", "llama-3.2-3b", "FAILED", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	_, _ = st.AppendEvent(ctx, store.Event{
		RunID:    origRun.RunID,
		NodeType: "LLM_REQUEST",
		Payload: canonical.MustJSON(canonical.Request{
			Protocol: canonical.ProtocolOpenAI,
			Model:    "llama-3.2-3b",
			Messages: []canonical.Message{{Role: "user", Content: "Refund order 99"}},
		}),
	})
	_, _ = st.AppendEvent(ctx, store.Event{
		RunID:         origRun.RunID,
		NodeType:      "TOOL_EXECUTED",
		CanonicalHash: canonical.HashToolCall("write_refund", `{"order_id":99}`),
		Payload:       json.RawMessage(`{"tool_name":"write_refund","arguments":{"order_id":99},"output":{"refund_id":"ref_777","status":"credited"}}`),
	})
	_, _ = st.AppendEvent(ctx, store.Event{
		RunID:    origRun.RunID,
		NodeType: "ERROR",
		Payload:  json.RawMessage(`{"error":"upstream timeout during final summary"}`),
	})

	var llmCalls atomic.Int32
	caller := func(_ context.Context, req canonical.Request) (canonical.Response, error) {
		n := llmCalls.Add(1)
		if n == 1 {
			return canonical.Response{
				ID:    "resp_1",
				Model: req.Model,
				ToolCalls: []canonical.ToolCall{{
					ID:        "tc_1",
					Name:      "write_refund",
					Arguments: `{"order_id":99}`,
				}},
			}, nil
		}
		// Final synthesis turn receives the mocked output from Postgres without running external refund API!
		return canonical.Response{
			ID:      "resp_2",
			Model:   req.Model,
			Content: "Refund ref_777 confirmed from replay mock.",
		}, nil
	}

	eng := NewEngine(st, pii.NewScanner("regex", []string{"EMAIL"}, nil), policy.NewEngine(pol, "sec", st), caller, nil)
	res, err := eng.ForkRun(ctx, origRun.RunID, ForkRequest{
		StepSeq:      2,
		SystemPrompt: "Summarize refund clearly.",
		Model:        "phi-4-mini",
	})
	if err != nil {
		t.Fatalf("ForkRun failed: %v", err)
	}
	if len(res.MockedTools) != 1 || !res.MockedTools[0].Mocked || res.MockedTools[0].ArgDrift {
		t.Fatalf("expected 1 exact mocked tool without drift, got %+v", res.MockedTools)
	}
	if res.ForkedRun.ForkedFromRunID == nil || *res.ForkedRun.ForkedFromRunID != origRun.RunID {
		t.Fatalf("expected forked_from_run_id=%s", origRun.RunID)
	}
	if res.Response.Content != "Refund ref_777 confirmed from replay mock." {
		t.Fatalf("unexpected final response: %+v", res.Response)
	}

	// Verify unrecorded WRITE/DELETE during replay suspends for HITL rather than fabricating mock success.
	unrecordedCaller := func(_ context.Context, req canonical.Request) (canonical.Response, error) {
		return canonical.Response{
			ID:        "resp_unrec",
			Model:     req.Model,
			ToolCalls: []canonical.ToolCall{{ID: "tc_del", Name: "delete_user", Arguments: `{"id":"u1"}`}},
		}, nil
	}
	eng2 := NewEngine(st, pii.NewScanner("regex", []string{"EMAIL"}, nil), policy.NewEngine(pol, "sec", st), unrecordedCaller, nil)
	res2, err := eng2.ForkRun(ctx, origRun.RunID, ForkRequest{StepSeq: 2})
	if err != nil || res2.ForkedRun.Status != "AWAITING_APPROVAL" {
		t.Fatalf("expected AWAITING_APPROVAL for unrecorded DELETE in replay, got status=%s err=%v", res2.ForkedRun.Status, err)
	}

	// Verify follow-up LLM failure after tool mocking returns error instead of succeeding cleanly.
	var failStep atomic.Int32
	followFailCaller := func(_ context.Context, req canonical.Request) (canonical.Response, error) {
		if failStep.Add(1) == 1 {
			return canonical.Response{
				ID:        "resp_tool",
				Model:     req.Model,
				ToolCalls: []canonical.ToolCall{{ID: "tc_1", Name: "write_refund", Arguments: `{"order_id":99}`}},
			}, nil
		}
		return canonical.Response{}, errors.New("upstream follow-up failure")
	}
	eng3 := NewEngine(st, pii.NewScanner("regex", []string{"EMAIL"}, nil), policy.NewEngine(pol, "sec", st), followFailCaller, nil)
	if _, err := eng3.ForkRun(ctx, origRun.RunID, ForkRequest{StepSeq: 2}); err == nil {
		t.Fatalf("expected ForkRun to fail when follow-up LLM call fails")
	}
}
