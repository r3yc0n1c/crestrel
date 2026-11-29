# Visual End-to-End (E2E) Testing Guide

This guide walks anyone with the live **Next.js Crestrel URL** (on Vercel or `localhost:3000`) through verifying every zero-trust feature visually inside the browser.

> **Static vs. Live Mode:** Opening the Vercel URL alone shows **24/7 Static Demo Mode** backed by pre-captured production traces (`public/fixtures/bundle.json`). Live prompt execution, real PII ONNX redaction, `pgvector` semantic cache hits, Redis token-bucket limiting, live HITL approvals, and forked LLM replays require running the **local `llama.cpp` + Crestrel gateway** stack below.

---

## 1. Prerequisites & Local LLM Setup

On a Linux/macOS host with Go 1.26+, Docker/Podman, Python (`uv`), and `llama.cpp` (`llama`):

```bash
# 1. Start Postgres (pgvector:pg17 on :5435) and Redis 8 (:6385)
make up

# 2. Download INT8 ONNX models (bge-small-en-v1.5 + distilbert-ner-onnx, ~96 MB total)
make models

# 3. Start local llama.cpp server on 127.0.0.1:8081 (3B/4B Q4_K_M GGUF, ~2.6 GB VRAM)
make llama
```

In a second terminal, start the Crestrel Go gateway with **interactive resume tokens enabled** (`CRESTREL_DEV_RETURN_RESUME_TOKEN=true`) so the browser Playground can display HITL tokens for approval tests:

```bash
# 4. Run Crestrel Go gateway on :8080 (repo root)
make gateway CRESTREL_DEV_RETURN_RESUME_TOKEN=true CRESTREL_CORS_ORIGINS="*"
```

Verify the gateway reports Postgres + ONNX NER healthy:

```bash
curl -s http://127.0.0.1:8080/healthz
# Expected: {"ner_onnx":true,"postgres":true,"status":"ok"}
```

### Optional: Testing from Vercel on Another Device or Safari (`cloudflared`)

Modern Chromium/Firefox allow an HTTPS Vercel site to call `http://127.0.0.1:8080` directly on the same machine. On Safari or another device, expose the gateway over HTTPS with Cloudflare Quick Tunnel:

```bash
make tunnel
# Copy the printed https://<random>.trycloudflare.com URL
```

---

## 2. Mode A — Static Fixture Smoke Check (No Local Stack Needed)

Even with no gateway running:

1. Open the Vercel URL (or `make web` -> `http://localhost:3000`).
2. Confirm the top-left subtitle shows **`Static 24/7 Fixture Mode`** and the 5 metric tiles populate (`Audited Runs`, `DAG Events`, `Pending HITL`, `Semantic Cache Hits`, `Avg LLM Latency` + `$ spend`).
3. On **Execution DAG & Time-Travel**, click any run on the left and click nodes (`PII REDACTED`, `LLM RESPONSE`, `TOOL EXECUTED`, `TOOL MOCKED (REPLAY)`) to inspect SHA hashes, latency, and JSON payloads in the right drawer.
4. Click **Fork & Replay Deterministically** in the right drawer to preview how a purple forked branch connects off the selected step.
5. Open **CI Evals & k6 Benchmarks** to view the golden trace table and benchmark metrics.

---

## 3. Mode B — Live Local LLM Visual E2E Walkthrough

### Step 1: Connect the Live Next.js UI to Your Gateway

1. In the top bar, paste `http://127.0.0.1:8080` (or click the **:8080** pill) — or paste your `https://*.trycloudflare.com` URL.
2. *(Optional)* If you set `CRESTREL_ADMIN_TOKEN` on your gateway, expand/fill the **Token** field (`Bearer` token stays in `sessionStorage` only).
3. Click **Connect**.
4. Confirm the status indicator turns emerald: **`LIVE · Live Gateway (ONNX NER · PG:OK)`**.

---

### Step 2: Test Hybrid PII & Secret Firewall (`llama.cpp` E2E)

1. Open the **Live Playground** tab.
2. Click the **PII Firewall (Live LLM)** preset. It pre-fills an outbound prompt containing an email (`alice@acme.io`), SSN (`123-45-6789`), and personal name (`Sarah Jenkins`).
3. Click **Run Request**.
4. **Expected result:**
   - HTTP `200 OK`
   - Response header chips show **`X-Crestrel-PII-Redactions: 3`** (or `>= 2` depending on entity count) and **`X-Crestrel-Cache: MISS`**.
   - Model reply references `[REDACTED:EMAIL:1]` / `[REDACTED:SSN:1]` — raw PII never leaves the gateway or appears in `llama-server` logs.
5. Click **Inspect in DAG**:
   - Confirm an amber **`PII REDACTED`** node leads into **`LLM REQUEST`** -> **`LLM RESPONSE`**.
   - Select the **`PII REDACTED`** node and confirm only byte spans (`start`, `end`, `tier`, `hash`) — never plaintext secrets — are stored in `redaction_audit`.

---

### Step 3: Test Two-Tier Semantic Cache (`L1` / `L2 pgvector`)

1. Back in **Live Playground**, click **Semantic Cache** preset (`temperature: 0`), then click **Run Request** once.
   - **Run 1:** **`X-Crestrel-Cache: MISS`** with full `llama.cpp` inference latency (typically `300–4500 ms`).
2. Wait ~200ms and click **Run Request** again (same prompt or a close paraphrase like `"Can I get a refund on order ORD-4092 under DOC-17?"`).
   - **Run 2:** **`X-Crestrel-Cache: HIT:l1_exact`** (exact repeat) or **`HIT:l2_semantic`** (paraphrase via `bge-small-en-v1.5` + `pgvector` HNSW) with `X-Crestrel-Overhead-Us` in **low single-digit milliseconds / sub-ms**.
3. Click **Inspect in DAG** -> verify green **`SEMANTIC CACHE HIT`** node appears and **Semantic Cache Hits** header counter increments on **Refresh**.

---

### Step 4: Test Strict JSON Schema Enforcement

1. In **Live Playground**, click the **JSON Schema** preset (`response_format: json_schema` requiring `order_id`, `status`, `eligible`).
2. Click **Run Request**.
3. **Expected result:** `200 OK` returning raw valid JSON matching the schema (forwarded to `llama.cpp` via `response_format` and verified on return by `validateSchema`).

---

### Step 5: Test Capability Sandbox `DENY` Rule

1. In **Live Playground**, click **Blocked `shell_exec` (`DENY`)** (`POST /v1/tools/execute`).
2. Click **Run Request**.
3. **Expected result:**
   - HTTP **`403 Forbidden`** with `{"status":"DENIED","evaluation":{"effect":"DENY","tier":"DELETE","rule":"shell_exec"}}`.
   - Clicking **Inspect in DAG** shows a crimson **`POLICY DENIED`** node on a **`FAILED`** run.

---

### Step 6: Test HITL `WRITE` Suspension & Single-Use Cryptographic Resume

1. In **Live Playground**, click **HITL `write_refund` (`202`)** (`POST /v1/tools/execute`) and click **Run Request**.
2. **Expected result:**
   - HTTP **`202 Accepted`** with `status: "AWAITING_APPROVAL"` and `resume_token` (because gateway runs with `CRESTREL_DEV_RETURN_RESUME_TOKEN=true`).
   - Click **Copy Resume Token** in the Playground response header bar (it also auto-links into the Approvals view).
3. Switch to the **HITL Approvals** tab (`Pending` count badge incremented).
4. Verify the pending card shows **`write_refund`**, decoded sanitized **`tool_args`**, and `PENDING` badge.
5. Paste the `resume_token` (if not prefilled) and click **Approve & Resume**.
6. **Expected result:**
   - Status updates cleanly to **`APPROVED`**.
   - Return to **Execution DAG & Time-Travel** -> select the run -> confirm **`APPROVAL REQUESTED`** -> **`APPROVAL RESOLVED`** -> **`TOOL EXECUTED`**.
   - Trying the same `resume_token` again fails cleanly (single-use atomic DB lock).

---

### Step 7: Test Deterministic Time-Travel Fork & Replay

1. On **Execution DAG & Time-Travel**, open a run that contains a **`TOOL EXECUTED`** event (from Step 6 or seeded traces).
2. Click any step at or after the tool execution, enter a modified **Override System Prompt** (for example: `"Respond strictly in bullet points mentioning only verified tool fields."`) and set `Temp = 0`.
3. Choose **Mock All Recorded (`deterministic`)** and click **Fork & Replay Deterministically from Step #N**.
4. **Expected result:**
   - A purple **`fork @ step N`** branch renders alongside the main DAG lane.
   - Any tool call emitted by the forked LLM turn whose name/arguments match Postgres lineage resolves as **`TOOL MOCKED (REPLAY)`** — **without invoking the live tool again**.
   - If the forked model picks different arguments (`write_refund` amount changed), inspect the `TOOL_MOCKED` node to verify `"arg_drift": true`.

---

## 4. Troubleshooting

| Symptom | Likely Cause | Fix |
| --- | --- | --- |
| Vercel HTTPS UI fails connecting to `http://127.0.0.1:8080` | Browser mixed-content block (common on Safari / strict mobile browsers) | Run `make tunnel` and paste the `https://*.trycloudflare.com` URL |
| `401 unauthorized control-plane request` | Gateway has `CRESTREL_ADMIN_TOKEN` enabled | Enter the same token in the UI header `Token` box and click **Connect** |
| Step 6 returns `202` with no `resume_token` | `CRESTREL_DEV_RETURN_RESUME_TOKEN` is `false` | Restart gateway with `CRESTREL_DEV_RETURN_RESUME_TOKEN=true` |
| Semantic cache keeps returning an old reply across tests | Same prompt + `temperature <= 0.25` hit `L1`/`L2` cache | Change tenant header (`X-Crestrel-Tenant`) or bump `temperature > 0.25` |
