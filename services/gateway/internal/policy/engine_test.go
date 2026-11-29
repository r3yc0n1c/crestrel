package policy

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/crestrel/crestrel/services/gateway/internal/config"
	"github.com/crestrel/crestrel/services/gateway/internal/store"
	"github.com/google/uuid"
)

func TestEvaluateCapabilityRules(t *testing.T) {
	pol, err := config.LoadPolicy("../../../../deploy/policies/default.yaml")
	if err != nil {
		t.Fatalf("LoadPolicy failed: %v", err)
	}
	eng := NewEngine(pol, "secret", nil)

	evRead := eng.EvaluateTool("get_customer_orders", `{"id":1}`, nil)
	if evRead.Effect != EffectAllow || evRead.Tier != "READ" {
		t.Fatalf("expected READ ALLOW for get_*, got %+v", evRead)
	}

	evSelect := eng.EvaluateTool("exec_sql", `{"query":"SELECT id FROM users"}`, nil)
	if evSelect.Effect != EffectAllow || evSelect.Tier != "READ" {
		t.Fatalf("expected SELECT exec_sql to be READ ALLOW, got %+v", evSelect)
	}

	evDeleteSQL := eng.EvaluateTool("exec_sql", `{"query":"DELETE FROM users WHERE id=1"}`, nil)
	if evDeleteSQL.Effect != EffectRequireApproval || evDeleteSQL.Tier != "WRITE" {
		t.Fatalf("expected DELETE exec_sql to require approval, got %+v", evDeleteSQL)
	}

	evStackedSQL := eng.EvaluateTool("exec_sql", `{"query":"SELECT id FROM users; DELETE FROM users"}`, nil)
	if evStackedSQL.Effect != EffectRequireApproval || evStackedSQL.Tier != "WRITE" {
		t.Fatalf("expected stacked SELECT;DELETE exec_sql to require approval, got %+v", evStackedSQL)
	}

	evShell := eng.EvaluateTool("shell_exec", `{"cmd":"rm -rf /"}`, nil)
	if evShell.Effect != EffectDeny {
		t.Fatalf("expected shell_exec DENY, got %+v", evShell)
	}
}

func TestSignedResumeTokenTamperAndReplayRejected(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st, err := store.New(ctx, config.LoadFromEnv().DatabaseURL)
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	defer st.Close()

	pol := config.DefaultPolicy()
	eng := NewEngine(pol, "super-secret-hmac-key", st)

	run, err := st.CreateRun(ctx, "tenant-hitl", "tool", "llama-3.2-3b", "AWAITING_APPROVAL", nil, nil, nil)
	if err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}
	ev, err := st.AppendEvent(ctx, store.Event{
		RunID:    run.RunID,
		NodeType: "APPROVAL_REQUESTED",
		Payload:  []byte(`{"tool":"delete_invoice"}`),
	})
	if err != nil {
		t.Fatalf("AppendEvent failed: %v", err)
	}

	issued, err := eng.IssueApproval(ctx, run.RunID, ev.EventID, "delete_invoice", `{"id":"inv_9"}`)
	if err != nil {
		t.Fatalf("IssueApproval failed: %v", err)
	}

	// Tampered signature must fail.
	tampered := issued.ResumeToken[:len(issued.ResumeToken)-2] + "00"
	if strings.EqualFold(tampered, issued.ResumeToken) {
		tampered = issued.ResumeToken[:len(issued.ResumeToken)-2] + "ff"
	}
	if _, err := eng.VerifyAndResolve(ctx, tampered, "approve", "mallory"); err == nil {
		t.Fatalf("expected tampered token rejection")
	}

	// Valid single-use resolve succeeds once with preserved tool args, second attempt fails.
	ap, err := eng.VerifyAndResolve(ctx, issued.ResumeToken, "approve", "alice-sec")
	if err != nil || ap.Status != "APPROVED" {
		t.Fatalf("expected approval success, got %+v err=%v", ap, err)
	}
	if string(ap.ToolArgs) != `{"id":"inv_9"}` && string(ap.ToolArgs) != `{"id": "inv_9"}` {
		t.Fatalf("expected preserved tool args, got %s", string(ap.ToolArgs))
	}
	if _, err := eng.VerifyAndResolve(ctx, issued.ResumeToken, "approve", "replay"); err == nil {
		t.Fatalf("expected single-use replay rejection")
	}
	_ = uuid.Nil
}
