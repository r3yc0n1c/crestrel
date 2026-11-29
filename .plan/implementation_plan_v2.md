# Crestrel — Visual E2E Guide, UI Polish & Vercel Deployment Plan

## Goal Description

Enable anyone opening the hosted Crestrel Next.js UI on Vercel to:
1. Explore the full architecture immediately in **24/7 Static Demo Mode** (polished DAG viewer, time-travel fork preview, HITL approvals, eval/benchmark telemetry).
2. Connect their **live local `llama.cpp` + Crestrel Go gateway** (either locally on `http://127.0.0.1:8080` or over `https://*.trycloudflare.com`) and follow a reproducible **visual E2E testing guide** directly inside the browser without needing external `curl` commands.
3. Deploy cleanly to **Vercel** (`output: "export"`).

> [!IMPORTANT]
> **Why local LLM setup is required for live E2E tests:** Vercel hosts only the static Next.js frontend (`apps/web/out`). Inference (`llama.cpp` on `:8081`), Postgres/`pgvector` (`:5435`), Redis (`:6385`), ONNX NER/BGE embeddings, and tool sandboxing run inside your local Go gateway. Static mode works 24/7 with pre-captured fixtures; live execution activates only when connected to a running gateway.

---

## User Review Required

> [!NOTE]
> **Browser HTTPS -> Localhost Behavior:** Modern Chromium and Firefox allow an HTTPS Vercel origin (`https://*.vercel.app`) to call `http://127.0.0.1:8080` on the same machine as a potentially trustworthy origin, provided Crestrel's CORS allows it (`CRESTREL_CORS_ORIGINS=*` or the Vercel URL). Safari or testing from another device requires `./scripts/tunnel.sh` (`https://*.trycloudflare.com`). Both paths are documented in the E2E guide.

> [!IMPORTANT]
> **Live Demo Security Recommendation:** When exposing a local gateway via `cloudflared`, set `CRESTREL_ADMIN_TOKEN` and `CRESTREL_CORS_ORIGINS=https://<your-app>.vercel.app`. Setting `CRESTREL_DEV_RETURN_RESUME_TOKEN=true` is recommended only during controlled local/demo sessions so resume tokens display in Playground outputs for interactive HITL testing.

---

## Proposed Changes

### 1. Visual E2E Testing Guide & README Integration

Create a dedicated tester-facing visual guide and link it from `README.md` so any user with the Vercel link can bring up the local LLM stack and visually verify every capability end-to-end.

#### [NEW] [E2E_TESTING.md](file:///home/rey/workspace/crestrel/E2E_TESTING.md)
- **Local Stack Prerequisites & Boot Checklist:**
  - Verify `make up` (Postgres `pgvector:pg17` `:5435`, Redis 8 `:6385`), `make models` (INT8 DistilBERT NER + BGE-small ONNX), `make llama` (`llama-server` on `:8081` with 3B/4B `Q4_K_M` GGUF), `make gateway` (`:8080`, optionally setting `CRESTREL_DEV_RETURN_RESUME_TOKEN=true` for interactive browser HITL tests), and optional `make tunnel`.
  - Verify `/healthz` reports `status: "ok"`, `postgres: true`, `ner_onnx: true`.
- **Mode A — Static Fixture Visual Sanity (Zero Local Setup):**
  - Verifying pre-loaded DAG traversal, node inspection, redaction audit hashes, simulated Time-Travel Fork branching, HITL queue UI, and Telemetry stats on Vercel.
- **Mode B — Live Local LLM Visual E2E Walkthrough (7 Scenarios):**
  1. **Connect Vercel UI to Local Gateway** (via `http://127.0.0.1:8080` or `cloudflared` HTTPS URL + optional `Bearer` admin token) -> confirm header badge switches to `Live Gateway (ONNX NER · PG:OK)`.
  2. **Hybrid PII & Secret Firewall (`Playground -> PII Redaction` preset):** Send prompt containing an email/SSN/API key/name -> verify `X-Crestrel-PII-Redactions >= 1`, click **Inspect in DAG**, confirm `PII_REDACTED` node hashes + placeholder substitution (`[REDACTED:...]`), and confirm `llama-server` never received raw PII.
  3. **Two-Tier Semantic Cache (`Playground -> Semantic Cache` preset):** Run query 1 (`X-Crestrel-Cache: MISS`, real GPU latency), run exact or paraphrased query 2 (`X-Crestrel-Cache: HIT:l1_exact` or `HIT:l2_semantic`, sub-10ms latency, `CACHE_HIT` DAG node, metric tile increment).
  4. **Structured JSON Schema (`Playground -> JSON Schema` preset):** Send `response_format: json_schema` -> verify valid JSON passes schema check cleanly and appears in `LLM_RESPONSE`.
  5. **Capability Sandbox `DENY` (`Playground -> Blocked Shell Tool`):** Execute `shell_exec` via `/v1/tools/execute` -> verify `403 DENIED`, red `POLICY_DENIED` node in DAG.
  6. **HITL `WRITE`/`DELETE` Suspension & Cryptographic Resume (`Playground -> HITL Approval`):** Execute `write_refund` or `exec_sql` `DELETE` -> verify `202 AWAITING_APPROVAL`, copy `resume_token` from response, switch to **HITL Approvals** tab, inspect scrubbed `tool_args`, click **Approve & Resume**, confirm `APPROVAL_RESOLVED` -> `TOOL_EXECUTED` -> `COMPLETED` and single-use rejection on retry.
  7. **Deterministic Time-Travel Fork & Replay:** Select `TOOL_EXECUTED` or `LLM_RESPONSE` step in DAG, override `System Prompt` / `Temperature`, click **Fork & Replay Deterministically**, confirm purple forked branch renders side-by-side in `DagViewer` with `TOOL_MOCKED` node (`ArgDrift` flag on arg changes) without re-executing live tool side effects.
- **Troubleshooting Section:** Chrome/Safari mixed-content behavior on HTTPS Vercel -> HTTP localhost, port conflicts (`:8080` / `:8081`), stale cache clear command.

#### [MODIFY] [README.md](file:///home/rey/workspace/crestrel/README.md)
Add link to `E2E_TESTING.md` under Quickstart / Live Tunnel Demo and concise Vercel deploy settings.

---

### 2. Interactive UI Polish & Live Playground (`apps/web`)

Upgrade the UI from read-only trace viewer into a crisp, recruiter- and tester-ready workbench while keeping bundle weight tiny (`output: "export"`, zero extra npm dependencies).

#### [MODIFY] [types.ts](file:///home/rey/workspace/crestrel/apps/web/src/lib/types.ts)
- Add `tool_args?: Record<string, unknown>;` to `Approval`.
- Add `PlaygroundResponse` type capturing HTTP status, latency ms, Crestrel headers (`runId`, `cache`, `piiRedactions`, `overheadUs`, `crestrelStatus`), and parsed JSON body.

#### [MODIFY] [client.ts](file:///home/rey/workspace/crestrel/apps/web/src/lib/client.ts)
- Support optional `adminToken` in `CrestrelClient(baseUrl, adminToken)` sending `Authorization: Bearer <token>` on admin control-plane calls (`getSavedAdminToken` / `saveAdminToken` in `sessionStorage`).
- Add live execution methods (`sendChatCompletion`, `executeTool`) reading exposed Crestrel headers (`X-Crestrel-Run-ID`, `X-Crestrel-Cache`, `X-Crestrel-PII-Redactions`, `X-Crestrel-Overhead-Us`, `X-Crestrel-Status`) and client-measured RTT.

#### [NEW] [PlaygroundPanel.tsx](file:///home/rey/workspace/crestrel/apps/web/src/components/PlaygroundPanel.tsx)
A focused interactive runner tab (**Live Playground**) for testing the local LLM + gateway straight from the browser:
- **5 One-Click Presets:** PII Redaction (`llama.cpp` chat), Semantic Cache Hit, JSON Schema Output, HITL `write_refund` Suspend (`/v1/tools/execute`), Blocked `shell_exec` `DENY` (`/v1/tools/execute`).
- **Editable Request Form:** Endpoint toggle (`/v1/chat/completions`, `/v1/tools/execute`), model name, tenant header (`X-Crestrel-Tenant`), temperature, message/JSON editor.
- **Live Inspector Result Card:** Status pill (`200`, `202`, `403`, `429`), response header chips (`X-Crestrel-Cache`, `X-Crestrel-PII-Redactions`, `X-Crestrel-Overhead-Us`, `X-Crestrel-Run-ID`), pretty JSON response, **1-click Copy Resume Token** (when returned), and **Inspect Run in DAG** button that loads the live DAG immediately.
- **Static Mode Banner:** Clear setup notice pointing to `E2E_TESTING.md` when no live gateway is connected.

#### [MODIFY] [DagViewer.tsx](file:///home/rey/workspace/crestrel/apps/web/src/components/DagViewer.tsx)
- Add internal `FitViewSync` component (`useReactFlow().fitView`) triggered when `primaryDag.run.run_id` or `forkDag?.run.run_id` changes so switching runs always frames the DAG cleanly.
- Display richer node context (short preview of `tool_name`, `model`, `cache tier`, or `findings` count) and a subtle top-left node-type color legend overlay.
- Clean edge spacing (`y` stride and fork lane offset) and smoother mini-badges for `TOOL_MOCKED` vs `HITL SUSPENDED`.

#### [MODIFY] [TimeTravelDrawer.tsx](file:///home/rey/workspace/crestrel/apps/web/src/components/TimeTravelDrawer.tsx)
- Add 1-click Copy button on `event_id` / `payload` and show a clean summary strip when the selected node belongs to a forked branch (`TOOL_MOCKED`, `source_event_id`, `arg_drift` warning badge).
- Auto-populate `model` from the active run if the user hasn't typed a custom override.

#### [MODIFY] [ApprovalQueue.tsx](file:///home/rey/workspace/crestrel/apps/web/src/components/ApprovalQueue.tsx)
- Render scrubbed `tool_args` JSON snippet, expiration timestamp/countdown, and `resolved_by` audit info.
- Add sort priority (`PENDING` items pinned first) and support pre-filling `token` from the Playground when testing HITL interactively.

#### [MODIFY] [TelemetryPanel.tsx](file:///home/rey/workspace/crestrel/apps/web/src/components/TelemetryPanel.tsx)
- Add the missing `Policy & PII Guard` metric card (`evalReport.metrics.policy_pass_rate`) to align with the 5 eval dimensions.
- Display an explicit badge clarifying that CI Eval & k6 panels reflect the captured repo baseline (`bundle.json`) alongside live Postgres summary counters when connected.

#### [MODIFY] [page.tsx](file:///home/rey/workspace/crestrel/apps/web/src/app/page.tsx) & [globals.css](file:///home/rey/workspace/crestrel/apps/web/src/app/globals.css)
- Header polish: connection mode indicator pill (`LIVE` emerald dot vs `STATIC DEMO` slate dot), optional collapsible/compact `Admin Token` input alongside gateway URL, quick **Reset to Localhost (`:8080`)** / **Static Demo** actions, and mobile-friendly wrapping.
- Add **Est. Token Spend** (`total_cost_micros` formatted in `$`) or sub-label on top metric tiles, subtle atmospheric radial gradient background + crisp scrollbars in `globals.css`, and wire the new **Live Playground** tab seamlessly alongside **Execution DAG**, **HITL Approvals**, and **CI Evals & k6 Benchmarks**.

---

### 3. Vercel Readiness & Fixture Refresh

#### [NEW] [apps/web/vercel.json](file:///home/rey/workspace/crestrel/apps/web/vercel.json)
Minimal Vercel configuration ensuring clean static headers for `/fixtures/bundle.json` (`Cache-Control: no-cache` so updates deploy immediately) and documenting Root Directory = `apps/web` in `E2E_TESTING.md` / `README.md`.

#### [MODIFY] [apps/web/public/fixtures/bundle.json](file:///home/rey/workspace/crestrel/apps/web/public/fixtures/bundle.json)
Re-run `./scripts/seed-fixtures.sh` after verification so static fixtures reflect our latest verified benchmark (`~2,200 RPS`, `0.78ms` overhead p95, `6,550 RPS` cache) and eval metrics (`51ms` p95).

---

## Verification Plan

### Automated Checks
1. **Typecheck & Static Export Build:**
   ```bash
   cd apps/web && pnpm typecheck && pnpm build
   ```
   Verify zero TypeScript errors and clean static output generation in `apps/web/out/`.
2. **Fixture Re-seed & Parity Check:**
   ```bash
   ./scripts/seed-fixtures.sh && make test
   ```
   Confirm `bundle.json` updates cleanly and existing Go + Python test suites remain 100% green.

### Manual & Visual Verification (via Browser Subagent)
1. Start local stack (`make up`, `make llama`, `make gateway CRESTREL_DEV_RETURN_RESUME_TOKEN=true`), serve `apps/web` (`pnpm dev` or `npx serve apps/web/out`), and visually verify in the browser subagent:
   - Static Demo mode loads cleanly with no console errors, crisp DAG layout, telemetry cards, and approval queue.
   - Switching to `http://127.0.0.1:8080` shows `Live Gateway (ONNX NER · PG:OK)`.
   - Running **PII Redaction**, **Semantic Cache Hit**, **HITL Suspend + Resolve**, and **Time-Travel Fork** scenarios from the Playground/DAG UI produces expected status, headers, nodes, and screenshots for `walkthrough.md`.
