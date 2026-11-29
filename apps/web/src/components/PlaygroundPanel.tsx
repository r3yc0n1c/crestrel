"use client";

import React, { useState } from "react";
import {
  AlertTriangle,
  ArrowRight,
  Check,
  Copy,
  KeyRound,
  Play,
  ShieldCheck,
  Terminal,
  Zap,
} from "lucide-react";
import type { PlaygroundResult } from "@/lib/types";

type EndpointChoice = "/v1/chat/completions" | "/v1/tools/execute";

interface PresetScenario {
  id: string;
  label: string;
  badge: string;
  endpoint: EndpointChoice;
  tenant: string;
  hint: string;
  payload: Record<string, unknown>;
}

const PRESETS: PresetScenario[] = [
  {
    id: "pii",
    label: "PII Firewall (Live LLM)",
    badge: "NER + Regex",
    endpoint: "/v1/chat/completions",
    tenant: "e2e-demo",
    hint: "Redacts email, SSN, and person name before reaching llama.cpp.",
    payload: {
      model: "llama-3.2-3b-instruct",
      temperature: 0.3,
      max_tokens: 128,
      messages: [
        {
          role: "user",
          content:
            "Customer Sarah Jenkins (alice@acme.io, SSN 123-45-6789) asked about order ORD-4092 refund.",
        },
      ],
    },
  },
  {
    id: "cache",
    label: "Semantic Cache Hit",
    badge: "L1 / BGE HNSW",
    endpoint: "/v1/chat/completions",
    tenant: "e2e-cache",
    hint: "Run twice at temp=0 (or paraphrase) to observe MISS -> HIT latency drop.",
    payload: {
      model: "llama-3.2-3b-instruct",
      temperature: 0,
      max_tokens: 96,
      messages: [
        {
          role: "user",
          content: "Summarize refund eligibility for order ORD-4092 under policy DOC-17 cleanly.",
        },
      ],
    },
  },
  {
    id: "schema",
    label: "JSON Schema Gate",
    badge: "Strict JSON",
    endpoint: "/v1/chat/completions",
    tenant: "e2e-demo",
    hint: "Forwards response_format schema to llama.cpp and validates output.",
    payload: {
      model: "llama-3.2-3b-instruct",
      temperature: 0,
      max_tokens: 128,
      messages: [
        {
          role: "user",
          content:
            'Return JSON with order_id "ORD-4092", status "delivered", and eligible true.',
        },
      ],
      response_format: {
        type: "json_schema",
        json_schema: {
          schema: {
            type: "object",
            required: ["order_id", "status", "eligible"],
            properties: {
              order_id: { type: "string" },
              status: { type: "string" },
              eligible: { type: "boolean" },
            },
          },
        },
      },
    },
  },
  {
    id: "hitl",
    label: "HITL Suspend (write_refund)",
    badge: "202 Token",
    endpoint: "/v1/tools/execute",
    tenant: "e2e-demo",
    hint: "Suspends WRITE tool call cleanly and issues signed resume_token when dev mode is enabled.",
    payload: {
      tenant_id: "e2e-demo",
      tool_name: "write_refund",
      arguments: {
        order_id: "ORD-4092",
        amount_usd: 149,
        customer_email: "alice@acme.io",
      },
    },
  },
  {
    id: "deny",
    label: "Blocked shell_exec (DENY)",
    badge: "403 Policy",
    endpoint: "/v1/tools/execute",
    tenant: "e2e-demo",
    hint: "Enforces declarative YAML DENY rule before execution.",
    payload: {
      tenant_id: "e2e-demo",
      tool_name: "shell_exec",
      arguments: {
        cmd: "cat /etc/passwd",
      },
    },
  },
];

interface PlaygroundPanelProps {
  isLive: boolean;
  onExecute: (
    endpoint: EndpointChoice,
    payload: unknown,
    tenant: string,
  ) => Promise<PlaygroundResult>;
  onInspectRun: (runId: string) => void;
  onOpenApprovals: () => void;
}

export function PlaygroundPanel({
  isLive,
  onExecute,
  onInspectRun,
  onOpenApprovals,
}: PlaygroundPanelProps) {
  const [selectedPreset, setSelectedPreset] = useState<string>("pii");
  const [endpoint, setEndpoint] = useState<EndpointChoice>(PRESETS[0].endpoint);
  const [tenant, setTenant] = useState<string>(PRESETS[0].tenant);
  const [payloadText, setPayloadText] = useState<string>(
    JSON.stringify(PRESETS[0].payload, null, 2),
  );
  const [busy, setBusy] = useState(false);
  const [parseError, setParseError] = useState<string | null>(null);
  const [result, setResult] = useState<PlaygroundResult | null>(null);
  const [copiedToken, setCopiedToken] = useState(false);

  const selectPreset = (p: PresetScenario) => {
    setSelectedPreset(p.id);
    setEndpoint(p.endpoint);
    setTenant(p.tenant);
    setPayloadText(JSON.stringify(p.payload, null, 2));
    setParseError(null);
  };

  const handleRun = async (e: React.FormEvent) => {
    e.preventDefault();
    setParseError(null);
    let parsed: unknown;
    try {
      parsed = JSON.parse(payloadText);
    } catch (err) {
      setParseError(`Invalid JSON body: ${(err as Error).message}`);
      return;
    }
    setBusy(true);
    try {
      const res = await onExecute(endpoint, parsed, tenant);
      setResult(res);
    } catch (err) {
      setParseError((err as Error).message);
    } finally {
      setBusy(false);
    }
  };

  const activePresetObj = PRESETS.find((p) => p.id === selectedPreset);
  const bodyObj =
    result?.body && typeof result.body === "object"
      ? (result.body as Record<string, unknown>)
      : null;
  const resumeToken = typeof bodyObj?.resume_token === "string" ? bodyObj.resume_token : "";

  return (
    <div className="space-y-4">
      {!isLive && (
        <div className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-amber-500/40 bg-amber-950/20 px-4 py-3 text-xs text-amber-200">
          <div className="flex items-start gap-2.5">
            <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0 text-amber-400" />
            <div>
              <div className="font-semibold text-amber-100">
                Local LLM &amp; Gateway Required for Live Execution
              </div>
              <p className="mt-0.5 text-amber-200/80">
                Currently viewing 24/7 static Vercel fixtures. Start{" "}
                <code className="rounded bg-black/30 px-1 py-0.5">
                  make up &amp;&amp; make models &amp;&amp; make llama &amp;&amp; make gateway
                  CRESTREL_DEV_RETURN_RESUME_TOKEN=true
                </code>{" "}
                locally, then connect{" "}
                <code className="rounded bg-black/30 px-1 py-0.5">http://127.0.0.1:8080</code> or a{" "}
                <code className="rounded bg-black/30 px-1 py-0.5">cloudflared</code> HTTPS URL in the
                header.
              </p>
            </div>
          </div>
        </div>
      )}

      <div className="grid gap-4 lg:grid-cols-12">
        <div className="min-w-0 space-y-3 rounded-xl border border-[#1e2736] bg-[#0f141d] p-4 lg:col-span-6">
          <div className="flex items-center justify-between">
            <div className="flex items-center gap-2 text-sm font-semibold text-slate-100">
              <Terminal className="h-4 w-4 text-cyan-400" />
              E2E Test Request Runner
            </div>
            <span className="font-mono text-[11px] text-slate-400">Presets</span>
          </div>

          <div className="flex flex-wrap gap-1.5">
            {PRESETS.map((p) => (
              <button
                key={p.id}
                type="button"
                onClick={() => selectPreset(p)}
                className={`inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1.5 text-xs transition ${
                  selectedPreset === p.id
                    ? "border-cyan-500/70 bg-cyan-950/30 text-cyan-200"
                    : "border-[#1e2736] bg-[#080b10] text-slate-300 hover:border-slate-600"
                }`}
              >
                <span>{p.label}</span>
                <span className="rounded bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] text-slate-400">
                  {p.badge}
                </span>
              </button>
            ))}
          </div>

          {activePresetObj && (
            <p className="text-xs text-slate-400">{activePresetObj.hint}</p>
          )}

          <form onSubmit={handleRun} className="space-y-3">
            <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
              <div className="sm:col-span-2">
                <label className="mb-1 block text-[11px] text-slate-400">Endpoint</label>
                <select
                  value={endpoint}
                  onChange={(e) => setEndpoint(e.target.value as EndpointChoice)}
                  className="w-full rounded-lg border border-[#1e2736] bg-[#080b10] px-2.5 py-1.5 font-mono text-xs text-slate-200"
                >
                  <option value="/v1/chat/completions">POST /v1/chat/completions</option>
                  <option value="/v1/tools/execute">POST /v1/tools/execute</option>
                </select>
              </div>
              <div>
                <label className="mb-1 block text-[11px] text-slate-400">X-Crestrel-Tenant</label>
                <input
                  value={tenant}
                  onChange={(e) => setTenant(e.target.value)}
                  className="w-full rounded-lg border border-[#1e2736] bg-[#080b10] px-2.5 py-1.5 font-mono text-xs text-slate-200"
                />
              </div>
            </div>

            <div>
              <label className="mb-1 block text-[11px] text-slate-400">Request JSON Payload</label>
              <textarea
                rows={12}
                value={payloadText}
                onChange={(e) => setPayloadText(e.target.value)}
                spellCheck={false}
                className="w-full rounded-lg border border-[#1e2736] bg-[#080b10] p-3 font-mono text-xs text-slate-200 focus:border-cyan-500 focus:outline-none"
              />
            </div>

            {parseError && (
              <div className="rounded-lg border border-rose-500/40 bg-rose-950/30 px-3 py-2 text-xs text-rose-200">
                {parseError}
              </div>
            )}

            <button
              type="submit"
              disabled={!isLive || busy}
              className="flex w-full items-center justify-center gap-2 rounded-lg bg-cyan-600 px-3 py-2 text-xs font-semibold text-white transition hover:bg-cyan-500 disabled:cursor-not-allowed disabled:opacity-45"
            >
              <Play className="h-3.5 w-3.5" />
              {busy
                ? "Executing via Gateway..."
                : isLive
                  ? `Run Request against ${endpoint}`
                  : "Connect Local Gateway First"}
            </button>
          </form>
        </div>

        <div className="min-w-0 space-y-3 rounded-xl border border-[#1e2736] bg-[#0f141d] p-4 lg:col-span-6">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2 text-sm font-semibold text-slate-100">
              <ShieldCheck className="h-4 w-4 text-emerald-400" />
              Gateway Response &amp; Headers
            </div>
            {result && (
              <div className="flex items-center gap-2">
                <span
                  className={`rounded px-2 py-0.5 font-mono text-[11px] font-semibold ${
                    result.status >= 200 && result.status < 300
                      ? result.status === 202
                        ? "bg-orange-500/20 text-orange-300"
                        : "bg-emerald-500/20 text-emerald-300"
                      : "bg-rose-500/20 text-rose-300"
                  }`}
                >
                  HTTP {result.status}
                </span>
                <span className="font-mono text-[11px] text-slate-400">
                  {result.latencyMs.toFixed(1)} ms RTT
                </span>
              </div>
            )}
          </div>

          {!result ? (
            <div className="flex h-[360px] flex-col items-center justify-center rounded-lg border border-dashed border-[#1e2736] bg-[#080b10] p-6 text-center text-xs text-slate-400">
              <Zap className="mb-2 h-5 w-5 text-cyan-500/70" />
              <p className="max-w-sm">
                Pick a test preset on the left and run it against your local{" "}
                <code className="text-slate-200">llama.cpp</code> + Go gateway to inspect PII
                redactions, cache tiers, HITL tokens, and live execution DAGs.
              </p>
            </div>
          ) : (
            <div className="space-y-3">
              <div className="flex flex-wrap gap-1.5 font-mono text-[11px]">
                {result.cache && (
                  <span
                    className={`rounded px-2 py-0.5 ${
                      result.cache.startsWith("HIT")
                        ? "bg-emerald-500/20 text-emerald-300"
                        : "bg-slate-800 text-slate-300"
                    }`}
                  >
                    Cache: {result.cache}
                  </span>
                )}
                {result.piiRedactions && (
                  <span className="rounded bg-amber-500/20 px-2 py-0.5 text-amber-300">
                    PII Redactions: {result.piiRedactions}
                  </span>
                )}
                {result.overheadUs && (
                  <span className="rounded bg-cyan-500/15 px-2 py-0.5 text-cyan-300">
                    Gateway Overhead: {(Number(result.overheadUs) / 1000).toFixed(2)} ms
                  </span>
                )}
                {result.crestrelStatus && (
                  <span className="rounded bg-orange-500/20 px-2 py-0.5 text-orange-300">
                    {result.crestrelStatus}
                  </span>
                )}
              </div>

              <div className="flex flex-wrap items-center gap-2">
                {result.runId && (
                  <button
                    type="button"
                    onClick={() => onInspectRun(result.runId)}
                    className="inline-flex items-center gap-1.5 rounded-lg bg-indigo-600 px-2.5 py-1.5 text-xs font-semibold text-white hover:bg-indigo-500"
                  >
                    Inspect in DAG ({result.runId.slice(0, 8)})
                    <ArrowRight className="h-3.5 w-3.5" />
                  </button>
                )}
                {resumeToken && (
                  <>
                    <button
                      type="button"
                      onClick={() => {
                        void navigator.clipboard.writeText(resumeToken);
                        setCopiedToken(true);
                        setTimeout(() => setCopiedToken(false), 1800);
                      }}
                      className="inline-flex items-center gap-1.5 rounded-lg border border-orange-500/40 bg-orange-950/30 px-2.5 py-1.5 text-xs font-semibold text-orange-200 hover:bg-orange-950/50"
                    >
                      {copiedToken ? (
                        <Check className="h-3.5 w-3.5 text-emerald-400" />
                      ) : (
                        <Copy className="h-3.5 w-3.5" />
                      )}
                      {copiedToken ? "Copied Token" : "Copy Resume Token"}
                    </button>
                    <button
                      type="button"
                      onClick={onOpenApprovals}
                      className="inline-flex items-center gap-1.5 rounded-lg border border-[#1e2736] bg-[#080b10] px-2.5 py-1.5 text-xs text-slate-200 hover:bg-slate-800"
                    >
                      <KeyRound className="h-3.5 w-3.5 text-orange-400" />
                      Open HITL Queue
                    </button>
                  </>
                )}
              </div>

              <pre className="max-h-[340px] max-w-full overflow-auto whitespace-pre-wrap break-words rounded-lg border border-[#1e2736] bg-[#080b10] p-3 font-mono text-[11px] text-slate-200">
                {JSON.stringify(result.body, null, 2)}
              </pre>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
