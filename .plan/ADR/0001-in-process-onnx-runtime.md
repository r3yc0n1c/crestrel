# ADR-0001: In-Process CPU ONNX Inference with Pure-Go WordPiece & Graceful Fallback

**Status:** Accepted  
**Date:** 2026-11-29

## Context

Crestrel requires sub-5ms PII/secret NER (`PER`, `LOC`) and 384-dimensional semantic cache embeddings (`BAAI/bge-small-en-v1.5`) without introducing a separate Python sidecar microservice (which adds HTTP IPC overhead, serialization latency, and extra container operational weight) and without consuming scarce GPU VRAM needed by `llama.cpp` (4 GB GTX 1650).

## Decision

Load ONNX Runtime dynamically in-process from Go via `github.com/yalue/onnxruntime_go v1.25.0` (`internal/ortenv`), paired with a pure-Go WordPiece tokenizer (`internal/pii/wordpiece.go`) preserving exact UTF-8 byte spans:
- INT8 quantized `distilbert-NER-ONNX` (~63 MB on disk) runs in 900-byte whitespace-aligned chunks under `hybrid` (uppercase heuristic trigger) or `strict` PII modes.
- INT8 quantized `BAAI/bge-small-en-v1.5` (~33 MB on disk) computes CLS embeddings for `pgvector` HNSW search and `/v1/embeddings`.
- Both layers degrade gracefully to Regex-only NER and deterministic FNV-trigram `HashEmbedder` when model weights are absent (fast unit tests, stripped builds, or `CRESTREL_PII_MODE=regex` peak throughput benchmarks).

## Consequences

- **Positive:** Zero network hops on the hot path; keeps GPU VRAM free for local LLM inference; gateway boots cleanly even before `make models`.
- **Negative:** Requires shared `libonnxruntime.so` matching ABI (`CRESTREL_ORT_LIB_PATH`) on hosts enabling ONNX; CGO must stay enabled during `go build`/`go test -race`.
