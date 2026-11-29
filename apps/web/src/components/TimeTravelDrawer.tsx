"use client";

import React, { useEffect, useState } from "react";
import { Check, Copy, GitFork, Play, ShieldCheck } from "lucide-react";
import type { ExecutionEvent, ForkRequest, RunDAG } from "@/lib/types";

interface TimeTravelDrawerProps {
  dag: RunDAG | null;
  selectedEvent: ExecutionEvent | null;
  onFork: (req: ForkRequest) => Promise<void>;
  isForking: boolean;
}

export function TimeTravelDrawer({
  dag,
  selectedEvent,
  onFork,
  isForking,
}: TimeTravelDrawerProps) {
  const [systemPrompt, setSystemPrompt] = useState(
    "Enforce strict groundedness using only recorded tool observations.",
  );
  const [model, setModel] = useState("llama-3.2-3b-instruct");
  const [temperature, setTemperature] = useState("0");
  const [mode, setMode] = useState<"deterministic" | "side_effects_mocked">("deterministic");
  const [copiedPayload, setCopiedPayload] = useState(false);

  useEffect(() => {
    if (dag?.run.model) {
      setModel(dag.run.model);
    }
  }, [dag?.run.run_id, dag?.run.model]);

  if (!dag || !selectedEvent) {
    return (
      <div className="rounded-xl border border-[#1e2736] bg-[#0f141d] p-5 text-sm text-slate-400">
        Select any node in the execution DAG to inspect redactions, hashes, payloads, or fork a deterministic time-travel replay.
      </div>
    );
  }

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    await onFork({
      step_seq: selectedEvent.seq_no,
      system_prompt: systemPrompt.trim() || undefined,
      model: model.trim() || undefined,
      temperature: Number(temperature),
      mode,
    });
  };

  return (
    <div className="space-y-4 rounded-xl border border-[#1e2736] bg-[#0f141d] p-4">
      <div className="flex items-center justify-between border-b border-[#1e2736] pb-3">
        <div>
          <div className="font-mono text-xs text-cyan-400">
            STEP #{selectedEvent.seq_no} · {selectedEvent.node_type}
          </div>
          <div className="mt-0.5 font-mono text-[11px] text-slate-400">
            event={selectedEvent.event_id}
          </div>
        </div>
        {selectedEvent.fork_source_event_id && (
          <span className="inline-flex items-center gap-1 rounded-full bg-fuchsia-500/15 px-2.5 py-0.5 text-[11px] font-medium text-fuchsia-300">
            <GitFork className="h-3 w-3" />
            Forked Branch
          </span>
        )}
      </div>

      {selectedEvent.redaction_audit && selectedEvent.redaction_audit.length > 0 && (
        <div className="rounded-lg border border-amber-500/40 bg-amber-950/20 p-3">
          <div className="flex items-center gap-1.5 text-xs font-semibold text-amber-300">
            <ShieldCheck className="h-4 w-4" />
            PII Firewall Redaction Audit ({selectedEvent.redaction_audit.length} spans)
          </div>
          <div className="mt-2 flex flex-wrap gap-1.5">
            {selectedEvent.redaction_audit.map((f, i) => (
              <span
                key={`${f.hash}-${i}`}
                className="rounded border border-amber-500/30 bg-amber-950/40 px-2 py-0.5 font-mono text-[11px] text-amber-200"
              >
                {f.type} ({f.tier}) · sha:{f.hash.slice(0, 8)}
              </span>
            ))}
          </div>
        </div>
      )}

      <div>
        <div className="mb-1 flex items-center justify-between">
          <span className="text-xs font-medium text-slate-300">Immutable Event Payload</span>
          <div className="flex items-center gap-2">
            {selectedEvent.node_type === "TOOL_MOCKED" && (
              <span
                className={`rounded px-1.5 py-0.5 font-mono text-[10px] font-semibold ${
                  selectedEvent.payload?.arg_drift
                    ? "bg-amber-500/20 text-amber-300"
                    : "bg-fuchsia-500/20 text-fuchsia-300"
                }`}
              >
                {selectedEvent.payload?.arg_drift ? "MOCKED · ARG DRIFT" : "MOCKED EXACT"}
              </span>
            )}
            <button
              type="button"
              onClick={() => {
                void navigator.clipboard.writeText(JSON.stringify(selectedEvent.payload, null, 2));
                setCopiedPayload(true);
                setTimeout(() => setCopiedPayload(false), 1500);
              }}
              className="inline-flex items-center gap-1 rounded border border-[#1e2736] bg-[#080b10] px-1.5 py-0.5 text-[10px] text-slate-300 hover:bg-slate-800"
            >
              {copiedPayload ? <Check className="h-3 w-3 text-emerald-400" /> : <Copy className="h-3 w-3" />}
              {copiedPayload ? "Copied" : "Copy"}
            </button>
          </div>
        </div>
        <pre className="max-h-52 max-w-full overflow-auto whitespace-pre-wrap break-words rounded-lg border border-[#1e2736] bg-[#080b10] p-3 font-mono text-[11px] text-slate-300">
          {JSON.stringify(selectedEvent.payload, null, 2)}
        </pre>
      </div>

      <form onSubmit={handleSubmit} className="space-y-3 border-t border-[#1e2736] pt-3">
        <div className="flex items-center gap-2 text-xs font-semibold text-fuchsia-300">
          <GitFork className="h-4 w-4" />
          Time-Travel Fork &amp; Replay from Step #{selectedEvent.seq_no}
        </div>

        <div>
          <label className="mb-1 block text-[11px] text-slate-400">Override System Prompt</label>
          <textarea
            rows={2}
            value={systemPrompt}
            onChange={(e) => setSystemPrompt(e.target.value)}
            className="w-full rounded-lg border border-[#1e2736] bg-[#080b10] px-2.5 py-1.5 font-mono text-xs text-slate-200 focus:border-cyan-500 focus:outline-none"
          />
        </div>

        <div className="grid grid-cols-3 gap-2">
          <div>
            <label className="mb-1 block text-[11px] text-slate-400">Model</label>
            <input
              value={model}
              onChange={(e) => setModel(e.target.value)}
              className="w-full rounded-lg border border-[#1e2736] bg-[#080b10] px-2 py-1.5 font-mono text-xs text-slate-200"
            />
          </div>
          <div>
            <label className="mb-1 block text-[11px] text-slate-400">Temp</label>
            <input
              value={temperature}
              onChange={(e) => setTemperature(e.target.value)}
              className="w-full rounded-lg border border-[#1e2736] bg-[#080b10] px-2 py-1.5 font-mono text-xs text-slate-200"
            />
          </div>
          <div>
            <label className="mb-1 block text-[11px] text-slate-400">Tool Mock Mode</label>
            <select
              value={mode}
              onChange={(e) => setMode(e.target.value as "deterministic" | "side_effects_mocked")}
              className="w-full rounded-lg border border-[#1e2736] bg-[#080b10] px-2 py-1.5 text-xs text-slate-200"
            >
              <option value="deterministic">Mock All Recorded</option>
              <option value="side_effects_mocked">Mock WRITE/DELETE</option>
            </select>
          </div>
        </div>

        <button
          type="submit"
          disabled={isForking}
          className="flex w-full items-center justify-center gap-2 rounded-lg bg-fuchsia-600 px-3 py-2 text-xs font-semibold text-white transition hover:bg-fuchsia-500 disabled:opacity-50"
        >
          <Play className="h-3.5 w-3.5" />
          {isForking ? "Replaying Branch..." : `Fork & Replay Deterministically from Step #${selectedEvent.seq_no}`}
        </button>
      </form>
    </div>
  );
}
