CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE TABLE IF NOT EXISTS runs (
    run_id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id          TEXT NOT NULL,
    protocol           TEXT NOT NULL CHECK (protocol IN ('openai', 'anthropic', 'tool')),
    model              TEXT NOT NULL,
    status             TEXT NOT NULL CHECK (status IN ('RUNNING', 'AWAITING_APPROVAL', 'COMPLETED', 'FAILED', 'REJECTED')),
    forked_from_run_id UUID REFERENCES runs(run_id),
    fork_step_seq      INT,
    metadata           JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS execution_events (
    event_id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id               UUID NOT NULL REFERENCES runs(run_id) ON DELETE CASCADE,
    seq_no               INT NOT NULL,
    parent_event_id      UUID REFERENCES execution_events(event_id),
    fork_source_event_id UUID REFERENCES execution_events(event_id),
    node_type            TEXT NOT NULL,
    prompt_hash          TEXT NOT NULL DEFAULT '',
    canonical_hash       TEXT NOT NULL DEFAULT '',
    payload              JSONB NOT NULL,
    redaction_audit      JSONB NOT NULL DEFAULT '[]'::jsonb,
    latency_ms           DOUBLE PRECISION NOT NULL DEFAULT 0,
    tokens_in            INT NOT NULL DEFAULT 0,
    tokens_out           INT NOT NULL DEFAULT 0,
    cost_micros          BIGINT NOT NULL DEFAULT 0,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (run_id, seq_no)
);

CREATE OR REPLACE FUNCTION reject_event_mutation() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'execution_events is append-only and immutable';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_execution_events_immutable ON execution_events;
CREATE TRIGGER trg_execution_events_immutable
    BEFORE UPDATE OR DELETE ON execution_events
    FOR EACH ROW EXECUTE FUNCTION reject_event_mutation();

CREATE TABLE IF NOT EXISTS approvals (
    approval_id    UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id         UUID NOT NULL REFERENCES runs(run_id) ON DELETE CASCADE,
    event_id       UUID NOT NULL REFERENCES execution_events(event_id),
    tool_name      TEXT NOT NULL,
    tool_args_hash TEXT NOT NULL,
    tool_args      JSONB NOT NULL DEFAULT '{}'::jsonb,
    token_hash     TEXT NOT NULL UNIQUE,
    status         TEXT NOT NULL CHECK (status IN ('PENDING', 'APPROVED', 'REJECTED', 'EXPIRED')),
    webhook_url    TEXT,
    expires_at     TIMESTAMPTZ NOT NULL,
    resolved_by    TEXT,
    resolved_at    TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS semantic_cache (
    cache_id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id        TEXT NOT NULL,
    model            TEXT NOT NULL,
    spec_hash        TEXT NOT NULL DEFAULT '',
    prompt_hash      TEXT NOT NULL,
    redacted_prompt  TEXT NOT NULL,
    response_payload JSONB NOT NULL,
    embedding        vector(384) NOT NULL,
    hit_count        BIGINT NOT NULL DEFAULT 0,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at       TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_runs_created ON runs (created_at DESC);
CREATE INDEX IF NOT EXISTS idx_events_run_seq ON execution_events (run_id, seq_no);
CREATE INDEX IF NOT EXISTS idx_events_tool_lookup ON execution_events (run_id, node_type, canonical_hash);
CREATE INDEX IF NOT EXISTS idx_approvals_status ON approvals (status, expires_at);
CREATE INDEX IF NOT EXISTS idx_cache_embedding_hnsw ON semantic_cache USING hnsw (embedding vector_cosine_ops);
CREATE UNIQUE INDEX IF NOT EXISTS idx_cache_lookup ON semantic_cache (tenant_id, model, spec_hash, prompt_hash);
