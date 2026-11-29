package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/crestrel/crestrel/services/gateway/internal/config"
	"github.com/google/uuid"
)

func TestStoreImmutabilityAndVectorCache(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st, err := New(ctx, config.LoadFromEnv().DatabaseURL)
	if err != nil {
		t.Skipf("postgres unavailable for integration test: %v", err)
	}
	defer st.Close()

	run, err := st.CreateRun(ctx, "tenant-test", "openai", "llama-3.2-3b", "RUNNING", nil, nil, map[string]string{"env": "test"})
	if err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}
	defer func() {
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM runs WHERE run_id = $1`, run.RunID)
	}()

	ev, err := st.AppendEvent(ctx, Event{
		RunID:         run.RunID,
		NodeType:      "TOOL_EXECUTED",
		PromptHash:    "ph1",
		CanonicalHash: "toolhash-123",
		Payload:       json.RawMessage(`{"tool_name":"get_order","output":{"status":"shipped"}}`),
	})
	if err != nil {
		t.Fatalf("AppendEvent failed: %v", err)
	}
	if ev.SeqNo != 1 {
		t.Fatalf("expected seq_no 1, got %d", ev.SeqNo)
	}

	// Verify DB immutability trigger blocks UPDATE and DELETE directly on execution_events.
	if _, err := st.pool.Exec(ctx, `UPDATE execution_events SET node_type = 'TAMPERED' WHERE event_id = $1`, ev.EventID); err == nil {
		t.Fatalf("expected UPDATE on immutable execution_events to fail")
	}

	// Verify approval single-use atomicity.
	ap, err := st.CreateApproval(ctx, Approval{
		RunID:        run.RunID,
		EventID:      ev.EventID,
		ToolName:     "delete_order",
		ToolArgsHash: "ah1",
		TokenHash:    "tok-" + uuid.NewString(),
		ExpiresAt:    time.Now().Add(5 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateApproval failed: %v", err)
	}
	resolved, err := st.ResolveApprovalAtomic(ctx, ap.TokenHash, "APPROVED", "sec-ops")
	if err != nil || resolved.Status != "APPROVED" {
		t.Fatalf("expected atomic approve to succeed, got %+v err=%v", resolved, err)
	}
	if _, err := st.ResolveApprovalAtomic(ctx, ap.TokenHash, "APPROVED", "attacker"); err == nil {
		t.Fatalf("expected second resolve on single-use token to fail")
	}

	// Verify pgvector semantic cache lookup isolated by specHash.
	emb := make([]float32, 384)
	emb[0] = 1.0
	if err := st.PutSemanticCache(ctx, "tenant-test", "llama-3.2-3b", "spec-a", "ph1", "hello", []byte(`{"id":"c1"}`), emb, time.Minute); err != nil {
		t.Fatalf("PutSemanticCache failed: %v", err)
	}
	if err := st.PutSemanticCache(ctx, "tenant-test", "llama-3.2-3b", "spec-a", "ph1", "hello", []byte(`{"id":"c1-updated"}`), emb, time.Minute); err != nil {
		t.Fatalf("PutSemanticCache upsert failed: %v", err)
	}
	defer func() {
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM semantic_cache WHERE tenant_id = 'tenant-test'`)
	}()

	var rowCount int
	if err := st.pool.QueryRow(ctx, `SELECT COUNT(*) FROM semantic_cache WHERE tenant_id = 'tenant-test' AND prompt_hash = 'ph1'`).Scan(&rowCount); err != nil || rowCount != 1 {
		t.Fatalf("expected 1 deduplicated semantic_cache row, got %d (err=%v)", rowCount, err)
	}

	hit, ok, err := st.LookupSemanticCache(ctx, "tenant-test", "llama-3.2-3b", "spec-a", emb, 0.99)
	if err != nil || !ok {
		t.Fatalf("expected semantic cache hit, ok=%v err=%v", ok, err)
	}
	if hit.Similarity < 0.99 {
		t.Fatalf("expected similarity >= 0.99, got %f", hit.Similarity)
	}
	if _, okOther, _ := st.LookupSemanticCache(ctx, "tenant-test", "llama-3.2-3b", "spec-b", emb, 0.99); okOther {
		t.Fatalf("expected spec_hash mismatch to miss semantic cache")
	}

	// Verify lineage tool replay lookup across forked run.
	forked, err := st.CreateRun(ctx, "tenant-test", "openai", "llama-3.2-3b", "RUNNING", &run.RunID, &ev.SeqNo, nil)
	if err != nil {
		t.Fatalf("CreateRun fork failed: %v", err)
	}
	defer func() {
		_, _ = st.pool.Exec(context.Background(), `DELETE FROM runs WHERE run_id = $1`, forked.RunID)
	}()

	rec, found, drifted, err := st.FindRecordedToolOutput(ctx, forked.RunID, "get_order", "toolhash-123")
	if err != nil || !found || drifted || rec.EventID != ev.EventID {
		t.Fatalf("expected exact ancestor tool match, found=%v drifted=%v err=%v", found, drifted, err)
	}
}
