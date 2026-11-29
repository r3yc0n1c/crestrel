# Product Requirements Document (PRD) — Crestrel

**Status:** Delivered (v0.1)  
**Owner:** Raja Majumdar  
**Target Roles / Use Cases:** Applied AI Systems, Forward Deployed Engineering, Zero-Trust Backend Infrastructure

---

## 1. Executive Summary

Crestrel is a zero-trust deterministic execution plane for AI agents. Instead of embedding brittle safety, caching, budgeting, and logging logic inside every agent application, Crestrel sits as a drop-in OpenAI (`/v1/chat/completions`, `/v1/models`, `/v1/embeddings`) and Anthropic (`/v1/messages`) HTTP/SSE reverse proxy plus tool execution gateway (`/v1/tools/execute`).

It solves four production failure modes of autonomous agents:
1. **Non-reproducible failures & unsafe retries:** Every prompt hash, redaction, model response, policy check, and tool output is persisted to an immutable PostgreSQL execution DAG, letting engineers fork any failed run at Step $N$ and replay deterministically with side-effecting APIs automatically mocked.
2. **PII / secret exfiltration & dangerous tool calls:** Outbound prompts and tool arguments/outputs pass through a sub-5ms two-tier PII firewall (regex/Luhn/secret patterns + in-process INT8 DistilBERT ONNX NER) and declarative YAML capability policies (`ALLOW`, `REQUIRE_APPROVAL`, `DENY`).
3. **Runaway token cost & latency spikes:** Atomic Redis Lua token-bucket rate limiting and daily microdollar spend caps combine with two-tier semantic caching (`L1` in-memory exact + `L2` `pgvector` HNSW powered by in-process `BAAI/bge-small-en-v1.5`), upstream fallback, and automated JSON Schema repair.
4. **Silent prompt/model regressions in CI:** A Python CI evaluation gate (`crestrel-eval`) replays golden production traces against candidate models/policies and blocks merges on schema, tool-call, groundedness, security, or latency regressions.

---

## 2. Target Personas

- **AI Platform / Backend Engineer:** Needs one drop-in gateway in front of local `llama.cpp` or hosted OpenAI/Anthropic endpoints with sub-5ms proxy overhead, centralized audit logs, and zero-trust guardrails.
- **Forward Deployed Engineer / On-Call Operator:** Needs to inspect failed agent runs visually as a DAG, approve or reject suspended `WRITE`/`DELETE` tool calls via signed webhooks/UI, and fork-replay Step $N$ without hitting live customer billing/DB endpoints.
- **Applied AI / ML Engineer:** Needs automated CI regression gates (`JSON Schema`, `Tool Accuracy`, `Groundedness`, `Policy/PII`, `p95 Latency`) before shipping prompt or model swaps.

---

## 3. Functional Requirements

### FR-1: Protocol Normalization & Proxy Execution
- Accept standard OpenAI (`/v1/chat/completions`, `/v1/models`, `/v1/embeddings` supporting single string and string-array inputs) and Anthropic (`/v1/messages`) JSON and SSE streaming requests.
- Normalize requests/responses into an internal canonical model, preserve `response_format` JSON schemas downstream, and translate streamed OpenAI deltas to Anthropic events (`message_start`, `content_block_delta`, `message_stop`) when required.

### FR-2: Hybrid PII & Secret Firewall
- Redact sensitive patterns deterministically before caching, logging, or forwarding upstream:
  - Tier 1 (Regex + Validators): PEM keys, JWTs, API keys (`sk-`, `AKIA`, `ghp_`, `github_pat_`, `xox*`, `Bearer`), SSN, Luhn-validated credit cards, email, phone, non-loopback IPv4.
  - Tier 2 (CPU ONNX NER): `distilbert-NER-ONNX` (`PER`, `LOC`) via pure-Go WordPiece tokenization with graceful regex fallback when model weights are absent.
- Expose redaction count via `X-Crestrel-PII-Redactions` and log zero raw PII in Postgres (`redaction_audit` stores span offsets and truncated SHA-256 hashes only).

### FR-3: Atomic Rate Limit & Cost Budget Governor
- Enforce per-tenant TPM, burst capacity (`rate_limited`), and UTC daily microdollar spend cap (`daily_budget_exceeded`) atomically in one Redis `EVALSHA` Lua call.
- Strictly reject requests exceeding configured burst caps (`429 Retry-After`) and reconcile actual spend delta (`actual - estimated`) after upstream token usage returns.

### FR-4: Two-Tier Semantic Cache & Resilience
- Compute cache keys strictly over PII-redacted prompt text, model, and canonical `spec_hash` (`response_format` + tool definitions) so structured-output requests never collide with free-text cache entries.
- Check L1 exact in-memory cache first, then L2 `pgvector` HNSW cosine similarity (`>= threshold`) using 384-dim INT8 ONNX `BAAI/bge-small-en-v1.5` embeddings, deduplicated per `(tenant_id, model, spec_hash, prompt_hash)`.
- On upstream `5xx` or invalid JSON output, fail over to `CRESTREL_FALLBACK_URL` and/or retry once with schema repair instructions.

### FR-5: Capability Sandboxing & Cryptographic HITL Approvals
- Evaluate every LLM `tool_calls` (including buffered SSE tool calls) and `POST /v1/tools/execute` invocation against YAML rules (`deploy/policies/default.yaml`):
  - `READ` (`get_*`, `list_*`, `search_*`, `read_*`, `fetch_*`, single-statement `SELECT`): auto-`ALLOW`.
  - `DENY` (`drop_*`, `shell_exec`): block (`403` / SSE `crestrel.policy_denied`).
  - `WRITE` / `DELETE` / unclassified: suspend run (`AWAITING_APPROVAL`, HTTP `202` / SSE `crestrel.approval_required`), persist single-use SHA-256 token hash + PII-scrubbed arguments, issue HMAC-SHA256 signed `resume_token`, and fire signed webhook (`X-Crestrel-Signature-256`).
- Resolve via `POST /v1/approvals/{token}/resolve` with atomic DB lock (`status='PENDING' AND expires_at > now()`) to block replay and TOCTOU double execution.

### FR-6: Immutable Execution DAG & Time-Travel Fork/Replay
- Persist runs and events into `execution_events` protected by a PostgreSQL `BEFORE UPDATE OR DELETE` trigger (`reject_event_mutation()`).
- Provide `GET /v1/runs`, `GET /v1/runs/{id}/dag`, and `POST /v1/runs/{id}/fork`:
  - Clone prefix steps `1..StepSeq-1`, apply `system_prompt`, `model`, `temperature`, `seed`, or `policy_override` changes at `StepSeq`, and traverse recursive run lineage (`depth <= 16`) to serve recorded `TOOL_EXECUTED` outputs as `TOOL_MOCKED` (`ArgDrift` flagged when arguments differ).
  - Never fabricate mocks for unrecorded `WRITE`/`DELETE` calls (suspend for HITL or fail).

### FR-7: CI Regression Eval Gate & Static Trace Dashboard
- CLI `crestrel-eval` replays `evals/golden_traces.jsonl` against `evals/baseline.json` thresholds and fails non-zero on regressions (`min_json_schema_rate`, `min_tool_accuracy_rate`, `max_hallucination_rate`, `min_policy_pass_rate`, `max_p95_latency_ms`).
- Next.js `output: "export"` UI renders pre-seeded traces from `/fixtures/bundle.json` out-of-the-box and switches live to local gateway or `cloudflared` tunnel URLs.

---

## 4. Non-Functional Requirements

| Category | Requirement | Target / Verification |
| --- | --- | --- |
| Proxy Latency | Sub-5ms p95 gateway overhead (regex + async audit) at >= 2,000 RPS | k6 `proxy_overhead.js` (`p95 < 5.0ms` @ 2,200 RPS, `< 1%` errors) |
| Semantic Cache Throughput | Low-latency cache serving under concurrency | k6 `semantic_cache.js` (`p95 < 25ms`, `< 1%` errors) |
| Local Hardware Budget | Fits consumer 4 GB VRAM GPU + 24 GB RAM | 3B/4B `Q4_K_M` GGUF (`~2.56 GiB` VRAM) + ONNX/Go/PG/Redis (`~3-4 GiB` RAM) |
| Deployment Simplicity | $0 static frontend + pure 12-factor env config | `next build` static export; single root `.env` injected at process boundary |
| Zero-Trust Integrity | Append-only event store, constant-time admin bearer auth, exact CORS | DB trigger tests + `TestCORSStrictExactOriginAndAdminAuth` + token tamper tests |

---

## 5. API Surface Summary

- **Proxy Plane:** `POST /v1/chat/completions`, `POST /v1/messages`, `POST /v1/embeddings`, `GET /v1/models`
- **Tool & HITL Plane:** `POST /v1/tools/execute`, `POST /v1/approvals/{token}/resolve`
- **Control Plane (`RequireAdminAuth` when `CRESTREL_ADMIN_TOKEN` set):** `GET /v1/runs`, `GET /v1/runs/{id}/dag`, `POST /v1/runs/{id}/fork`, `GET /v1/approvals`, `GET /v1/policies`, `GET /v1/metrics/summary`, `GET /healthz`
