#!/usr/bin/env bash
set -euo pipefail
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/env.sh"

GATEWAY_PORT="${CRESTREL_EVAL_GATEWAY_PORT:-18090}"
MOCK_PORT="${CRESTREL_EVAL_MOCK_PORT:-18091}"
GATEWAY_URL="${CRESTREL_EVAL_GATEWAY_URL:-http://127.0.0.1:${GATEWAY_PORT}}"

cd "${ROOT_DIR}"
go build -C services/gateway -o /tmp/crestrel-eval-mock ./cmd/mockupstream
go build -C services/gateway -o /tmp/crestrel-eval-gw ./cmd/gateway

/tmp/crestrel-eval-mock -addr "127.0.0.1:${MOCK_PORT}" >/tmp/crestrel-eval-mock.log 2>&1 &
MPID=$!
CRESTREL_UPSTREAM_URL="http://127.0.0.1:${MOCK_PORT}" \
CRESTREL_GATEWAY_PORT="${GATEWAY_PORT}" \
CRESTREL_GATEWAY_ADDR="127.0.0.1:${GATEWAY_PORT}" \
CRESTREL_SEMANTIC_CACHE="false" \
/tmp/crestrel-eval-gw >/tmp/crestrel-eval-gw.log 2>&1 &
GPID=$!

trap 'kill $MPID $GPID 2>/dev/null || true' EXIT

for _ in $(seq 1 50); do
  if curl -fsS "${GATEWAY_URL}/healthz" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done

if ! curl -fsS "${GATEWAY_URL}/healthz" >/dev/null 2>&1; then
  echo "eval gateway failed to start on ${GATEWAY_URL}" >&2
  cat /tmp/crestrel-eval-mock.log /tmp/crestrel-eval-gw.log >&2 || true
  exit 1
fi

cd "${ROOT_DIR}/services/evals"
uv run crestrel-eval --gateway "${GATEWAY_URL}" --dataset ../../evals/golden_traces.jsonl --baseline ../../evals/baseline.json "$@"
