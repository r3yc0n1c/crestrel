package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pgvector "github.com/pgvector/pgvector-go"
)

type Run struct {
	RunID           uuid.UUID       `json:"run_id"`
	TenantID        string          `json:"tenant_id"`
	Protocol        string          `json:"protocol"`
	Model           string          `json:"model"`
	Status          string          `json:"status"`
	ForkedFromRunID *uuid.UUID      `json:"forked_from_run_id,omitempty"`
	ForkStepSeq     *int            `json:"fork_step_seq,omitempty"`
	Metadata        json.RawMessage `json:"metadata"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

type Event struct {
	EventID           uuid.UUID       `json:"event_id"`
	RunID             uuid.UUID       `json:"run_id"`
	SeqNo             int             `json:"seq_no"`
	ParentEventID     *uuid.UUID      `json:"parent_event_id,omitempty"`
	ForkSourceEventID *uuid.UUID      `json:"fork_source_event_id,omitempty"`
	NodeType          string          `json:"node_type"`
	PromptHash        string          `json:"prompt_hash"`
	CanonicalHash     string          `json:"canonical_hash"`
	Payload           json.RawMessage `json:"payload"`
	RedactionAudit    json.RawMessage `json:"redaction_audit"`
	LatencyMs         float64         `json:"latency_ms"`
	TokensIn          int             `json:"tokens_in"`
	TokensOut         int             `json:"tokens_out"`
	CostMicros        int64           `json:"cost_micros"`
	CreatedAt         time.Time       `json:"created_at"`
}

type Approval struct {
	ApprovalID   uuid.UUID       `json:"approval_id"`
	RunID        uuid.UUID       `json:"run_id"`
	EventID      uuid.UUID       `json:"event_id"`
	ToolName     string          `json:"tool_name"`
	ToolArgsHash string          `json:"tool_args_hash"`
	ToolArgs     json.RawMessage `json:"tool_args,omitempty"`
	TokenHash    string          `json:"-"`
	Status       string          `json:"status"`
	WebhookURL   string          `json:"webhook_url,omitempty"`
	ExpiresAt    time.Time       `json:"expires_at"`
	ResolvedBy   *string         `json:"resolved_by,omitempty"`
	ResolvedAt   *time.Time      `json:"resolved_at,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
}

type RunDAG struct {
	Run       Run        `json:"run"`
	Events    []Event    `json:"events"`
	Approvals []Approval `json:"approvals"`
}

type SemanticCacheHit struct {
	CacheID         uuid.UUID
	RedactedPrompt  string
	ResponsePayload json.RawMessage
	Similarity      float64
}

type MetricsSummary struct {
	TotalRuns        int64   `json:"total_runs"`
	TotalEvents      int64   `json:"total_events"`
	PendingApprovals int64   `json:"pending_approvals"`
	CacheHits        int64   `json:"cache_hits"`
	AvgLatencyMs     float64 `json:"avg_latency_ms"`
	TotalCostMicros  int64   `json:"total_cost_micros"`
}

var ErrTenantMismatch = errors.New("run belongs to a different tenant")

type Store struct {
	pool *pgxpool.Pool
}

func New(ctx context.Context, databaseURL string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	cfg.MaxConns = 32
	cfg.MinConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close() {
	if s != nil && s.pool != nil {
		s.pool.Close()
	}
}

func (s *Store) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

func (s *Store) CreateRun(ctx context.Context, tenantID, protocol, model, status string, forkedFrom *uuid.UUID, forkStep *int, metadata any) (Run, error) {
	metaBytes := []byte("{}")
	if metadata != nil {
		b, err := json.Marshal(metadata)
		if err != nil {
			return Run{}, fmt.Errorf("marshal run metadata: %w", err)
		}
		metaBytes = b
	}
	var r Run
	err := s.pool.QueryRow(ctx, `
		INSERT INTO runs (tenant_id, protocol, model, status, forked_from_run_id, fork_step_seq, metadata)
		VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb)
		RETURNING run_id, tenant_id, protocol, model, status, forked_from_run_id, fork_step_seq, metadata, created_at, updated_at
	`, tenantID, protocol, model, status, forkedFrom, forkStep, string(metaBytes)).Scan(
		&r.RunID, &r.TenantID, &r.Protocol, &r.Model, &r.Status,
		&r.ForkedFromRunID, &r.ForkStepSeq, &r.Metadata, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return Run{}, fmt.Errorf("insert run: %w", err)
	}
	return r, nil
}

func (s *Store) CreateRunWithID(ctx context.Context, runID uuid.UUID, tenantID, protocol, model, status string) (Run, error) {
	var r Run
	err := s.pool.QueryRow(ctx, `
		INSERT INTO runs (run_id, tenant_id, protocol, model, status)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (run_id) DO UPDATE SET updated_at = now()
		RETURNING run_id, tenant_id, protocol, model, status, forked_from_run_id, fork_step_seq, metadata, created_at, updated_at
	`, runID, tenantID, protocol, model, status).Scan(
		&r.RunID, &r.TenantID, &r.Protocol, &r.Model, &r.Status,
		&r.ForkedFromRunID, &r.ForkStepSeq, &r.Metadata, &r.CreatedAt, &r.UpdatedAt,
	)
	return r, err
}

// EnsureRunForTenant verifies an existing run belongs to tenantID or creates it when missing.
func (s *Store) EnsureRunForTenant(ctx context.Context, runID uuid.UUID, tenantID, protocol, model string) error {
	var existingTenant string
	err := s.pool.QueryRow(ctx, `SELECT tenant_id FROM runs WHERE run_id = $1`, runID).Scan(&existingTenant)
	if err == nil {
		if existingTenant != tenantID {
			return ErrTenantMismatch
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	_, err = s.CreateRunWithID(ctx, runID, tenantID, protocol, model, "RUNNING")
	return err
}

// BatchWriteAudit persists a batch of async runs and their events using two bulk UNNEST statements.
func (s *Store) BatchWriteAudit(ctx context.Context, runs []Run, events []Event) error {
	if s == nil || s.pool == nil || (len(runs) == 0 && len(events) == 0) {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if len(runs) > 0 {
		ids := make([]uuid.UUID, len(runs))
		tenants := make([]string, len(runs))
		protos := make([]string, len(runs))
		models := make([]string, len(runs))
		statuses := make([]string, len(runs))
		for i, r := range runs {
			ids[i] = r.RunID
			tenants[i] = r.TenantID
			protos[i] = r.Protocol
			models[i] = r.Model
			statuses[i] = r.Status
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO runs (run_id, tenant_id, protocol, model, status)
			SELECT * FROM unnest($1::uuid[], $2::text[], $3::text[], $4::text[], $5::text[])
			ON CONFLICT (run_id) DO UPDATE SET status = EXCLUDED.status, updated_at = now()
		`, ids, tenants, protos, models, statuses); err != nil {
			return err
		}
	}

	if len(events) > 0 {
		evIDs := make([]uuid.UUID, len(events))
		rIDs := make([]uuid.UUID, len(events))
		seqs := make([]int32, len(events))
		parentIDs := make([]*uuid.UUID, len(events))
		nodeTypes := make([]string, len(events))
		pHashes := make([]string, len(events))
		cHashes := make([]string, len(events))
		payloads := make([]string, len(events))
		audits := make([]string, len(events))
		lats := make([]float64, len(events))
		tIns := make([]int32, len(events))
		tOuts := make([]int32, len(events))
		costs := make([]int64, len(events))
		for i, ev := range events {
			if ev.EventID != uuid.Nil {
				evIDs[i] = ev.EventID
			} else {
				evIDs[i] = uuid.New()
			}
			rIDs[i] = ev.RunID
			seqs[i] = int32(ev.SeqNo)
			parentIDs[i] = ev.ParentEventID
			nodeTypes[i] = ev.NodeType
			pHashes[i] = ev.PromptHash
			cHashes[i] = ev.CanonicalHash
			if len(ev.Payload) > 0 {
				payloads[i] = string(ev.Payload)
			} else {
				payloads[i] = "{}"
			}
			if len(ev.RedactionAudit) > 0 {
				audits[i] = string(ev.RedactionAudit)
			} else {
				audits[i] = "[]"
			}
			lats[i] = ev.LatencyMs
			tIns[i] = int32(ev.TokensIn)
			tOuts[i] = int32(ev.TokensOut)
			costs[i] = ev.CostMicros
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO execution_events (
				event_id, run_id, seq_no, parent_event_id, node_type, prompt_hash, canonical_hash,
				payload, redaction_audit, latency_ms, tokens_in, tokens_out, cost_micros
			)
			SELECT event_id, run_id, seq_no, parent_event_id, node_type, prompt_hash, canonical_hash,
			       payload::jsonb, redaction_audit::jsonb, latency_ms, tokens_in, tokens_out, cost_micros
			FROM unnest(
				$1::uuid[], $2::uuid[], $3::int4[], $4::uuid[], $5::text[], $6::text[], $7::text[],
				$8::text[], $9::text[], $10::float8[], $11::int4[], $12::int4[], $13::int8[]
			) AS t(event_id, run_id, seq_no, parent_event_id, node_type, prompt_hash, canonical_hash, payload, redaction_audit, latency_ms, tokens_in, tokens_out, cost_micros)
			ON CONFLICT (run_id, seq_no) DO NOTHING
		`, evIDs, rIDs, seqs, parentIDs, nodeTypes, pHashes, cHashes, payloads, audits, lats, tIns, tOuts, costs); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) UpdateRunStatus(ctx context.Context, runID uuid.UUID, status string) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE runs SET status = $2, updated_at = now() WHERE run_id = $1
	`, runID, status)
	if err != nil {
		return fmt.Errorf("update run status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

func (s *Store) AppendEvent(ctx context.Context, ev Event) (Event, error) {
	if len(ev.Payload) == 0 {
		ev.Payload = []byte("{}")
	}
	if len(ev.RedactionAudit) == 0 {
		ev.RedactionAudit = []byte("[]")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Event{}, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var lockDummy int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM runs WHERE run_id = $1 FOR UPDATE`, ev.RunID).Scan(&lockDummy); err != nil {
		return Event{}, fmt.Errorf("lock run %s: %w", ev.RunID, err)
	}

	var nextSeq int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(seq_no), 0) + 1 FROM execution_events WHERE run_id = $1`, ev.RunID).Scan(&nextSeq); err != nil {
		return Event{}, fmt.Errorf("compute next seq: %w", err)
	}
	ev.SeqNo = nextSeq

	err = tx.QueryRow(ctx, `
		INSERT INTO execution_events (
			run_id, seq_no, parent_event_id, fork_source_event_id, node_type,
			prompt_hash, canonical_hash, payload, redaction_audit,
			latency_ms, tokens_in, tokens_out, cost_micros
		) VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8::jsonb, $9::jsonb,
			$10, $11, $12, $13
		)
		RETURNING event_id, created_at
	`, ev.RunID, ev.SeqNo, ev.ParentEventID, ev.ForkSourceEventID, ev.NodeType,
		ev.PromptHash, ev.CanonicalHash, string(ev.Payload), string(ev.RedactionAudit),
		ev.LatencyMs, ev.TokensIn, ev.TokensOut, ev.CostMicros,
	).Scan(&ev.EventID, &ev.CreatedAt)
	if err != nil {
		return Event{}, fmt.Errorf("insert execution_event: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Event{}, fmt.Errorf("commit event: %w", err)
	}
	return ev, nil
}

func (s *Store) ListRuns(ctx context.Context, limit int) ([]Run, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `
		SELECT run_id, tenant_id, protocol, model, status, forked_from_run_id, fork_step_seq, metadata, created_at, updated_at
		FROM runs
		ORDER BY created_at DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	defer rows.Close()

	var runs []Run
	for rows.Next() {
		var r Run
		if err := rows.Scan(
			&r.RunID, &r.TenantID, &r.Protocol, &r.Model, &r.Status,
			&r.ForkedFromRunID, &r.ForkStepSeq, &r.Metadata, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan run: %w", err)
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

func (s *Store) GetRunDAG(ctx context.Context, runID uuid.UUID) (RunDAG, error) {
	var dag RunDAG
	err := s.pool.QueryRow(ctx, `
		SELECT run_id, tenant_id, protocol, model, status, forked_from_run_id, fork_step_seq, metadata, created_at, updated_at
		FROM runs WHERE run_id = $1
	`, runID).Scan(
		&dag.Run.RunID, &dag.Run.TenantID, &dag.Run.Protocol, &dag.Run.Model, &dag.Run.Status,
		&dag.Run.ForkedFromRunID, &dag.Run.ForkStepSeq, &dag.Run.Metadata, &dag.Run.CreatedAt, &dag.Run.UpdatedAt,
	)
	if err != nil {
		return RunDAG{}, fmt.Errorf("get run %s: %w", runID, err)
	}

	evRows, err := s.pool.Query(ctx, `
		SELECT event_id, run_id, seq_no, parent_event_id, fork_source_event_id, node_type,
		       prompt_hash, canonical_hash, payload, redaction_audit, latency_ms, tokens_in, tokens_out, cost_micros, created_at
		FROM execution_events
		WHERE run_id = $1
		ORDER BY seq_no ASC
	`, runID)
	if err != nil {
		return RunDAG{}, fmt.Errorf("query events: %w", err)
	}
	defer evRows.Close()

	for evRows.Next() {
		var ev Event
		if err := evRows.Scan(
			&ev.EventID, &ev.RunID, &ev.SeqNo, &ev.ParentEventID, &ev.ForkSourceEventID, &ev.NodeType,
			&ev.PromptHash, &ev.CanonicalHash, &ev.Payload, &ev.RedactionAudit,
			&ev.LatencyMs, &ev.TokensIn, &ev.TokensOut, &ev.CostMicros, &ev.CreatedAt,
		); err != nil {
			return RunDAG{}, fmt.Errorf("scan event: %w", err)
		}
		dag.Events = append(dag.Events, ev)
	}
	if err := evRows.Err(); err != nil {
		return RunDAG{}, err
	}

	apRows, err := s.pool.Query(ctx, `
		SELECT approval_id, run_id, event_id, tool_name, tool_args_hash, tool_args, status, COALESCE(webhook_url, ''), expires_at, resolved_by, resolved_at, created_at
		FROM approvals
		WHERE run_id = $1
		ORDER BY created_at ASC
	`, runID)
	if err != nil {
		return RunDAG{}, fmt.Errorf("query approvals: %w", err)
	}
	defer apRows.Close()

	for apRows.Next() {
		var a Approval
		if err := apRows.Scan(
			&a.ApprovalID, &a.RunID, &a.EventID, &a.ToolName, &a.ToolArgsHash, &a.ToolArgs,
			&a.Status, &a.WebhookURL, &a.ExpiresAt, &a.ResolvedBy, &a.ResolvedAt, &a.CreatedAt,
		); err != nil {
			return RunDAG{}, fmt.Errorf("scan approval: %w", err)
		}
		dag.Approvals = append(dag.Approvals, a)
	}
	return dag, apRows.Err()
}

// FindRecordedToolOutput traverses run lineage upward in one query to match exact canonical args or fallback tool name.
func (s *Store) FindRecordedToolOutput(ctx context.Context, runID uuid.UUID, toolName, canonicalArgsHash string) (Event, bool, bool, error) {
	var ev Event
	err := s.pool.QueryRow(ctx, `
		WITH RECURSIVE lineage AS (
			SELECT run_id, forked_from_run_id, 0 AS depth FROM runs WHERE run_id = $1
			UNION ALL
			SELECT r.run_id, r.forked_from_run_id, l.depth + 1
			FROM runs r JOIN lineage l ON r.run_id = l.forked_from_run_id
			WHERE l.depth < 16
		)
		SELECT e.event_id, e.run_id, e.seq_no, e.parent_event_id, e.fork_source_event_id, e.node_type,
		       e.prompt_hash, e.canonical_hash, e.payload, e.redaction_audit,
		       e.latency_ms, e.tokens_in, e.tokens_out, e.cost_micros, e.created_at
		FROM execution_events e
		JOIN lineage l ON e.run_id = l.run_id
		WHERE e.node_type = 'TOOL_EXECUTED'
		  AND (e.canonical_hash = $2 OR e.payload->>'tool_name' = $3)
		ORDER BY (e.canonical_hash = $2) DESC, l.depth ASC, e.seq_no ASC
		LIMIT 1
	`, runID, canonicalArgsHash, toolName).Scan(
		&ev.EventID, &ev.RunID, &ev.SeqNo, &ev.ParentEventID, &ev.ForkSourceEventID, &ev.NodeType,
		&ev.PromptHash, &ev.CanonicalHash, &ev.Payload, &ev.RedactionAudit,
		&ev.LatencyMs, &ev.TokensIn, &ev.TokensOut, &ev.CostMicros, &ev.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Event{}, false, false, nil
	}
	if err != nil {
		return Event{}, false, false, fmt.Errorf("lookup tool replay: %w", err)
	}
	return ev, true, ev.CanonicalHash != canonicalArgsHash, nil
}

func (s *Store) CreateApproval(ctx context.Context, a Approval) (Approval, error) {
	args := a.ToolArgs
	if len(args) == 0 {
		args = []byte("{}")
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO approvals (run_id, event_id, tool_name, tool_args_hash, tool_args, token_hash, status, webhook_url, expires_at)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6, 'PENDING', $7, $8)
		RETURNING approval_id, created_at
	`, a.RunID, a.EventID, a.ToolName, a.ToolArgsHash, string(args), a.TokenHash, a.WebhookURL, a.ExpiresAt).Scan(&a.ApprovalID, &a.CreatedAt)
	if err != nil {
		return Approval{}, fmt.Errorf("insert approval: %w", err)
	}
	a.ToolArgs = args
	a.Status = "PENDING"
	return a, nil
}

// ResolveApprovalAtomic atomically claims a PENDING non-expired approval by tokenHash, preventing TOCTOU double-use.
func (s *Store) ResolveApprovalAtomic(ctx context.Context, tokenHash, status, resolvedBy string) (Approval, error) {
	if status != "APPROVED" && status != "REJECTED" {
		return Approval{}, fmt.Errorf("invalid resolution status %q", status)
	}
	var a Approval
	err := s.pool.QueryRow(ctx, `
		UPDATE approvals
		SET status = $2, resolved_by = $3, resolved_at = now()
		WHERE token_hash = $1 AND status = 'PENDING' AND expires_at > now()
		RETURNING approval_id, run_id, event_id, tool_name, tool_args_hash, tool_args, status, COALESCE(webhook_url, ''), expires_at, resolved_by, resolved_at, created_at
	`, tokenHash, status, resolvedBy).Scan(
		&a.ApprovalID, &a.RunID, &a.EventID, &a.ToolName, &a.ToolArgsHash, &a.ToolArgs,
		&a.Status, &a.WebhookURL, &a.ExpiresAt, &a.ResolvedBy, &a.ResolvedAt, &a.CreatedAt,
	)
	if err != nil {
		return Approval{}, err
	}
	return a, nil
}

func (s *Store) ListApprovals(ctx context.Context, status string, limit int) ([]Approval, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	query := `
		SELECT approval_id, run_id, event_id, tool_name, tool_args_hash, tool_args, status, COALESCE(webhook_url, ''), expires_at, resolved_by, resolved_at, created_at
		FROM approvals
	`
	var args []any
	if status != "" {
		query += ` WHERE status = $1 ORDER BY created_at DESC LIMIT $2`
		args = []any{status, limit}
	} else {
		query += ` ORDER BY created_at DESC LIMIT $1`
		args = []any{limit}
	}
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list approvals: %w", err)
	}
	defer rows.Close()

	var out []Approval
	for rows.Next() {
		var a Approval
		if err := rows.Scan(
			&a.ApprovalID, &a.RunID, &a.EventID, &a.ToolName, &a.ToolArgsHash, &a.ToolArgs,
			&a.Status, &a.WebhookURL, &a.ExpiresAt, &a.ResolvedBy, &a.ResolvedAt, &a.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) LookupSemanticCache(ctx context.Context, tenantID, model, specHash string, embedding []float32, threshold float64) (SemanticCacheHit, bool, error) {
	vec := pgvector.NewVector(embedding)
	var hit SemanticCacheHit
	err := s.pool.QueryRow(ctx, `
		SELECT cache_id, redacted_prompt, response_payload, (1.0 - (embedding <=> $4::vector))::float8 AS similarity
		FROM semantic_cache
		WHERE tenant_id = $1 AND model = $2 AND spec_hash = $3 AND expires_at > now()
		ORDER BY embedding <=> $4::vector
		LIMIT 1
	`, tenantID, model, specHash, vec.String()).Scan(&hit.CacheID, &hit.RedactedPrompt, &hit.ResponsePayload, &hit.Similarity)
	if errors.Is(err, pgx.ErrNoRows) {
		return SemanticCacheHit{}, false, nil
	}
	if err != nil {
		return SemanticCacheHit{}, false, fmt.Errorf("query semantic cache: %w", err)
	}
	if hit.Similarity < threshold {
		return SemanticCacheHit{}, false, nil
	}
	_, _ = s.pool.Exec(ctx, `UPDATE semantic_cache SET hit_count = hit_count + 1 WHERE cache_id = $1`, hit.CacheID)
	return hit, true, nil
}

func (s *Store) PutSemanticCache(ctx context.Context, tenantID, model, specHash, promptHash, redactedPrompt string, responsePayload []byte, embedding []float32, ttl time.Duration) error {
	vec := pgvector.NewVector(embedding)
	_, err := s.pool.Exec(ctx, `
		INSERT INTO semantic_cache (tenant_id, model, spec_hash, prompt_hash, redacted_prompt, response_payload, embedding, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7::vector, $8)
		ON CONFLICT (tenant_id, model, spec_hash, prompt_hash)
		DO UPDATE SET
			redacted_prompt = EXCLUDED.redacted_prompt,
			response_payload = EXCLUDED.response_payload,
			embedding = EXCLUDED.embedding,
			expires_at = EXCLUDED.expires_at
	`, tenantID, model, specHash, promptHash, redactedPrompt, string(responsePayload), vec.String(), time.Now().Add(ttl))
	if err != nil {
		return fmt.Errorf("insert semantic cache: %w", err)
	}
	return nil
}

func (s *Store) GetMetricsSummary(ctx context.Context) (MetricsSummary, error) {
	var m MetricsSummary
	err := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT COUNT(*) FROM runs),
			(SELECT COUNT(*) FROM execution_events),
			(SELECT COUNT(*) FROM approvals WHERE status = 'PENDING' AND expires_at > now()),
			(SELECT COALESCE(SUM(hit_count), 0) FROM semantic_cache),
			(SELECT COALESCE(AVG(latency_ms), 0) FROM execution_events WHERE node_type = 'LLM_RESPONSE'),
			(SELECT COALESCE(SUM(cost_micros), 0) FROM execution_events)
	`).Scan(&m.TotalRuns, &m.TotalEvents, &m.PendingApprovals, &m.CacheHits, &m.AvgLatencyMs, &m.TotalCostMicros)
	return m, err
}
