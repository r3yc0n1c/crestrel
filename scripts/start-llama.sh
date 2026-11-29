#!/usr/bin/env bash
set -euo pipefail
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/env.sh"

LLAMA_BIN="${LLAMA_BIN:-$(command -v llama || echo /home/rey/.local/bin/llama)}"
if [[ ! -x "$LLAMA_BIN" ]]; then
  echo "llama binary not found at $LLAMA_BIN" >&2
  exit 1
fi

MODEL_PATH="${CRESTREL_LLAMA_MODEL:-}"
if [[ -z "$MODEL_PATH" ]]; then
  CANDIDATES=(
    "$HOME/.cache/huggingface/hub/models--unsloth--Llama-3.2-3B-Instruct-GGUF/snapshots"/*/Llama-3.2-3B-Instruct-UD-Q4_K_XL.gguf
    "$HOME/.cache/huggingface/hub/models--unsloth--Phi-4-mini-instruct-GGUF/snapshots"/*/Phi-4-mini-instruct-Q4_K_M.gguf
    "$HOME/.cache/huggingface/hub/models--unsloth--gemma-3-4b-it-qat-GGUF/snapshots"/*/gemma-3-4b-it-qat-Q4_K_M.gguf
    "$HOME/.cache/huggingface/hub/models--unsloth--Qwen3.5-4B-GGUF/snapshots"/*/Qwen3.5-4B-Q4_K_M.gguf
  )
  for c in "${CANDIDATES[@]}"; do
    if [[ -f "$c" ]]; then
      MODEL_PATH="$c"
      break
    fi
  done
fi

if [[ -z "$MODEL_PATH" || ! -f "$MODEL_PATH" ]]; then
  echo "No local GGUF found. Set CRESTREL_LLAMA_MODEL=/path/to/model.gguf" >&2
  exit 1
fi

PORT="${CRESTREL_LLAMA_PORT:-8081}"
CTX="${CRESTREL_LLAMA_CTX:-4096}"
NGL="${CRESTREL_LLAMA_NGL:-99}"

echo "Starting llama serve on 127.0.0.1:${PORT} with ${MODEL_PATH} (ngl=${NGL}, ctx=${CTX})"
exec "$LLAMA_BIN" serve \
  -m "$MODEL_PATH" \
  --host 127.0.0.1 \
  --port "$PORT" \
  -c "$CTX" \
  -ngl "$NGL" \
  -fa on
