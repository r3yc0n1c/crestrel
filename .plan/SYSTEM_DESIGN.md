# System Design — Crestrel

## 1. High-Level Architecture

Crestrel separates its **hot proxy path** (Go 1.26, Redis 8, Postgres 17 + `pgvector`, in-process ONNX Runtime) from offline/operator workflows (Python CI eval runner and Next.js static dashboard).

```mermaid
flowchart LR
    SDK["Agent / SDK (OpenAI / Anthropic)"] -->|"HTTP/SSE"| CORS["WithCORS + ServeMux (:8080)"]
    CORS -->|"Chat / Messages"| Proxy["proxy.Handler"]
    CORS -->|"Tools / Runs / Approvals"| Ctrl["api.Control"]

    Proxy -->|"1. PII Scan"| PII["pii.Scanner (Regex + INT8 DistilBERT NER)"]
    PII -->|"2. EVALSHA"| Redis["Redis 8 (:6385) Lua Token Bucket & Daily Budget"]
    Redis -->|"3. L1 + HNSW"| Cache["cache.SemanticCache (INT8 BGE-small + pgvector)"]
    Cache -->|"4. Miss / Fallback / Repair"| LLM["Upstream LLM (llama.cpp :8081 / OpenAI / Fallback)"]
    LLM -->|"tool_calls"| Sandbox["policy.Engine (YAML Rules + HMAC HITL)"]
    Sandbox -->|"Immutable Events"| PG["PostgreSQL 17 (:5435)"]

    Ctrl <-->|"Fork / Replay Lineage"| Replay["replay.Engine"]
    Replay <--> PG
    Replay -->|"Re-run Turn"| Proxy
    Web["Next.js Static Viewer (Vercel / CF Pages)"] <-->|"REST + CORS / cloudflared"| CORS
    Eval["services/evals (crestrel-eval)"] -->|"Golden Traces"| CORS
```

---

## 2. Core Data Flows

### 2.1 Synchronous & Streaming Proxy Request Flow
1. **Parse & Normalize (`internal/canonical`):** OpenAI `/v1/chat/completions` and Anthropic `/v1/messages` (text, `tool_use`, `tool_result`, system blocks) normalize into `canonical.Request`. Outbound translation preserves `ResponseSchema` (`response_format`).
2. **PII & Secret Firewall (`internal/pii`):**
   - `ScanMessages` runs Tier-1 byte-prefiltered regex/Luhn rules, then optionally Tier-2 INT8 DistilBERT NER (900-byte whitespace-aligned chunks via pure-Go WordPiece tokenizer with UTF-8 byte offsets).
   - Overlaps favor Tier-1 regex over NER; replacements use indexed placeholders (`[REDACTED:EMAIL:1]`), storing only spans and SHA-256 prefix hashes in `redaction_audit`.
3. **Atomic Rate & Spend Governor (`internal/ratelimit`):** `Allow()` executes `token_bucket.lua` via `EVALSHA`, atomically updating `(tokens, ts)` and checking `daily_cost_micros`. Burst capacity is strictly capped by `DefaultBurst`. After upstream completion, `ReconcileBudget` adjusts Redis spend by `actualCost - estCost`.
4. **Two-Tier Semantic Cache (`internal/cache`, `internal/store`):**
   - `IsCacheable` guards stream=false and `temperature <= MaxTemperature`.
   - Keys include `(tenant_id, model, spec_hash, prompt_hash)` where `spec_hash` hashes canonicalized `response_format` + `tools`.
   - `L1` exact match serves `<100µs`; `L2` computes 384-dim `bge-small-en-v1.5` embedding and queries `pgvector` HNSW cosine similarity (`1 - (embedding <=> $4::vector)`). `PutSemanticCache` uses `ON CONFLICT (tenant_id, model, spec_hash, prompt_hash) DO UPDATE` backed by unique index `idx_cache_lookup`.
5. **Upstream Call, Fallback & Schema Repair (`internal/proxy`):**
   - Compiled `*jsonschema.Schema` objects cache in `Handler.schemaCache` keyed by `specHash`.
   - On `5xx` or schema failure, fails over to `CRESTREL_FALLBACK_URL`; on invalid JSON, retries once with a `user`-role schema repair instruction (avoiding trailing `system` turns incompatible with local Jinja chat templates).
   - In streaming mode (`stream: true`), text chunks flush live (`OpenAI` passthrough or `Anthropic` event translation), while `tool_calls` and subsequent `finish_reason` chunks buffer until capability sandboxing passes.
6. **Capability Sandbox & HITL (`internal/policy`):**
   - Precompiled rule regexes evaluate tools in YAML declaration order.
   - `REQUIRE_APPROVAL` invokes shared `SuspendForApproval`: scrubs `tc.Arguments`, logs `APPROVAL_REQUESTED`, creates an `approvals` row storing `SHA-256(token)`, signs `base64(runID:eventID:argsHash16:exp:nonce).hmac_sha256`, dispatches optional webhook (`X-Crestrel-Signature-256`, 3 retries), and returns `202` or `crestrel.approval_required`.

### 2.2 Asynchronous vs Synchronous Audit Logging
- **Sync mode (default):** Writes run creation and ordered events sequentially via `SELECT 1 FROM runs ... FOR UPDATE` + `MAX(seq_no) + 1`.
- **Async high-RPS mode (`CRESTREL_ASYNC_AUDIT=true`):** Pre-assigns `EventID = uuid.New()` and links `ParentEventID` in memory; worker goroutines drain batches of up to 256 jobs into `BatchWriteAudit` using bulk Postgres `UNNEST` inserts, falling back to per-job inserts if any batch fails. Before any HITL suspension or stream start, `flushSyncBeforeHITL` flushes buffered events synchronously so `approvals.event_id` foreign keys always exist.

### 2.3 Time-Travel Fork & Replay Flow
1. `ForkRun` loads the source `RunDAG`, creates a child run (`forked_from_run_id`, `fork_step_seq`), and clones prefix events `1..StepSeq-1` preserving `fork_source_event_id`.
2. Reconstructs the `LLM_REQUEST` at `<= StepSeq`, applies prompt/model/temperature/seed overrides, re-scans PII, and invokes upstream inference.
3. For emitted `tool_calls`:
   - `DENY` -> `POLICY_DENIED` (`FAILED`).
   - `mode="side_effects_mocked"` + `READ/ALLOW` -> runs live `toolRunner`.
   - Otherwise calls recursive CTE `FindRecordedToolOutput` (`depth <= 16`) prioritizing exact `canonical_hash` across parent lineage, emitting `TOOL_MOCKED` (`ArgDrift` flagged if args changed) without touching live side effects. Unrecorded `WRITE`/`DELETE` calls suspend for HITL; missing non-HITL tools fail explicitly.
4. Appends mocked tool outputs into a follow-up `LLM_RESPONSE` synthesis turn; errors on follow-up fail the forked run explicitly instead of returning partial state.

---

## 3. PostgreSQL Schema (`deploy/migrations/001_init.sql`)

| Table | Purpose | Key Constraints / Indexes |
| --- | --- | --- |
| `runs` | Run headers & branch metadata | `protocol IN ('openai','anthropic','tool')`, `status IN ('RUNNING','AWAITING_APPROVAL','COMPLETED','FAILED','REJECTED')`, `forked_from_run_id REFERENCES runs` |
| `execution_events` | Immutable ordered DAG steps | `UNIQUE(run_id, seq_no)`, `idx_events_tool_lookup`, `BEFORE UPDATE OR DELETE` trigger `reject_event_mutation()` |
| `approvals` | Single-use HITL approval state | `token_hash UNIQUE`, `status IN ('PENDING','APPROVED','REJECTED','EXPIRED')`, atomic `UPDATE ... WHERE token_hash=$1 AND status='PENDING' AND expires_at > now()` |
| `semantic_cache` | Vector + exact L2 prompt cache | `vector(384)` + HNSW `idx_cache_embedding_hnsw` (`vector_cosine_ops`) + unique `idx_cache_lookup(tenant_id, model, spec_hash, prompt_hash)` |

---

## 4. Configuration & Deployment Topology

- **12-Factor Env Boundary ([env_management.md](./ADR/env_management.md)):** Runtime binaries read `os.Getenv`/`process.env` only (`LoadFromEnv()` derives defaults from base `CRESTREL_*` host/port vars). `Makefile`, shared `scripts/env.sh`, and `.envrc` load root `.env` at launch boundaries and execute Go binaries from repo root.
- **Zero-Cost Hosting & Demo Stack:** Local GTX 1650 (4 GB VRAM) runs `llama.cpp` `Q4_K_M` 3B/4B (`~2.56 GiB`) alongside Go + Postgres + Redis + CPU ONNX (~3-4 GB RAM). Static Next.js (`apps/web/out`) ships with captured `bundle.json` fixtures for offline/recruiter demos and switches live over HTTPS via `cloudflared` quick tunnels.
