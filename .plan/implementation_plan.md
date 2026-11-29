# Crestrel — Implementation Plan

## Goal Description

Build **Crestrel**, a zero-trust deterministic AI agent execution runtime, time-travel replay proxy, and regression eval gateway designed to make LLM agents auditable, policy-enforced, and deterministically replayable without re-triggering side-effecting external APIs.

The repository `/home/rey/workspace/crestrel` is currently an empty Git repository (`main`, no commits). Verified host capabilities provide an exact foundation for this blueprint:
- **Toolchain:** Go `1.27.1` (`CGO_ENABLED=1`, `gcc`), Python `3.14.4` + `uv`, Node `v24.21.0` + `pnpm`, `podman 5.7.0` + `podman-compose 1.5.0` (wrapped via `docker`), `cloudflared`, `gh`.
- **Inference & ONNX Runtime:** `/home/rey/.local/bin/llama` (`llama.cpp` server build `11706`) with CUDA support verified (`sm_75` on `NVIDIA GeForce GTX 1650`, 4096 MiB VRAM), pre-cached local GGUFs in `~/.cache/huggingface/hub/` (`Llama-3.2-3B-Instruct-UD-Q4_K_XL.gguf` 2.06 GB, `Phi-4-mini-instruct-Q4_K_M.gguf` 2.49 GB, `gemma-3-4b-it-qat-Q4_K_M.gguf` 2.49 GB, `Qwen3.5-4B-Q4_K_M.gguf` 2.74 GB), and system `/usr/lib/x86_64-linux-gnu/libonnxruntime.so.1.23.2` matching `github.com/yalue/onnxruntime_go v1.25.0`.
- **Host Compute & Memory:** Intel Core i5-9300H (4 cores / 8 threads) and 22 GiB RAM (~14 GiB available). Host ports `5432` and `6379` are associated with existing stopped containers (`finchly-postgres`, `redis`), so Crestrel Compose bindings will default to configurable non-conflicting host ports (`5435` for Postgres/`pgvector` and `6385` for Redis).

### System Architecture

```mermaid
flowchart LR
    Agent["Agent / SDK (OpenAI or Anthropic)"] -->|"POST /v1/chat/completions or /v1/messages"| GW["Go Reverse Proxy & Policy Engine (:8080)"]
    Agent -->|"POST /v1/tools/execute"| GW
    GW -->|"1. Sub-5ms Hybrid PII Firewall (Regex + ONNX DistilBERT NER)"| PII["Redaction & Audit"]
    PII -->|"2. Atomic Lua EVALSHA"| Redis["Redis 8 (:6385)"]
    PII -->|"3. L1 LRU + ONNX bge-small-en-v1.5 -> HNSW"| PG["PostgreSQL 17 + pgvector (:5435)"]
    GW -->|"4. Cache Miss / Forward"| LLM["Local llama.cpp (:8081) / Mock / Upstream"]
    LLM -->|"Response / tool_calls"| Policy["YAML Capability Sandbox (READ vs WRITE/DELETE)"]
    Policy -->|"WRITE / DELETE"| HITL["HMAC Resume Token + Webhook -> AWAITING_APPROVAL"]
    Policy -->|"Immutable Event Edge"| PG
    GW <-->|"Replay Fork at Step N (Mock Side Effects)"| PG
    UI["Next.js DAG Viewer (Vercel/CF Pages + Fixtures or Live Tunnel)"] <-->|"REST + CORS / cloudflared"| GW
    Evals["Python Eval Runner (CI Gate)"] -->|"Golden Trace Replay + Scorers"| GW
```

---

## Locked Design Decisions

The following four architectural decisions are confirmed:

1. **In-Process ONNX via `onnxruntime_go`:** Go middleware loads `/usr/lib/x86_64-linux-gnu/libonnxruntime.so.1.23.2` (configurable via `CRESTREL_ORT_LIB_PATH`) using `github.com/yalue/onnxruntime_go v1.25.0` and a shared pure-Go WordPiece tokenizer with byte-offset tracking (`vocab.txt` + `config.json`). Both `Xenova/bge-small-en-v1.5` (`onnx/model_int8.onnx`) and `onnx-community/distilbert-NER-ONNX` (`onnx/model_int8.onnx`) run in-process with graceful fallback to Regex-only PII and deterministic hash embeddings when model artifacts are absent (e.g., fast CI unit tests or baseline throughput mode).
2. **Dual-Mode Proxy + Tool Gateway:** Crestrel exposes drop-in OpenAI (`/v1/chat/completions`, `/v1/models`, `/v1/embeddings`) and Anthropic (`/v1/messages`) proxy endpoints plus `POST /v1/tools/execute`. LLM responses containing `WRITE`/`DELETE` tool calls are held (`202` / SSE `crestrel.approval_required` + `X-Crestrel-Run-ID` + `resume_token`), and `/v1/tools/execute` enforces policy sandboxing live while serving recorded outputs from Postgres (`mocked: true`) during time-travel replay.
3. **Deterministic CI Groundedness + Optional Judge:** The Python eval runner validates JSON Schema adherence, tool-call accuracy, deterministic trace groundedness (verifying entities, IDs, numbers, and claims in assistant output against tool observations in the golden trace with zero external API keys), and p95 latency regression, with an optional `--judge-url` flag for local `llama.cpp` or OpenAI-compatible semantic scoring.
4. **Static-Exportable Next.js Dashboard + Endpoint Switcher:** `apps/web` builds cleanly with `next build` (`output: "export"`) for $0 Vercel/Cloudflare Pages hosting backed by pre-generated trace fixtures in `public/fixtures/`, and provides a live endpoint switcher (`Static Fixtures`, `http://localhost:8080`, or any `https://<id>.trycloudflare.com` tunnel URL) powered by CORS-enabled Go REST APIs.

---

## Proposed Changes

### Repository Scaffolding & Infrastructure

Create the root orchestration, container stack, database schema, and model/server scripts so local dependencies boot reproducibly without port conflicts.

#### [NEW] [Makefile](file:///home/rey/workspace/crestrel/Makefile)
Root developer task runner exposing:
- `make up` / `make down`: Start/stop `pgvector` and `redis` via `docker compose -f deploy/docker-compose.yml`.
- `make models`: Run `scripts/fetch-models.sh` to download `bge-small-en-v1.5` and `distilbert-NER-ONNX` INT8 ONNX weights + `vocab.txt` + `config.json`.
- `make llama`: Launch `/home/rey/.local/bin/llama serve` on `:8081` using the verified cached `Llama-3.2-3B-Instruct-UD-Q4_K_XL.gguf` (or `Qwen3.5-4B-Q4_K_M.gguf`) with `-ngl 99 -c 4096`.
- `make gateway`, `make web`, `make test`, `make eval`, `make bench`, `make seed`, `make tunnel`.

#### [NEW] [.env.example](file:///home/rey/workspace/crestrel/.env.example)
Central environment configuration including `CRESTREL_POSTGRES_PORT=5435`, `CRESTREL_REDIS_PORT=6385`, `CRESTREL_GATEWAY_PORT=8080`, `CRESTREL_UPSTREAM_URL=http://127.0.0.1:8081`, `CRESTREL_FALLBACK_URL`, `CRESTREL_HITL_HMAC_SECRET`, `CRESTREL_ORT_LIB_PATH=/usr/lib/x86_64-linux-gnu/libonnxruntime.so.1.23.2`, `CRESTREL_PII_MODE=hybrid`, and `CRESTREL_CORS_ORIGINS=*`.

#### [NEW] [deploy/docker-compose.yml](file:///home/rey/workspace/crestrel/deploy/docker-compose.yml)
Defines:
- `postgres`: `pgvector/pgvector:pg17` with `initdb` mounting `deploy/migrations/001_init.sql`, healthcheck (`pg_isready`), host port `${CRESTREL_POSTGRES_PORT:-5435}:5432`.
- `redis`: `redis:8-alpine` with appendonly off for low latency, healthcheck (`redis-cli ping`), host port `${CRESTREL_REDIS_PORT:-6385}:6379`.
- Optional profile-gated `gateway` and `k6` (`grafana/k6`) services for full containerized execution.

#### [NEW] [deploy/migrations/001_init.sql](file:///home/rey/workspace/crestrel/deploy/migrations/001_init.sql)
Immutable event-sourced DAG & vector store schema:
```sql
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE TABLE runs (
    run_id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id         TEXT NOT NULL,
    protocol          TEXT NOT NULL CHECK (protocol IN ('openai', 'anthropic', 'tool')),
    model             TEXT NOT NULL,
    status            TEXT NOT NULL CHECK (status IN ('RUNNING', 'AWAITING_APPROVAL', 'COMPLETED', 'FAILED', 'REJECTED')),
    forked_from_run_id UUID REFERENCES runs(run_id),
    fork_step_seq     INT,
    metadata          JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE execution_events (
    event_id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id            UUID NOT NULL REFERENCES runs(run_id) ON DELETE CASCADE,
    seq_no            INT NOT NULL,
    parent_event_id   UUID REFERENCES execution_events(event_id),
    fork_source_event_id UUID REFERENCES execution_events(event_id),
    node_type         TEXT NOT NULL,
    prompt_hash       TEXT NOT NULL DEFAULT '',
    canonical_hash    TEXT NOT NULL DEFAULT '',
    payload           JSONB NOT NULL,
    redaction_audit   JSONB NOT NULL DEFAULT '[]'::jsonb,
    latency_ms        DOUBLE PRECISION NOT NULL DEFAULT 0,
    tokens_in         INT NOT NULL DEFAULT 0,
    tokens_out        INT NOT NULL DEFAULT 0,
    cost_micros       BIGINT NOT NULL DEFAULT 0,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (run_id, seq_no)
);

-- Immutability guard: block UPDATE/DELETE on execution_events at the DB boundary.
CREATE OR REPLACE FUNCTION reject_event_mutation() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'execution_events is append-only and immutable';
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_execution_events_immutable
    BEFORE UPDATE OR DELETE ON execution_events
    FOR EACH ROW EXECUTE FUNCTION reject_event_mutation();

CREATE TABLE approvals (
    approval_id       UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id            UUID NOT NULL REFERENCES runs(run_id) ON DELETE CASCADE,
    event_id          UUID NOT NULL REFERENCES execution_events(event_id),
    tool_name         TEXT NOT NULL,
    tool_args_hash    TEXT NOT NULL,
    token_hash        TEXT NOT NULL UNIQUE,
    status            TEXT NOT NULL CHECK (status IN ('PENDING', 'APPROVED', 'REJECTED', 'EXPIRED')),
    webhook_url       TEXT,
    expires_at        TIMESTAMPTZ NOT NULL,
    resolved_by       TEXT,
    resolved_at       TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE semantic_cache (
    cache_id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id         TEXT NOT NULL,
    model             TEXT NOT NULL,
    prompt_hash       TEXT NOT NULL,
    redacted_prompt   TEXT NOT NULL,
    response_payload  JSONB NOT NULL,
    embedding         vector(384) NOT NULL,
    hit_count         BIGINT NOT NULL DEFAULT 0,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at        TIMESTAMPTZ NOT NULL
);

CREATE INDEX idx_events_run_seq ON execution_events (run_id, seq_no);
CREATE INDEX idx_events_tool_lookup ON execution_events (run_id, node_type, canonical_hash);
CREATE INDEX idx_cache_embedding_hnsw ON semantic_cache USING hnsw (embedding vector_cosine_ops);
CREATE INDEX idx_cache_lookup ON semantic_cache (tenant_id, model, prompt_hash);
```

#### [NEW] [deploy/policies/default.yaml](file:///home/rey/workspace/crestrel/deploy/policies/default.yaml)
Declarative policy configuration covering:
- `pii`: mode (`hybrid` | `strict` | `regex`), NER threshold (`0.82`), enabled entity classes (`PER`, `LOC`, `EMAIL`, `PHONE`, `SSN`, `CREDIT_CARD`, `API_KEY`, `JWT`, `PEM`).
- `capabilities`: tool classifications (`READ` auto-allow: `get_*`, `list_*`, `search_*`, `read_file`; `WRITE`/`DELETE` require HITL approval: `write_*`, `update_*`, `delete_*`, `send_email`, `transfer_funds`, `exec_sql`; explicit `DENY`: `drop_table`, `shell_exec`), plus argument regex guards (e.g. `exec_sql` allows `SELECT` as `READ`, suspends `INSERT/UPDATE/DELETE` as `WRITE`).
- `budgets`: default tenant `rpm`, `tpm`, `burst`, `daily_cost_micros`.
- `cache`: semantic similarity threshold (`0.93`), TTL (`1h`), cacheable temperature max (`0.2`).
- `hitl`: webhook URL, timeout (`15m`), HMAC signature header.

#### [NEW] [scripts/fetch-models.sh](file:///home/rey/workspace/crestrel/scripts/fetch-models.sh)
Downloads exact verified files via `curl`/`hf` into `models/bge-small-en-v1.5/` and `models/distilbert-ner-onnx/` (`onnx/model_int8.onnx`, `vocab.txt`, `config.json`), verifying non-empty sizes.

#### [NEW] [scripts/start-llama.sh](file:///home/rey/workspace/crestrel/scripts/start-llama.sh)
Starts `/home/rey/.local/bin/llama serve` auto-selecting `Llama-3.2-3B-Instruct-UD-Q4_K_XL.gguf` (or `Qwen3.5-4B-Q4_K_M.gguf`) from `~/.cache/huggingface/hub/` with `-ngl 99 -c 4096 --host 127.0.0.1 --port 8081`.

#### [NEW] [scripts/tunnel.sh](file:///home/rey/workspace/crestrel/scripts/tunnel.sh)
Wraps `cloudflared tunnel --url http://127.0.0.1:8080` and prints the live tunnel URL + formatted dashboard connection link for demos.

---

### Go Reverse Proxy & Policy Engine (`services/gateway`)

Clean single Go module (`go 1.26`/`1.27`, stdlib `http.ServeMux` routing, `pgx/v5`, `pgvector-go`, `redis/go-redis/v9`, `yalue/onnxruntime_go v1.25.0`, `santhosh-tekuri/jsonschema/v6`, `gopkg.in/yaml.v3`).

#### [NEW] [services/gateway/go.mod](file:///home/rey/workspace/crestrel/services/gateway/go.mod)
Declares minimal verified dependencies with no framework bloat.

#### [NEW] [services/gateway/internal/canonical/protocol.go](file:///home/rey/workspace/crestrel/services/gateway/internal/canonical/protocol.go)
Normalizes OpenAI (`/v1/chat/completions`) and Anthropic (`/v1/messages`) requests and responses into canonical structs (`CanonicalRequest`, `CanonicalMessage`, `CanonicalToolCall`, `CanonicalResponse`), computes deterministic SHA-256 `PromptHash` and `CanonicalHash`, and translates OpenAI SSE chunks <-> Anthropic SSE events (`message_start`, `content_block_delta`, `tool_use`, `message_stop`) while teeing response events into the DAG store.

#### [NEW] [services/gateway/internal/pii/wordpiece.go](file:///home/rey/workspace/crestrel/services/gateway/internal/pii/wordpiece.go)
Pure-Go WordPiece tokenizer parsing `vocab.txt` into a map, supporting basic punctuation splitting, optional lowercasing (`do_lower_case` from config), `##` subword greedy longest-match, `[CLS]`/`[SEP]` framing, and **exact UTF-8 byte offset spans** `[start, end)` per token so both `bge-small-en-v1.5` embeddings and `distilbert-NER` token classification share one zero-CGo tokenizer implementation.

#### [NEW] [services/gateway/internal/pii/scanner.go](file:///home/rey/workspace/crestrel/services/gateway/internal/pii/scanner.go)
Sub-5ms hybrid PII & secret firewall:
- **Tier 1 (`regex.go`):** Pre-compiled regexes + Luhn credit card verification + prefix/entropy checks for OpenAI/Anthropic/AWS/GitHub keys, JWTs, Bearer headers, PEM blocks, SSN, email, phone, IPv4.
- **Tier 2 (`ner_onnx.go`):** Loads `distilbert-NER-ONNX` (`onnx/model_int8.onnx`) via `yalue/onnxruntime_go v1.25.0` against `/usr/lib/x86_64-linux-gnu/libonnxruntime.so.1.23.2` (with bounded concurrency-safe session access). Reads `id2label` from `config.json`, decodes BIO tags (`B-PER`/`I-PER`, `B-LOC`/`I-LOC`), merges adjacent spans, and runs in `strict` mode or `hybrid` mode (when heuristic multi-word capitalized/context patterns appear).
- **Deterministic Redaction:** Replaces overlapping spans in reverse byte order with typed placeholders (`[REDACTED:EMAIL:1]`, `[REDACTED:PER:1]`), returns both the sanitized string and `[]RedactionSpan` metadata (type, hash, byte range, tier) — **never storing raw redacted secrets in Postgres**.
- Exposes `ScanMessages(...)` (outbound prompts) and `ScanToolPayload(...)` (inbound tool calls/results).

#### [NEW] [services/gateway/internal/ratelimit/limiter.go](file:///home/rey/workspace/crestrel/services/gateway/internal/ratelimit/limiter.go)
#### [NEW] [services/gateway/internal/ratelimit/token_bucket.lua](file:///home/rey/workspace/crestrel/services/gateway/internal/ratelimit/token_bucket.lua)
Atomic Redis Lua script executing request + estimated-token bucket refill and daily cost budget check in one `EVALSHA` round-trip:
- Tracks `rl:{tenant}:tokens` (capacity, refill rate, timestamp) and `budget:{tenant}:{YYYY-MM-DD}` (`cost_micros` ceiling).
- Post-response reconciliation (`RecordUsage`) adjusts actual `tokens_in + tokens_out` delta without blocking streaming startup.

#### [NEW] [services/gateway/internal/cache/embedder_onnx.go](file:///home/rey/workspace/crestrel/services/gateway/internal/cache/embedder_onnx.go)
#### [NEW] [services/gateway/internal/cache/semantic.go](file:///home/rey/workspace/crestrel/services/gateway/internal/cache/semantic.go)
- `embedder_onnx.go`: Runs `bge-small-en-v1.5` ONNX (`input_ids`, `attention_mask`, `token_type_ids`) extracting `[CLS]` embedding (`384` dims) with L2 normalization; includes deterministic hash-projection fallback when model file is absent.
- `semantic.go`: Two-level cache strictly keyed on PII-redacted canonical prompt:
  - **L1:** Bounded sharded/LRU in-memory map on `(tenant, model, prompt_hash)` for <0.2 ms repeat hits.
  - **L2:** `pgvector` HNSW cosine similarity query (`1 - (embedding <=> $1) >= threshold`) scoped by `(tenant_id, model)` with TTL enforcement.

#### [NEW] [services/gateway/internal/policy/engine.go](file:///home/rey/workspace/crestrel/services/gateway/internal/policy/engine.go)
YAML capability sandboxing + cryptographic HITL approval state machine:
- Evaluates `EvaluateTool(toolName, argsJSON, policyOverride)` returning `ALLOW` (`READ`), `REQUIRE_APPROVAL` (`WRITE`/`DELETE`), or `DENY`.
- Generates 32-byte CSPRNG nonce + HMAC-SHA256 signature bound to `run_id:event_id:tool_args_hash:expires_unix`; stores only `SHA-256(token)` in `approvals` table.
- Fires signed webhook payload (`X-Crestrel-Signature-256: sha256=...`) with exponential backoff.
- `ResolveApproval` uses constant-time HMAC check (`hmac.Equal`) and atomic SQL `UPDATE approvals SET status = $1 WHERE token_hash = $2 AND status = 'PENDING' AND expires_at > now() RETURNING ...` to prevent TOCTOU double-approvals.

#### [NEW] [services/gateway/internal/store/postgres.go](file:///home/rey/workspace/crestrel/services/gateway/internal/store/postgres.go)
`pgxpool` data layer implementing:
- Run creation, status updates, and monotonic `seq_no` append (`INSERT INTO execution_events`).
- DAG retrieval (`GetRunDAG`) returning run metadata, parent-child event nodes, redaction audits, and linked approvals.
- Lookup helper for replay mocking (`FindRecordedToolOutput(ancestorRunID, toolName, canonicalArgsHash, occurrenceIndex)`).

#### [NEW] [services/gateway/internal/replay/engine.go](file:///home/rey/workspace/crestrel/services/gateway/internal/replay/engine.go)
Deterministic Time-Travel Replay Engine:
- `ForkRun(sourceRunID, stepSeq, overrides)`:
  1. Reads immutable events `1..stepSeq-1` from `sourceRunID`.
  2. Creates new `runs` row with `forked_from_run_id = sourceRunID`, `fork_step_seq = stepSeq`.
  3. Inserts linked prefix audit nodes preserving `fork_source_event_id` so the UI renders an explicit branch edge at Step $N$.
  4. Re-executes Step $N$ against the overridden model/system prompt/temperature (passing deterministic `seed` when configured) and new capability policy.
  5. Intercepts every downstream tool invocation: in `replay` mode, `WRITE`/`DELETE` (and configured `READ`) tool calls never touch external endpoints—instead `replay.MockToolCall` matches recorded `TOOL_EXECUTED` observations from the source lineage and records a `TOOL_MOCKED` node with `mock_source_event_id` and `arg_drift` boolean.

#### [NEW] [services/gateway/internal/proxy/handler.go](file:///home/rey/workspace/crestrel/services/gateway/internal/proxy/handler.go)
#### [NEW] [services/gateway/internal/api/control.go](file:///home/rey/workspace/crestrel/services/gateway/internal/api/control.go)
#### [NEW] [services/gateway/cmd/gateway/main.go](file:///home/rey/workspace/crestrel/services/gateway/cmd/gateway/main.go)
- `proxy/handler.go`: Orchestrates the request pipeline (`PII Redact -> Rate Limit & Budget -> Semantic Cache -> Upstream Forward with Fallback + JSON Schema Repair -> Tool Call Capability Check -> Event Log`), setting diagnostic headers (`X-Crestrel-Run-ID`, `X-Crestrel-Cache`, `X-Crestrel-Overhead-Us`, `X-Crestrel-PII-Redactions`).
- `api/control.go`: Exposes `/v1/tools/execute`, `/v1/runs`, `/v1/runs/{id}/dag`, `/v1/runs/{id}/fork`, `/v1/approvals`, `/v1/approvals/{token}/resolve`, `/v1/policies`, `/v1/metrics/summary`, `/healthz`, and CORS middleware.

#### [NEW] [services/gateway/cmd/mockupstream/main.go](file:///home/rey/workspace/crestrel/services/gateway/cmd/mockupstream/main.go)
Ultra-low-latency Go mock OpenAI/Anthropic upstream server (supporting JSON, SSE streaming, deterministic tool-call fixtures, and simulated fault injection for fallback testing) used by CI evals and `k6` proxy-overhead benchmarks.

---

### Python Eval Runner & CI Regression Gate (`services/evals`)

#### [NEW] [services/evals/pyproject.toml](file:///home/rey/workspace/crestrel/services/evals/pyproject.toml)
Minimal Python package (`httpx`, `jsonschema`, `pyyaml`, `pytest`) runnable via `uv run crestrel-eval`.

#### [NEW] [services/evals/crestrel_evals/scorers.py](file:///home/rey/workspace/crestrel/services/evals/crestrel_evals/scorers.py)
Implements four concrete scorers:
1. `score_json_schema(output, schema)`: Strict Draft-07/2020-12 `jsonschema` validation.
2. `score_tool_call(predicted_calls, expected_calls)`: Exact tool name + required argument subset/value match.
3. `score_groundedness(output, observations, judge_url=None)`: Deterministic entity/number/ID grounding verifier extracting numeric values, currency amounts, UUIDs/IDs, and emails from assistant responses and checking presence in tool observations / source context; optionally invokes `--judge-url` for local `llama.cpp` faithfulness scoring.
4. `compute_latency_percentiles(latencies_ms)`: Computes p50/p95/p99.

#### [NEW] [services/evals/crestrel_evals/runner.py](file:///home/rey/workspace/crestrel/services/evals/crestrel_evals/runner.py)
Replays `evals/golden_traces.jsonl` through the Crestrel proxy (including PII redaction checks, tool-policy assertions, and fallback cases), compares aggregate metrics against `evals/baseline.json`, exits `1` on regression, and emits JSON + Markdown report.

#### [NEW] [evals/golden_traces.jsonl](file:///home/rey/workspace/crestrel/evals/golden_traces.jsonl)
#### [NEW] [evals/baseline.json](file:///home/rey/workspace/crestrel/evals/baseline.json)
Curated production-style agent trace dataset (12–15 scenarios: structured JSON extraction, multi-tool read/write flows, indirect PII leakage, schema fallback, ungrounded hallucination traps) and regression thresholds.

---

### Next.js DAG Trace Viewer (`apps/web`)

#### [NEW] [apps/web/package.json](file:///home/rey/workspace/crestrel/apps/web/package.json)
#### [NEW] [apps/web/next.config.ts](file:///home/rey/workspace/crestrel/apps/web/next.config.ts)
Configured with `output: 'export'` and `images: { unoptimized: true }` for zero-cost static deployment on Vercel or Cloudflare Pages (`@xyflow/react`, `lucide-react`, Tailwind CSS).

#### [NEW] [apps/web/src/lib/client.ts](file:///home/rey/workspace/crestrel/apps/web/src/lib/client.ts)
Data adapter supporting two seamless modes:
- **Static Fixture Mode:** Reads pre-bundled runs, DAGs, approvals, and eval reports from `/fixtures/*.json` (and simulates deterministic fork/replay diffs on pre-recorded branches in browser state so recruiters can interact 24/7 with $0 backend).
- **Live Gateway Mode:** Queries any configured Crestrel Go gateway URL (`http://127.0.0.1:8080` or `https://<tunnel>.trycloudflare.com`) directly with live fork execution and HITL approval resolution.

#### [NEW] [apps/web/src/components/DagViewer.tsx](file:///home/rey/workspace/crestrel/apps/web/src/components/DagViewer.tsx)
#### [NEW] [apps/web/src/components/TimeTravelDrawer.tsx](file:///home/rey/workspace/crestrel/apps/web/src/components/TimeTravelDrawer.tsx)
#### [NEW] [apps/web/src/components/ApprovalQueue.tsx](file:///home/rey/workspace/crestrel/apps/web/src/components/ApprovalQueue.tsx)
#### [NEW] [apps/web/src/components/TelemetryPanel.tsx](file:///home/rey/workspace/crestrel/apps/web/src/components/TelemetryPanel.tsx)
Interactive execution DAG canvas rendering sequential nodes and time-travel fork branches (`Parent Run -> Forked Branch @ Step N`), side-by-side raw vs PII-redacted prompt diffs, semantic cache hit indicators, `TOOL_MOCKED` badges, HITL approve/reject controls, and CI eval/k6 performance telemetry.

#### [NEW] [apps/web/public/fixtures/runs.json](file:///home/rey/workspace/crestrel/apps/web/public/fixtures/runs.json)
Pre-loaded realistic anonymized traces (including a failed multi-step agent run + forked fix trace + HITL suspended `DELETE`/`WRITE` trace + eval report) generated via `scripts/seed-fixtures.sh`.

---

### Benchmarks & CI Pipeline

#### [NEW] [bench/k6/proxy_overhead.js](file:///home/rey/workspace/crestrel/bench/k6/proxy_overhead.js)
#### [NEW] [bench/k6/semantic_cache.js](file:///home/rey/workspace/crestrel/bench/k6/semantic_cache.js)
#### [NEW] [bench/run_benchmarks.sh](file:///home/rey/workspace/crestrel/bench/run_benchmarks.sh)
Reproducible `k6` load benchmarks targeting 2,000+ RPS and `<5 ms` p95 proxy overhead (`X-Crestrel-Overhead-Us` and end-to-end vs direct mock baseline) using either native `k6` or `podman run --network=host grafana/k6`, storing reproducible JSON summaries and README command outputs.

#### [NEW] [.github/workflows/ci.yml](file:///home/rey/workspace/crestrel/.github/workflows/ci.yml)
Runs on every PR/push:
1. Go unit + Postgres/Redis integration tests (`go test -race ./...`).
2. Python eval unit tests + full CI Regression Eval Gate against live Go gateway + `mockupstream` (`uv run crestrel-eval --fail-on-regression`), posting metrics summary to `$GITHUB_STEP_SUMMARY`.
3. Next.js typecheck + `pnpm build` static export verification.

#### [NEW] [README.md](file:///home/rey/workspace/crestrel/README.md)
Concise engineering README covering architecture diagram, local 4 GB VRAM hardware profile, quickstart, `$0` Vercel + `cloudflared` demo guide, and verified `k6` benchmark methodology.

---

## Phased Execution Strategy

When approved, implementation will proceed in verifiable vertical slices:
1. **Slice 1 — Infra & Store:** Compose (`pgvector` + `redis`), SQL migrations, YAML policy config, model fetch script, Go module scaffold, Postgres DAG store + unit/DB tests.
2. **Slice 2 — Core Go Proxy & Security Plane:** OpenAI/Anthropic normalizer, hybrid Regex + ONNX DistilBERT NER PII firewall, Redis Lua rate limiter, `bge-small-en-v1.5` + `pgvector` semantic cache, fallback router.
3. **Slice 3 — Sandbox, HITL & Time-Travel Replay:** YAML capability engine, signed HMAC HITL webhooks/resume tokens, `/v1/tools/execute`, `/v1/runs/{id}/fork` deterministic replay + tool mocking.
4. **Slice 4 — Python Eval Gate & CI:** `services/evals`, golden traces, deterministic groundedness + schema + tool scorers, GitHub Actions workflow.
5. **Slice 5 — Next.js DAG Viewer, Fixtures & Benchmarks:** Static-exportable Next.js app + live tunnel switcher, seeded fixtures, `k6` load benchmarks, local `llama.cpp` end-to-end verification, and `README.md`.

---

## Verification Plan

### Automated Tests
1. **Go Unit & Integration Suite:**
   ```bash
   make up
   cd services/gateway && go test -v -race ./...
   ```
   Covers: OpenAI <-> Anthropic canonical translation & SSE teeing, Luhn + regex + WordPiece + ONNX NER redaction, Redis Lua atomic token-bucket & cost governor, HMAC HITL approval single-use enforcement & expiry rejection, Postgres immutable trigger enforcement, `pgvector` semantic cache hit/miss, and deterministic fork/replay tool mocking without invoking live tools.
2. **Python Eval Runner & CI Gate:**
   ```bash
   cd services/evals && uv run pytest
   uv run crestrel-eval --gateway http://127.0.0.1:8080 --dataset ../../evals/golden_traces.jsonl --baseline ../../evals/baseline.json
   ```
3. **k6 Proxy Overhead & Cache Benchmarks:**
   ```bash
   ./bench/run_benchmarks.sh
   ```
   Verifies proxy added overhead (`<5 ms` p95) and sustained RPS (`>=2,000 RPS`) against local `mockupstream`.
4. **Next.js Static Export Build:**
   ```bash
   cd apps/web && pnpm install && pnpm typecheck && pnpm build
   ```
   Confirms zero TypeScript errors and clean static output in `apps/web/out/`.

### Manual Verification
1. **Local `llama.cpp` + GTX 1650 End-to-End Check:** Run `make llama` and verify `nvidia-smi` fits comfortably within 4096 MiB VRAM (~2.8–3.2 GB) while sending a real OpenAI/Anthropic multi-step tool request through Crestrel `:8080`.
2. **HITL Pause/Approve + Time-Travel Replay Flow in UI:** Open the Next.js DAG viewer (`localhost:3000` or exported static bundle), inspect a `WRITE/DELETE` suspended step, click **Approve & Resume**, then fork a failed run at Step $N$ with a modified prompt/model and verify `[TOOL_MOCKED]` indicators on replayed side-effect nodes.
3. **Live `cloudflared` Demo Verification:** Run `./scripts/tunnel.sh` and point the static dashboard endpoint switcher at the generated `trycloudflare.com` URL to confirm live CORS-safe DAG inspection.
