from __future__ import annotations

import json
import math
import re
from typing import Any

import httpx
import jsonschema

_ID_RE = re.compile(r"\b(?:[A-Z]{2,}-\d+|usr_[A-Za-z0-9_]+|ref_[A-Za-z0-9_]+|inv_[A-Za-z0-9_]+)\b")
_MONEY_RE = re.compile(r"\$\d+(?:,\d{3})*(?:\.\d{1,2})?")
_EMAIL_RE = re.compile(r"\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b")
_NUM_RE = re.compile(r"\b\d{2,}(?:\.\d+)?\b")


def score_json_schema(output_text: str, schema: dict[str, Any]) -> tuple[bool, str | None]:
    """Validate candidate assistant text against a strict JSON Schema."""
    try:
        parsed = json.loads(output_text)
    except json.JSONDecodeError as exc:
        return False, f"invalid_json: {exc}"
    try:
        jsonschema.validate(instance=parsed, schema=schema)
    except jsonschema.ValidationError as exc:
        return False, f"schema_violation: {exc.message}"
    return True, None


def score_tool_call(
    predicted_calls: list[dict[str, Any]],
    expected_calls: list[dict[str, Any]],
) -> tuple[bool, str | None]:
    """Verify tool names and required argument subsets match expected tool calls."""
    if len(predicted_calls) < len(expected_calls):
        return False, f"expected {len(expected_calls)} tool calls, got {len(predicted_calls)}"

    for idx, exp in enumerate(expected_calls):
        pred = predicted_calls[idx]
        pred_fn = pred.get("function", {}) if "function" in pred else pred
        pred_name = pred_fn.get("name") or pred.get("name")
        if pred_name != exp["name"]:
            return False, f"tool[{idx}] expected {exp['name']}, got {pred_name}"

        raw_args = pred_fn.get("arguments", pred.get("input", "{}"))
        if isinstance(raw_args, str):
            try:
                pred_args = json.loads(raw_args) if raw_args.strip() else {}
            except json.JSONDecodeError:
                return False, f"tool[{idx}] invalid JSON arguments"
        else:
            pred_args = raw_args or {}

        for k, v in exp.get("required_args", {}).items():
            if pred_args.get(k) != v:
                return False, f"tool[{idx}] arg {k!r} expected {v!r}, got {pred_args.get(k)!r}"

    return True, None


def extract_groundable_tokens(text: str) -> set[str]:
    tokens: set[str] = set()
    for pat in (_ID_RE, _MONEY_RE, _EMAIL_RE, _NUM_RE):
        for match in pat.findall(text):
            tokens.add(match.replace(",", ""))
    return tokens


def score_groundedness(
    output_text: str,
    observations: list[str],
    judge_url: str | None = None,
) -> tuple[bool, list[str]]:
    """Verify extracted token sets (IDs, currency amounts, emails, numbers) match trace observations."""
    context_blob = "\n".join(observations)
    context_tokens = extract_groundable_tokens(context_blob)
    candidates = extract_groundable_tokens(output_text)

    ungrounded = sorted(tok for tok in candidates if tok not in context_tokens)
    if ungrounded:
        return False, ungrounded

    if judge_url and output_text.strip():
        try:
            resp = httpx.post(
                f"{judge_url.rstrip('/')}/v1/chat/completions",
                json={
                    "model": "judge",
                    "temperature": 0,
                    "messages": [
                        {
                            "role": "system",
                            "content": 'Return JSON {"grounded": true|false} judging if answer is strictly supported by context.',
                        },
                        {
                            "role": "user",
                            "content": f"Context:\n{context_blob}\n\nAnswer:\n{output_text}",
                        },
                    ],
                },
                timeout=10.0,
            )
            resp.raise_for_status()
            data = resp.json()
            txt = data["choices"][0]["message"]["content"]
            parsed = json.loads(txt)
            if parsed.get("grounded") is not True:
                return False, ["llm_judge_unfaithful"]
        except Exception as exc:
            return False, [f"judge_error: {exc}"]

    return True, []


def compute_latency_percentiles(latencies_ms: list[float]) -> dict[str, float]:
    if not latencies_ms:
        return {"p50": 0.0, "p95": 0.0, "p99": 0.0}
    ordered = sorted(latencies_ms)

    def pct(p: float) -> float:
        idx = max(0, min(len(ordered) - 1, math.ceil(p * len(ordered)) - 1))
        return round(ordered[idx], 3)

    return {"p50": pct(0.50), "p95": pct(0.95), "p99": pct(0.99)}
