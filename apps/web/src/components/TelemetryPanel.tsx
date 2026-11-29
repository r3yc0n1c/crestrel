"use client";

import React from "react";
import { Activity, CheckCircle2, Cpu, Gauge } from "lucide-react";
import type { BenchmarkSummary, EvalReport } from "@/lib/types";

interface TelemetryPanelProps {
  evalReport: EvalReport;
  benchmark: BenchmarkSummary;
}

export function TelemetryPanel({ evalReport, benchmark }: TelemetryPanelProps) {
  const m = evalReport.metrics;
  const b = evalReport.baseline;

  return (
    <div className="grid gap-4 lg:grid-cols-2">
      <div className="rounded-xl border border-[#1e2736] bg-[#0f141d] p-4">
        <div className="flex items-center justify-between">
          <div className="flex items-center gap-2 text-sm font-semibold text-slate-100">
            <CheckCircle2 className="h-4 w-4 text-emerald-400" />
            CI Regression Eval Gate
          </div>
          <span
            className={`rounded-full px-2.5 py-0.5 text-[11px] font-semibold ${
              evalReport.passed
                ? "bg-emerald-500/20 text-emerald-300"
                : "bg-rose-500/20 text-rose-300"
            }`}
          >
            {evalReport.passed ? "PASSED" : "FAILED"} ({m.total_cases} traces)
          </span>
        </div>

        <div className="mt-4 grid grid-cols-2 gap-3 sm:grid-cols-5">
          <StatCard label="JSON Schema" value={`${(m.json_schema_rate * 100).toFixed(1)}%`} target={`>= ${(b.min_json_schema_rate * 100).toFixed(0)}%`} />
          <StatCard label="Tool Accuracy" value={`${(m.tool_accuracy_rate * 100).toFixed(1)}%`} target={`>= ${(b.min_tool_accuracy_rate * 100).toFixed(0)}%`} />
          <StatCard label="Hallucination" value={`${(m.hallucination_rate * 100).toFixed(1)}%`} target={`<= ${(b.max_hallucination_rate * 100).toFixed(0)}%`} />
          <StatCard label="Policy & PII" value={`${(m.policy_pass_rate * 100).toFixed(1)}%`} target={`>= ${(b.min_policy_pass_rate * 100).toFixed(0)}%`} />
          <StatCard label="Eval p95" value={`${m.p95_latency_ms.toFixed(1)} ms`} target={`<= ${b.max_p95_latency_ms} ms`} />
        </div>

        <div className="mt-4 max-h-48 overflow-auto rounded-lg border border-[#1e2736] bg-[#080b10]">
          <table className="w-full text-left text-xs">
            <thead className="border-b border-[#1e2736] text-slate-400">
              <tr>
                <th className="px-3 py-2">Trace Case</th>
                <th className="px-3 py-2">HTTP</th>
                <th className="px-3 py-2">Latency</th>
                <th className="px-3 py-2">Gate</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[#1e2736]">
              {evalReport.cases.map((c) => (
                <tr key={c.id}>
                  <td className="px-3 py-1.5 font-mono text-slate-200">{c.id}</td>
                  <td className="px-3 py-1.5 font-mono text-slate-400">{c.status}</td>
                  <td className="px-3 py-1.5 font-mono text-slate-400">{c.latency_ms} ms</td>
                  <td className="px-3 py-1.5">
                    <span className={c.passed ? "text-emerald-400" : "text-rose-400"}>
                      {c.passed ? "PASS" : "FAIL"}
                    </span>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>

      <div className="rounded-xl border border-[#1e2736] bg-[#0f141d] p-4">
        <div className="flex items-center justify-between">
          <div className="flex items-center gap-2 text-sm font-semibold text-slate-100">
            <Gauge className="h-4 w-4 text-cyan-400" />
            k6 Proxy Overhead Benchmark
          </div>
          <span className="inline-flex items-center gap-1 font-mono text-[11px] text-slate-400">
            <Cpu className="h-3.5 w-3.5" />
            {benchmark.hardware}
          </span>
        </div>

        <div className="mt-4 grid grid-cols-2 gap-3 sm:grid-cols-3">
          <StatCard label="Sustained RPS" value={`${benchmark.rps.toFixed(0)} req/s`} target="target >= 2,000" />
          <StatCard label="Proxy Overhead p95" value={`${benchmark.proxy_overhead_p95_ms.toFixed(2)} ms`} target="target < 5.0 ms" />
          <StatCard label="End-to-End p95" value={`${benchmark.p95_ms.toFixed(2)} ms`} target={`err ${(benchmark.error_rate * 100).toFixed(2)}%`} />
        </div>

        <div className="mt-4 rounded-lg border border-[#1e2736] bg-[#080b10] p-3 text-xs text-slate-300">
          <div className="flex items-center gap-1.5 font-semibold text-cyan-300">
            <Activity className="h-3.5 w-3.5" />
            Local Hardware &amp; $0 Demo Blueprint
          </div>
          <ul className="mt-2 space-y-1 text-slate-400">
            <li>• <code className="text-slate-200">llama.cpp</code> Q4_K_M 3B/4B GGUF (~2.1–2.7 GB VRAM on GTX 1650 4 GB)</li>
            <li>• Go proxy + in-process INT8 ONNX NER &amp; BGE-small + Postgres + Redis (~3 GB RAM)</li>
            <li>• Static Next.js dashboard on Vercel/Cloudflare Pages + <code className="text-slate-200">cloudflared</code> live tunnel</li>
          </ul>
        </div>
      </div>
    </div>
  );
}

function StatCard({ label, value, target }: { label: string; value: string; target: string }) {
  return (
    <div className="rounded-lg border border-[#1e2736] bg-[#080b10] p-2.5">
      <div className="text-[11px] text-slate-400">{label}</div>
      <div className="mt-0.5 font-mono text-base font-bold text-slate-100">{value}</div>
      <div className="mt-0.5 font-mono text-[10px] text-slate-500">{target}</div>
    </div>
  );
}
