# ADR-0005: Deterministic CI Trace Regression Gate & Static-First Trace Dashboard

**Status:** Accepted  
**Date:** 2026-11-29

## Context

LLM CI pipelines often flake due to external API keys, stochastic generation variance, or missing local GPUs, while portfolio/recruiter demos fail whenever a local laptop sleeps.

## Decision

1. **Deterministic Eval Gate (`services/evals`, `scripts/eval.sh`):** Replay `evals/golden_traces.jsonl` against an isolated `mockupstream` + gateway (`CRESTREL_SEMANTIC_CACHE=false`) validating JSON schema adherence, tool-call accuracy, trace token groundedness (with optional `--judge-url` for live LLMs), PII/policy enforcement, and `p95 <= 250ms` against `evals/baseline.json`.
2. **Static-First Next.js Viewer (`apps/web`):** Compile with `output: "export"` bundling pre-seeded real traces (`apps/web/public/fixtures/bundle.json` exported by `scripts/seed-fixtures.sh`) for $0 Vercel/Cloudflare Pages hosting, with an endpoint switcher to connect live to `localhost:8080` or `cloudflared` quick tunnels.

## Consequences

- **Positive:** Fast, reproducible CI gate (~50ms p95) independent of live GPU or OpenAI quotas; zero-cost always-on UI demo with instant upgrade to live inspection.
- **Negative:** Live local `llama-server` evaluation requires `--gateway` override and relaxed latency thresholds outside CI.
