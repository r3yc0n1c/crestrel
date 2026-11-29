# Unified 12-Factor `.env` Management — Implementation Plan

## Goal Description

Eliminate `.env` parsing hacks, duplicated connection strings, and working-directory path workarounds across Crestrel's services (`services/gateway`, `deploy/docker-compose.yml`, `scripts/*`, `bench/run_benchmarks.sh`, `services/evals`, and `apps/web`).

Following standard 12-factor production practice, **runtime services should read process environment variables only (`os.Getenv` / `process.env`)** and never parse `.env` files or walk parent directories at runtime. Local development gets one root `.env` loaded at process launch boundaries (`Makefile`, a single shared `scripts/env.sh`, and optional `.envrc` for `direnv`).

### Env Flow Across All Services

```mermaid
flowchart TB
    RootEnv["Root .env (Single Source of Truth)"] --> Make["Makefile (include .env + export + --env-file)"]
    RootEnv --> Shell["scripts/env.sh (sourced by scripts/* & bench/*)"]
    RootEnv --> Direnv[".envrc (optional direnv)"]
    Make --> Compose["docker compose (pgvector :5435, redis :6385)"]
    Make --> GW["Go Gateway built & run at repo root"]
    Make --> Web["Next.js (NEXT_PUBLIC_CRESTREL_API_URL)"]
    Shell --> Llama["llama.cpp (:8081) / tunnel.sh / seed / k6"]
```

---

## User Review Required

> [!IMPORTANT]
> **Behavior change for bare `cd services/gateway && go run ./cmd/gateway`:** Removing `loadDotEnv` and `resolveRepoPath` from `config.go` makes the Go binary strictly 12-factor (matching Docker/Kubernetes/systemd). Developers running `go run` outside `make` should either run from repo root after sourcing `.env` (`set -a; source .env; set +a`), use `make gateway`, or enable `direnv` via `.envrc`.

---

## Proposed Changes

### Root Environment & Process Launchers

Deduplicate derived variables in `.env.example` and inject root `.env` uniformly from `Makefile`, `scripts/env.sh`, and `.envrc`.

#### [MODIFY] [.env.example](file:///home/rey/workspace/crestrel/.env.example)
Remove redundant derived variables (`CRESTREL_DATABASE_URL`, `CRESTREL_REDIS_ADDR`, `CRESTREL_GATEWAY_ADDR`, `CRESTREL_UPSTREAM_URL`) from defaults (keeping them as optional overrides commented out for managed cloud Postgres/Redis/OpenAI):
```dotenv
CRESTREL_POSTGRES_HOST=127.0.0.1
CRESTREL_POSTGRES_PORT=5435
CRESTREL_POSTGRES_USER=crestrel
CRESTREL_POSTGRES_PASSWORD=crestrel_dev
CRESTREL_POSTGRES_DB=crestrel
# CRESTREL_DATABASE_URL=

CRESTREL_REDIS_HOST=127.0.0.1
CRESTREL_REDIS_PORT=6385
# CRESTREL_REDIS_ADDR=

CRESTREL_GATEWAY_PORT=8080
CRESTREL_LLAMA_PORT=8081
# CRESTREL_UPSTREAM_URL=
CRESTREL_FALLBACK_URL=
CRESTREL_UPSTREAM_API_KEY=

CRESTREL_POLICY_PATH=deploy/policies/default.yaml
CRESTREL_HITL_HMAC_SECRET=crestrel-dev-hmac-secret-change-in-prod
CRESTREL_DEV_RETURN_RESUME_TOKEN=false
CRESTREL_ADMIN_TOKEN=
CRESTREL_PII_MODE=hybrid
CRESTREL_ORT_LIB_PATH=/usr/lib/x86_64-linux-gnu/libonnxruntime.so.1.23.2
CRESTREL_EMBED_MODEL_DIR=models/bge-small-en-v1.5
CRESTREL_NER_MODEL_DIR=models/distilbert-ner-onnx
CRESTREL_CORS_ORIGINS=*
CRESTREL_ASYNC_AUDIT=false
NEXT_PUBLIC_CRESTREL_API_URL=
```

#### [NEW] [.envrc](file:///home/rey/workspace/crestrel/.envrc)
Optional 1-line `direnv` hook so interactive shells anywhere inside the repo automatically export root `.env`:
```bash
dotenv_if_exists .env
```

#### [MODIFY] [.gitignore](file:///home/rey/workspace/crestrel/.gitignore)
Ignore root `bin/` alongside `services/gateway/bin/`.

#### [MODIFY] [Makefile](file:///home/rey/workspace/crestrel/Makefile)
- Pass `--env-file .env` (when `.env` exists) to `docker compose` so Compose never looks in `deploy/.env`.
- Build and run `gateway` and `mock-upstream` with CWD at repo root (`go build -C services/gateway -o $(CURDIR)/bin/gateway ./cmd/gateway && ./bin/gateway`) so relative paths (`deploy/policies/default.yaml`, `models/...`) resolve naturally with zero `$(abspath ...)` hacks.

---

### Go Config & Tests (`services/gateway`)

Strip `.env` parsing and parent-directory walking from Go so runtime configuration is minimal, pure 12-factor, and shared by tests.

#### [MODIFY] [config.go](file:///home/rey/workspace/crestrel/services/gateway/internal/config/config.go)
- **Delete** `loadDotEnv` and `resolveRepoPath` (~45 lines removed).
- Derive `ListenAddr`, `DatabaseURL`, `RedisAddr`, and `UpstreamURL` once from base `CRESTREL_*` vars when explicit full URLs are unset:
  ```go
  dbURL := envOr("CRESTREL_DATABASE_URL", fmt.Sprintf(
      "postgres://%s:%s@%s:%s/%s?sslmode=disable",
      envOr("CRESTREL_POSTGRES_USER", "crestrel"),
      envOr("CRESTREL_POSTGRES_PASSWORD", "crestrel_dev"),
      envOr("CRESTREL_POSTGRES_HOST", "127.0.0.1"),
      envOr("CRESTREL_POSTGRES_PORT", "5435"),
      envOr("CRESTREL_POSTGRES_DB", "crestrel"),
  ))
  ```

#### [MODIFY] Go Integration Tests (`postgres_test.go`, `limiter_test.go`, `engine_test.go`, `replay/engine_test.go`, `control_test.go`, `handler_test.go`)
Replace 6 repeated `os.Getenv("CRESTREL_DATABASE_URL")` / `os.Getenv("CRESTREL_REDIS_ADDR")` fallback blocks with `config.LoadFromEnv().DatabaseURL` and `config.LoadFromEnv().RedisAddr`.

---

### Shell Scripts, Benchmarks & Next.js (`scripts/`, `bench/`, `apps/web`)

#### [NEW] [scripts/env.sh](file:///home/rey/workspace/crestrel/scripts/env.sh)
Shared 6-line script sourced by `start-llama.sh`, `tunnel.sh`, `seed-fixtures.sh`, and `bench/run_benchmarks.sh`:
```bash
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if [[ -f "${ROOT_DIR}/.env" ]]; then
  set -a
  # shellcheck disable=SC1091
  source "${ROOT_DIR}/.env"
  set +a
fi
```

#### [MODIFY] [start-llama.sh](file:///home/rey/workspace/crestrel/scripts/start-llama.sh), [tunnel.sh](file:///home/rey/workspace/crestrel/scripts/tunnel.sh), [seed-fixtures.sh](file:///home/rey/workspace/crestrel/scripts/seed-fixtures.sh), [run_benchmarks.sh](file:///home/rey/workspace/crestrel/bench/run_benchmarks.sh)
- Source `scripts/env.sh` at the top so running any script standalone reads root `.env`.
- Run built `/tmp/crestrel-gw` from `${ROOT_DIR}` (instead of `cd services/gateway`) so default relative paths work without repeating `CRESTREL_POLICY_PATH`, `CRESTREL_EMBED_MODEL_DIR`, `CRESTREL_NER_MODEL_DIR`, `CRESTREL_DATABASE_URL`, or `CRESTREL_REDIS_ADDR`.

#### [MODIFY] [next.config.ts](file:///home/rey/workspace/crestrel/apps/web/next.config.ts)
Expose `NEXT_PUBLIC_CRESTREL_API_URL` from process env cleanly without requiring a duplicate `apps/web/.env` file.

---

## Verification Plan

### Automated Tests
1. **Go Config, Vet & Race Suite:**
   ```bash
   make test
   ```
   Verifies single-source `config.LoadFromEnv()` derivation and all 13 Go packages + Python `pytest`.
2. **Gateway Boot from Repo Root (`.env` loaded via `Makefile`):**
   ```bash
   make gateway CRESTREL_GATEWAY_PORT=18089
   ```
   Confirms policy YAML and both ONNX models load cleanly without `loadDotEnv`/`resolveRepoPath` or `$(abspath ...)`.
3. **Standalone Script & Benchmark Run:**
   ```bash
   ./bench/run_benchmarks.sh
   ```
   Confirms `scripts/env.sh` loads `.env`, builds `/tmp/crestrel-gw`, runs from `${ROOT_DIR}`, and passes `k6` thresholds.
4. **Next.js Build:**
   ```bash
   cd apps/web && pnpm typecheck && pnpm build
   ```
