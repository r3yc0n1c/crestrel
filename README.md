# Crestrel — Deterministic AI Agent Execution Runtime, Time-Travel Replay Proxy & Eval Gateway

Crestrel is a zero-trust AI agent execution plane sitting between agent clients (OpenAI and Anthropic SDKs) and LLM/tool backends. It enforces sub-5ms PII redaction, atomic rate/cost budgets, declarative capability sandboxing with cryptographic Human-in-the-Loop (HITL) resume tokens, semantic caching, immutable Postgres DAG auditing, deterministic time-travel replay, and CI regression evaluation.

```mermaid
flowchart LR
    Agent["Agent SDK (OpenAI / Anthropic)"] -->|"POST /v1/chat/completions or /v1/messages"| GW["Go Gateway (:8080)"]
    Agent -->|"POST /v1/tools/execute"| GW
    GW -->|"Hybrid Regex + INT8 DistilBERT ONNX NER"| PII["PII Firewall"]
    PII -->|"Atomic Lua EVALSHA"| Redis["Redis 8 (:6385)"]
    PII -->|"L1 LRU + INT8 BGE-small + HNSW"| PG["PostgreSQL 17 + pgvector (:5435)"]
    GW -->|"Cache Miss / Fallback + JSON Repair"| LLM["llama.cpp (:8081) / Upstream"]
    LLM -->|"tool_calls / tool_use"| Policy["YAML Capability Sandbox"]
    Policy -->|"WRITE / DELETE"| HITL["HMAC-SHA256 Resume Token + Webhook"]
    GW <-->|"Fork Step N (Mocked Tool Side Effects)"| PG
    UI["Next.js Static DAG Viewer (Vercel / CF Pages)"] <-->|"REST + CORS / cloudflared"| GW
    Evals["Python CI Eval Gate (services/evals)"] -->|"Golden Trace Replay"| GW
```

## Capabilities

1. **Event-Sourced Time-Travel Replay (`services/gateway/internal/replay`)**
   - Drop-in OpenAI (`/v1/chat/completions`, `/v1/models`, `/v1/embeddings`) and Anthropic (`/v1/messages`) proxy normalizing requests, responses, and SSE streams into an append-only PostgreSQL DAG (`deploy/migrations/001_init.sql`, guarded against `UPDATE`/`DELETE` via trigger).
   - `POST /v1/runs/{id}/fork` clones immutable steps `1..N-1`, applies prompt/model/temperature/policy overrides from Step $N$, and deterministically serves recorded `TOOL_EXECUTED` outputs from Postgres lineage (`TOOL_MOCKED`) without re-triggering side-effecting APIs.

2. **Sub-5ms Hybrid PII Firewall & Capability Sandboxing (`services/gateway/internal/pii`, `internal/policy`)**
   - **Tier 1:** Pre-compiled regex + Luhn credit card checksum + secret prefix detection (`sk-`, `AKIA`, `ghp_`, `github_pat_`, `xoxb-`, JWT, Bearer, PEM, SSN, email, phone, IPv4).
   - **Tier 2:** In-process CPU INT8 ONNX NER (`distilbert-ner-onnx`, `63 MB` on disk) loaded via `yalue/onnxruntime_go` (`libonnxruntime.so`) and a pure-Go WordPiece tokenizer with UTF-8 byte-offset tracking (`PER`, `LOC`).
   - **Capability Sandbox:** Declarative YAML rules (`deploy/policies/default.yaml`) auto-allow `READ` tools (`get_*`, `SELECT` SQL), block `DENY` tools (`shell_exec`, `drop_*`), and suspend `WRITE`/`DELETE` calls in `AWAITING_APPROVAL` with a single-use HMAC-SHA256 resume token and signed webhook (`X-Crestrel-Signature-256`).

3. **Semantic Cache, Rate Governor & Fallback (`services/gateway/internal/ratelimit`, `internal/cache`, `internal/proxy`)**
   - Atomic Redis Lua script (`token_bucket.lua`) enforces per-tenant TPM/burst buckets and daily microdollar cost ceilings in one `EVALSHA` round-trip.
   - L1 in-memory cache + L2 `pgvector` HNSW cosine similarity search powered by in-process INT8 ONNX `BAAI/bge-small-en-v1.5` (`33 MB` on disk, `384` dims) strictly keyed on PII-redacted prompts.
   - Automatic upstream fallback and JSON Schema repair retry when `response_format` validation fails or upstream returns `5xx`.

4. **CI Regression Eval Gate (`services/evals`, `.github/workflows/ci.yml`)**
   - Replays `evals/golden_traces.jsonl` against the gateway, scoring JSON schema adherence, tool-call accuracy, deterministic trace groundedness (plus optional `--judge-url`), policy assertions, and p95 latency against `evals/baseline.json`.

5. **Static-Exportable Next.js DAG Viewer (`apps/web`)**
   - Builds to static HTML/JS (`output: 'export'`) for $0 hosting on Vercel or Cloudflare Pages using pre-captured trace fixtures (`apps/web/public/fixtures/bundle.json`), with a header endpoint switcher to connect live to `http://127.0.0.1:8080` or a `cloudflared` tunnel URL.

## Quickstart

```bash
# 1. Start Postgres (pgvector:pg17 on :5435) and Redis (redis:8 on :6385)
make up

# 2. Download INT8 ONNX models (bge-small-en-v1.5 + distilbert-ner-onnx, ~96 MB total)
make models

# 3. Start local llama.cpp server on :8081 (auto-detects cached 3B/4B Q4_K_M GGUF)
make llama

# 4. Run Crestrel Go gateway on :8080
make gateway

# 5. Start Next.js trace viewer on :3000 (or deploy apps/web/out to Vercel/CF Pages)
make web
```

### Live Tunnel Demo ($0 Hosting) & Visual E2E Guide

```bash
./scripts/tunnel.sh
```
Paste `http://127.0.0.1:8080` or the generated `https://*.trycloudflare.com` URL into the endpoint bar in the hosted Next.js viewer ([`deploy/cloudflared/README.md`](deploy/cloudflared/README.md)), then follow [`.plan/E2E_TESTING.md`](.plan/E2E_TESTING.md) to run all 7 interactive tests visually.

### Deploying to Vercel

- Set **Root Directory** to `apps/web` (`output: "export"` writes static HTML/JS to `out/`).
- Optional build env: `NEXT_PUBLIC_CRESTREL_API_URL` (leave empty for default Static Demo Mode with endpoint switcher).

## Verification & Observed Benchmarks

Measured on local hardware (`Intel Core i5-9300H 4c/8t`, `NVIDIA GeForce GTX 1650 4096 MiB VRAM`, `22 GiB RAM`):

- **Go Test Suite (`go test -v -race ./...`):** 15 passed across 13 packages (Postgres immutability trigger, `pgvector` cosine cache with `spec_hash` isolation, Redis Lua token bucket + daily budget, in-process ONNX NER + BGE embeddings, signed single-use HITL tokens preserving `tool_args`, SSE streaming sandbox, CORS/admin auth, deterministic fork/replay tool mocking, OpenAI/Anthropic proxy + fallback).
- **Local `llama.cpp` E2E (`Llama-3.2-3B-Instruct-UD-Q4_K_XL.gguf`, `-ngl 99 -c 4096`):** `2,558 MiB / 4,096 MiB` VRAM used; outbound prompt PII redacted to `[REDACTED:EMAIL:1]` before inference.
- **CI Regression Eval Gate (`services/evals`):** `9/9` golden trace scenarios passed (`100.0%` JSON schema adherence, `100.0%` tool accuracy, `0.0%` hallucination rate, `100.0%` policy/PII guard, `42.83 ms` p95 latency).
- **k6 Load Benchmarks (`./bench/run_benchmarks.sh` with `CRESTREL_ASYNC_AUDIT=true`, `CRESTREL_PII_MODE=regex`):**
  - `proxy_overhead.js`: **2,199.9 RPS** (`22,001 / 22,001` checks passed, `0.00%` error rate), proxy overhead **0.27 ms median / 0.91 ms p95**, end-to-end **0.46 ms median / 1.60 ms p95**.
  - `semantic_cache.js`: **6,815.4 RPS** (`34,088 / 34,088` checks passed, `0.00%` error rate), **3.96 ms p95**.
