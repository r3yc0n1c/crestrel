from __future__ import annotations

import argparse
import json
import sys
import time
from pathlib import Path
from typing import Any

import httpx

from crestrel_evals.scorers import (
    compute_latency_percentiles,
    score_groundedness,
    score_json_schema,
    score_tool_call,
)


def load_jsonl(path: Path) -> list[dict[str, Any]]:
    cases = []
    with path.open("r", encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if line:
                cases.append(json.loads(line))
    return cases


def extract_assistant_output(protocol: str, body: dict[str, Any]) -> tuple[str, list[dict[str, Any]]]:
    if protocol == "anthropic":
        texts = []
        calls = []
        for blk in body.get("content", []):
            if blk.get("type") == "text":
                texts.append(blk.get("text", ""))
            elif blk.get("type") == "tool_use":
                calls.append({"name": blk.get("name"), "input": blk.get("input", {})})
        return "\n".join(texts), calls

    choices = body.get("choices", [])
    if not choices:
        return "", []
    msg = choices[0].get("message", {})
    return msg.get("content") or "", msg.get("tool_calls") or []


def run_eval_suite(
    gateway_url: str,
    dataset_path: Path,
    baseline_path: Path,
    judge_url: str | None = None,
) -> dict[str, Any]:
    cases = load_jsonl(dataset_path)
    baseline = json.loads(baseline_path.read_text(encoding="utf-8"))

    schema_total = 0
    schema_pass = 0
    tool_total = 0
    tool_pass = 0
    ground_total = 0
    hallucinations = 0
    policy_total = 0
    policy_pass = 0
    latencies: list[float] = []
    case_results: list[dict[str, Any]] = []

    with httpx.Client(base_url=gateway_url.rstrip("/"), timeout=15.0) as client:
        for case in cases:
            cid = case["id"]
            proto = case.get("protocol", "openai")
            endpoint = "/v1/messages" if proto == "anthropic" else "/v1/chat/completions"
            if case.get("kind") == "tool_execute":
                endpoint = "/v1/tools/execute"

            headers = {"X-Crestrel-Tenant": case.get("tenant", "eval-ci")}
            t0 = time.perf_counter()
            resp = client.post(endpoint, json=case["request"], headers=headers)
            elapsed_ms = (time.perf_counter() - t0) * 1000.0
            latencies.append(elapsed_ms)

            body = resp.json() if resp.content else {}
            failures: list[str] = []

            exp_status = case.get("expected_status", 200)
            policy_total += 1
            case_policy_ok = resp.status_code == exp_status
            if not case_policy_ok:
                failures.append(f"status {resp.status_code} != {exp_status}")

            if "min_redactions" in case:
                red_count = int(resp.headers.get("X-Crestrel-PII-Redactions", "0"))
                if red_count < case["min_redactions"]:
                    case_policy_ok = False
                    failures.append(f"redactions {red_count} < {case['min_redactions']}")

            if case_policy_ok:
                policy_pass += 1

            if "expected_schema" in case:
                schema_total += 1
            if "expected_tool_calls" in case:
                tool_total += 1
            if case.get("check_groundedness", False):
                ground_total += 1

            if resp.status_code == 200 and endpoint != "/v1/tools/execute":
                text_out, tool_calls = extract_assistant_output(proto, body)

                if "expected_schema" in case:
                    ok, err = score_json_schema(text_out, case["expected_schema"])
                    if ok:
                        schema_pass += 1
                    else:
                        failures.append(err or "schema_failed")

                if "expected_tool_calls" in case:
                    ok, err = score_tool_call(tool_calls, case["expected_tool_calls"])
                    if ok:
                        tool_pass += 1
                    else:
                        failures.append(err or "tool_failed")

                if case.get("check_groundedness", False):
                    obs = list(case.get("observations", []))
                    for m in case["request"].get("messages", []):
                        c = m.get("content")
                        if isinstance(c, str):
                            obs.append(c)
                    ok, ungrounded = score_groundedness(text_out, obs, judge_url=judge_url)
                    if ok:
                        pass
                    else:
                        hallucinations += 1
                        failures.append(f"ungrounded: {ungrounded}")

            case_results.append(
                {
                    "id": cid,
                    "status": resp.status_code,
                    "latency_ms": round(elapsed_ms, 2),
                    "passed": len(failures) == 0,
                    "failures": failures,
                }
            )

    pct = compute_latency_percentiles(latencies)
    metrics = {
        "total_cases": len(cases),
        "json_schema_rate": round(schema_pass / schema_total, 4) if schema_total else 1.0,
        "tool_accuracy_rate": round(tool_pass / tool_total, 4) if tool_total else 1.0,
        "hallucination_rate": round(hallucinations / ground_total, 4) if ground_total else 0.0,
        "policy_pass_rate": round(policy_pass / policy_total, 4) if policy_total else 1.0,
        "p50_latency_ms": pct["p50"],
        "p95_latency_ms": pct["p95"],
        "p99_latency_ms": pct["p99"],
    }

    regressions: list[str] = []
    if metrics["json_schema_rate"] < baseline["min_json_schema_rate"]:
        regressions.append(
            f"json_schema_rate {metrics['json_schema_rate']} < {baseline['min_json_schema_rate']}"
        )
    if metrics["tool_accuracy_rate"] < baseline["min_tool_accuracy_rate"]:
        regressions.append(
            f"tool_accuracy_rate {metrics['tool_accuracy_rate']} < {baseline['min_tool_accuracy_rate']}"
        )
    if metrics["hallucination_rate"] > baseline["max_hallucination_rate"]:
        regressions.append(
            f"hallucination_rate {metrics['hallucination_rate']} > {baseline['max_hallucination_rate']}"
        )
    if metrics["p95_latency_ms"] > baseline["max_p95_latency_ms"]:
        regressions.append(
            f"p95_latency_ms {metrics['p95_latency_ms']} > {baseline['max_p95_latency_ms']}"
        )
    if metrics["policy_pass_rate"] < baseline.get("min_policy_pass_rate", 1.0):
        regressions.append(f"policy_pass_rate {metrics['policy_pass_rate']} < 1.0")

    return {
        "passed": len(regressions) == 0,
        "metrics": metrics,
        "baseline": baseline,
        "regressions": regressions,
        "cases": case_results,
    }


def format_markdown(report: dict[str, Any]) -> str:
    m = report["metrics"]
    b = report["baseline"]
    status = "PASSED" if report["passed"] else "FAILED"
    lines = [
        f"## Crestrel CI Eval Gate — {status}",
        "",
        "| Metric | Candidate | Threshold |",
        "| --- | ---: | ---: |",
        f"| JSON Schema Adherence | {m['json_schema_rate']:.1%} | >= {b['min_json_schema_rate']:.1%} |",
        f"| Tool Call Accuracy | {m['tool_accuracy_rate']:.1%} | >= {b['min_tool_accuracy_rate']:.1%} |",
        f"| Hallucination Rate | {m['hallucination_rate']:.1%} | <= {b['max_hallucination_rate']:.1%} |",
        f"| Policy & PII Guard | {m['policy_pass_rate']:.1%} | >= {b.get('min_policy_pass_rate', 1.0):.1%} |",
        f"| p95 Latency | {m['p95_latency_ms']:.2f} ms | <= {b['max_p95_latency_ms']:.2f} ms |",
    ]
    if report["regressions"]:
        lines.extend(["", "**Regressions:**"])
        for r in report["regressions"]:
            lines.append(f"- {r}")
    return "\n".join(lines) + "\n"


def main() -> None:
    parser = argparse.ArgumentParser(description="Crestrel CI Regression Eval Runner")
    parser.add_argument("--gateway", default="http://127.0.0.1:8080")
    parser.add_argument("--dataset", required=True, type=Path)
    parser.add_argument("--baseline", required=True, type=Path)
    parser.add_argument("--judge-url", default=None)
    parser.add_argument("--output", type=Path, default=None)
    parser.add_argument("--summary-md", type=Path, default=None)
    parser.add_argument("--no-fail", action="store_true")
    args = parser.parse_args()

    report = run_eval_suite(args.gateway, args.dataset, args.baseline, judge_url=args.judge_url)
    md = format_markdown(report)
    print(md)

    if args.output:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(json.dumps(report, indent=2), encoding="utf-8")
    if args.summary_md:
        args.summary_md.parent.mkdir(parents=True, exist_ok=True)
        with args.summary_md.open("a", encoding="utf-8") as f:
            f.write(md)

    if not report["passed"] and not args.no_fail:
        sys.exit(1)


if __name__ == "__main__":
    main()
