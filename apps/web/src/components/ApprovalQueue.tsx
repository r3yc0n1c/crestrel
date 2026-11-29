"use client";

import React, { useMemo, useState } from "react";
import { Check, KeyRound, ShieldAlert, X } from "lucide-react";
import type { Approval } from "@/lib/types";

interface ApprovalQueueProps {
  approvals: Approval[];
  isLive: boolean;
  prefilledTokens?: Record<string, string>;
  onResolve: (token: string, decision: "approve" | "reject", approvalId: string) => Promise<void>;
}

export function ApprovalQueue({
  approvals,
  isLive,
  prefilledTokens = {},
  onResolve,
}: ApprovalQueueProps) {
  const [tokenInputs, setTokenInputs] = useState<Record<string, string>>({});
  const [busyId, setBusyId] = useState<string | null>(null);

  const sorted = useMemo(
    () =>
      [...approvals].sort((a, b) => {
        if (a.status === "PENDING" && b.status !== "PENDING") return -1;
        if (a.status !== "PENDING" && b.status === "PENDING") return 1;
        return new Date(b.created_at).getTime() - new Date(a.created_at).getTime();
      }),
    [approvals],
  );

  if (sorted.length === 0) {
    return (
      <div className="rounded-xl border border-[#1e2736] bg-[#0f141d] p-5 text-sm text-slate-400">
        No HITL capability suspensions recorded. Trigger a <code className="text-orange-300">WRITE</code> or{" "}
        <code className="text-rose-300">DELETE</code> tool call in the Live Playground to observe signed resume tokens.
      </div>
    );
  }

  return (
    <div className="space-y-3">
      {sorted.map((ap) => {
        const token =
          tokenInputs[ap.approval_id] ??
          prefilledTokens[ap.approval_id] ??
          ap.demo_resume_token ??
          "";
        const pending = ap.status === "PENDING";
        const hasArgs = ap.tool_args && Object.keys(ap.tool_args).length > 0;
        return (
          <div
            key={ap.approval_id}
            className={`rounded-xl border p-4 ${
              pending ? "border-orange-500/40 bg-[#0f141d]" : "border-[#1e2736] bg-[#0f141d]/80"
            }`}
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <ShieldAlert className="h-4 w-4 text-orange-400" />
                <span className="font-mono text-sm font-semibold text-slate-100">
                  {ap.tool_name}
                </span>
                <span
                  className={`rounded px-2 py-0.5 text-[11px] font-semibold ${
                    pending
                      ? "bg-orange-500/20 text-orange-300"
                      : ap.status === "APPROVED"
                        ? "bg-emerald-500/20 text-emerald-300"
                        : "bg-rose-500/20 text-rose-300"
                  }`}
                >
                  {ap.status}
                </span>
              </div>
              <div className="flex flex-wrap items-center gap-2 font-mono text-[11px] text-slate-400">
                <span>run={ap.run_id.slice(0, 8)}</span>
                <span>· args_sha={ap.tool_args_hash.slice(0, 12)}</span>
                {ap.resolved_by && <span>· by {ap.resolved_by}</span>}
              </div>
            </div>

            {hasArgs && (
              <pre className="mt-2.5 max-h-28 overflow-auto rounded-lg border border-[#1e2736] bg-[#080b10] px-3 py-2 font-mono text-[11px] text-slate-300">
                {JSON.stringify(ap.tool_args, null, 2)}
              </pre>
            )}

            {pending && (
              <div className="mt-3 flex flex-col gap-2 sm:flex-row">
                <div className="relative flex-1">
                  <KeyRound className="pointer-events-none absolute top-2.5 left-2.5 h-3.5 w-3.5 text-slate-500" />
                  <input
                    placeholder={
                      isLive
                        ? "Paste cryptographic HMAC resume_token..."
                        : "Demo signed HMAC token pre-filled"
                    }
                    value={token}
                    onChange={(e) =>
                      setTokenInputs((prev) => ({ ...prev, [ap.approval_id]: e.target.value }))
                    }
                    className="w-full rounded-lg border border-[#1e2736] bg-[#080b10] py-1.5 pr-3 pl-8 font-mono text-xs text-slate-200"
                  />
                </div>
                <div className="flex gap-2">
                  <button
                    disabled={busyId === ap.approval_id || !token}
                    onClick={async () => {
                      setBusyId(ap.approval_id);
                      try {
                        await onResolve(token, "approve", ap.approval_id);
                      } finally {
                        setBusyId(null);
                      }
                    }}
                    className="inline-flex items-center gap-1 rounded-lg bg-emerald-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-emerald-500 disabled:opacity-50"
                  >
                    <Check className="h-3.5 w-3.5" />
                    Approve &amp; Resume
                  </button>
                  <button
                    disabled={busyId === ap.approval_id || !token}
                    onClick={async () => {
                      setBusyId(ap.approval_id);
                      try {
                        await onResolve(token, "reject", ap.approval_id);
                      } finally {
                        setBusyId(null);
                      }
                    }}
                    className="inline-flex items-center gap-1 rounded-lg bg-rose-600/80 px-3 py-1.5 text-xs font-semibold text-white hover:bg-rose-500 disabled:opacity-50"
                  >
                    <X className="h-3.5 w-3.5" />
                    Reject
                  </button>
                </div>
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}
