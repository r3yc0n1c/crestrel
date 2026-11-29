#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MODELS_DIR="${ROOT_DIR}/models"

download_file() {
  local url="$1"
  local dest="$2"
  mkdir -p "$(dirname "$dest")"
  if [[ -s "$dest" ]]; then
    echo "Exists: $dest"
    return 0
  fi
  echo "Downloading $url -> $dest"
  curl -fsSL --retry 3 "$url" -o "${dest}.tmp"
  mv "${dest}.tmp" "$dest"
}

BGE_BASE="https://huggingface.co/Xenova/bge-small-en-v1.5/resolve/main"
download_file "${BGE_BASE}/onnx/model_int8.onnx" "${MODELS_DIR}/bge-small-en-v1.5/model.onnx"
download_file "${BGE_BASE}/vocab.txt" "${MODELS_DIR}/bge-small-en-v1.5/vocab.txt"
download_file "${BGE_BASE}/config.json" "${MODELS_DIR}/bge-small-en-v1.5/config.json"

NER_BASE="https://huggingface.co/onnx-community/distilbert-NER-ONNX/resolve/main"
download_file "${NER_BASE}/onnx/model_int8.onnx" "${MODELS_DIR}/distilbert-ner-onnx/model.onnx"
download_file "${NER_BASE}/vocab.txt" "${MODELS_DIR}/distilbert-ner-onnx/vocab.txt"
download_file "${NER_BASE}/config.json" "${MODELS_DIR}/distilbert-ner-onnx/config.json"

echo "ONNX models ready under ${MODELS_DIR}:"
du -sh "${MODELS_DIR}/bge-small-en-v1.5" "${MODELS_DIR}/distilbert-ner-onnx"
