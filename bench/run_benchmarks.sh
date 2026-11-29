#!/usr/bin/env bash
set -euo pipefail
source "$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/scripts/env.sh"

OUT_DIR="${ROOT_DIR}/bench/results"
mkdir -p "$OUT_DIR"

TARGET_RPS="${TARGET_RPS:-2200}"
DURATION="${DURATION:-10s}"

cd "${ROOT_DIR}"
go build -C services/gateway -o /tmp/crestrel-mock ./cmd/mockupstream
go build -C services/gateway -o /tmp/crestrel-gw ./cmd/gateway

/tmp/crestrel-mock -addr 127.0.0.1:18081 >/tmp/crestrel-bench-mock.log 2>&1 &
MPID=$!

# Clear previous benchmark tenant buckets and raise ceiling in temp benchmark policy so 8k+ RPS loops do not self-throttle.
python3 - <<PY
from pathlib import Path
import yaml

pol = yaml.safe_load(Path("${ROOT_DIR}/deploy/policies/default.yaml").read_text())
pol["budgets"]["default_tpm"] = 120000000
pol["budgets"]["default_burst"] = 1000000
pol["budgets"]["daily_cost_micros"] = 50000000000
Path("/tmp/crestrel-bench-policy.yaml").write_text(yaml.safe_dump(pol))
PY

docker compose --env-file "${ROOT_DIR}/.env" -f "${ROOT_DIR}/deploy/docker-compose.yml" exec -T redis redis-cli --scan --pattern "crestrel:*k6-*" 2>/dev/null | xargs -r docker compose -f "${ROOT_DIR}/deploy/docker-compose.yml" exec -T redis redis-cli DEL >/dev/null 2>&1 || true

CRESTREL_UPSTREAM_URL="http://127.0.0.1:18081" \
CRESTREL_GATEWAY_PORT="18080" \
CRESTREL_GATEWAY_ADDR=":18080" \
CRESTREL_POLICY_PATH="/tmp/crestrel-bench-policy.yaml" \
CRESTREL_PII_MODE="regex" \
CRESTREL_ASYNC_AUDIT="true" \
/tmp/crestrel-gw >/tmp/crestrel-bench-gw.log 2>&1 &
GPID=$!

trap 'kill $MPID $GPID 2>/dev/null || true' EXIT

for _ in $(seq 1 30); do
  if curl -fsS http://127.0.0.1:18080/healthz >/dev/null 2>&1; then
    break
  fi
  sleep 0.3
done

# Warm L1 + Redis connection pool + script SHA cache before timed k6 run.
for _ in $(seq 1 32); do
  curl -fsS -X POST http://127.0.0.1:18080/v1/chat/completions \
    -H "Content-Type: application/json" \
    -H "X-Crestrel-Tenant: k6-bench" \
    -d '{"model":"llama-3.2-3b-instruct","temperature":0,"messages":[{"role":"user","content":"Summarize order ORD-4092 refund eligibility under SLA policy."}]}' >/dev/null
done

run_k6() {
  local script_path="$1"
  local summary_out="$2"
  if command -v k6 >/dev/null 2>&1; then
    k6 run \
      -e GATEWAY_URL=http://127.0.0.1:18080 \
      -e TARGET_RPS="$TARGET_RPS" \
      -e DURATION="$DURATION" \
      --summary-export="$summary_out" \
      "$script_path"
  else
    local extra_flags=()
    if docker --version 2>&1 | grep -qi podman; then
      extra_flags+=(--userns=keep-id)
    fi
    docker run --rm --network=host "${extra_flags[@]}" \
      -v "${ROOT_DIR}:/work:ro" \
      -v "${OUT_DIR}:/out" \
      -e GATEWAY_URL=http://127.0.0.1:18080 \
      -e TARGET_RPS="$TARGET_RPS" \
      -e DURATION="$DURATION" \
      docker.io/grafana/k6:latest run \
      --summary-export="/out/$(basename "$summary_out")" \
      "/work/${script_path#"${ROOT_DIR}/"}"
  fi
}

echo "=== Running k6 Proxy Overhead Benchmark (target=${TARGET_RPS} RPS, duration=${DURATION}) ==="
run_k6 "${ROOT_DIR}/bench/k6/proxy_overhead.js" "${OUT_DIR}/proxy_overhead_summary.json"

echo "=== Running k6 Semantic Cache Benchmark ==="
run_k6 "${ROOT_DIR}/bench/k6/semantic_cache.js" "${OUT_DIR}/semantic_cache_summary.json"

echo "Benchmarks complete. Summaries written to ${OUT_DIR}/"
