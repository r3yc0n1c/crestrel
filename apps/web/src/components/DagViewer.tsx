"use client";

import React, { useEffect, useMemo } from "react";
import {
  Background,
  Controls,
  Edge,
  Handle,
  MarkerType,
  Node,
  NodeProps,
  Position,
  ReactFlow,
  useReactFlow,
} from "@xyflow/react";
import {
  AlertTriangle,
  Bot,
  CheckCircle2,
  GitBranch,
  Lock,
  ShieldAlert,
  Sparkles,
  Wrench,
  Zap,
} from "lucide-react";
import type { ExecutionEvent, RunDAG } from "@/lib/types";

interface EventNodeData extends Record<string, unknown> {
  event: ExecutionEvent;
  branchLabel: string;
  isSelected: boolean;
}

const NODE_STYLE: Record<string, { border: string; badge: string; label: string }> = {
  PII_REDACTED: {
    border: "border-amber-500/70 bg-amber-950/25",
    badge: "bg-amber-500/20 text-amber-300",
    label: "PII REDACTED",
  },
  CACHE_HIT: {
    border: "border-emerald-500/70 bg-emerald-950/25",
    badge: "bg-emerald-500/20 text-emerald-300",
    label: "SEMANTIC CACHE HIT",
  },
  LLM_REQUEST: {
    border: "border-sky-500/60 bg-slate-900/90",
    badge: "bg-sky-500/20 text-sky-300",
    label: "LLM REQUEST",
  },
  LLM_RESPONSE: {
    border: "border-cyan-500/70 bg-cyan-950/20",
    badge: "bg-cyan-500/20 text-cyan-300",
    label: "LLM RESPONSE",
  },
  TOOL_EXECUTED: {
    border: "border-indigo-500/70 bg-indigo-950/25",
    badge: "bg-indigo-500/20 text-indigo-300",
    label: "TOOL EXECUTED",
  },
  TOOL_MOCKED: {
    border: "border-fuchsia-500/80 bg-fuchsia-950/30",
    badge: "bg-fuchsia-500/20 text-fuchsia-300",
    label: "TOOL MOCKED (REPLAY)",
  },
  APPROVAL_REQUESTED: {
    border: "border-orange-500/80 bg-orange-950/30",
    badge: "bg-orange-500/20 text-orange-300",
    label: "HITL SUSPENDED",
  },
  APPROVAL_RESOLVED: {
    border: "border-emerald-500/70 bg-emerald-950/20",
    badge: "bg-emerald-500/20 text-emerald-300",
    label: "HITL RESOLVED",
  },
  FALLBACK_TRIGGERED: {
    border: "border-yellow-500/80 bg-yellow-950/25",
    badge: "bg-yellow-500/20 text-yellow-300",
    label: "MODEL FALLBACK",
  },
  POLICY_DENIED: {
    border: "border-rose-500/80 bg-rose-950/30",
    badge: "bg-rose-500/20 text-rose-300",
    label: "POLICY DENIED",
  },
  ERROR: {
    border: "border-rose-500/80 bg-rose-950/35",
    badge: "bg-rose-500/20 text-rose-300",
    label: "FAILED",
  },
};

function iconFor(nodeType: string) {
  switch (nodeType) {
    case "PII_REDACTED":
      return <ShieldAlert className="h-3.5 w-3.5 text-amber-400" />;
    case "CACHE_HIT":
      return <Zap className="h-3.5 w-3.5 text-emerald-400" />;
    case "TOOL_MOCKED":
      return <GitBranch className="h-3.5 w-3.5 text-fuchsia-400" />;
    case "TOOL_EXECUTED":
      return <Wrench className="h-3.5 w-3.5 text-indigo-400" />;
    case "APPROVAL_REQUESTED":
      return <Lock className="h-3.5 w-3.5 text-orange-400" />;
    case "APPROVAL_RESOLVED":
      return <CheckCircle2 className="h-3.5 w-3.5 text-emerald-400" />;
    case "FALLBACK_TRIGGERED":
      return <Sparkles className="h-3.5 w-3.5 text-yellow-400" />;
    case "ERROR":
    case "POLICY_DENIED":
      return <AlertTriangle className="h-3.5 w-3.5 text-rose-400" />;
    default:
      return <Bot className="h-3.5 w-3.5 text-cyan-400" />;
  }
}

function DagEventNode({ data }: NodeProps<Node<EventNodeData>>) {
  const { event, branchLabel, isSelected } = data;
  const st = NODE_STYLE[event.node_type] || NODE_STYLE.LLM_REQUEST;
  const rawDetail =
    typeof event.payload?.tool_name === "string"
      ? `${event.payload.tool_name}${event.payload.arg_drift ? " · DRIFT" : ""}`
      : typeof event.payload?.tier === "string"
        ? `tier: ${event.payload.tier}`
        : typeof event.payload?.model === "string"
          ? event.payload.model
          : "";
  const detail = rawDetail.includes("/") ? rawDetail.split("/").pop() || rawDetail : rawDetail;

  return (
    <div
      className={`w-64 overflow-hidden rounded-lg border px-3 py-2.5 shadow-lg transition-all ${st.border} ${
        isSelected ? "ring-2 ring-cyan-400 ring-offset-2 ring-offset-[#080b10]" : "hover:brightness-110"
      }`}
    >
      <Handle type="target" position={Position.Top} className="!h-2 !w-2 !bg-slate-400" />
      <div className="flex items-center justify-between gap-2">
        <span className={`inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10px] font-semibold tracking-wide ${st.badge}`}>
          {iconFor(event.node_type)}
          {st.label}
        </span>
        <span className="font-mono text-[10px] text-slate-400">
          #{event.seq_no} · {branchLabel}
        </span>
      </div>

      <div className="mt-1.5 truncate font-mono text-xs text-slate-200">
        {detail || event.prompt_hash.slice(0, 12) || event.event_id.slice(0, 8)}
      </div>

      <div className="mt-1.5 flex items-center justify-between text-[11px] text-slate-400">
        <span>{event.latency_ms > 0 ? `${event.latency_ms.toFixed(1)} ms` : "0.0 ms"}</span>
        <span>
          {event.tokens_in + event.tokens_out > 0
            ? `${event.tokens_in}/${event.tokens_out} tok`
            : event.redaction_audit?.length > 0
              ? `${event.redaction_audit.length} redacted`
              : "audit"}
        </span>
      </div>
      <Handle type="source" position={Position.Bottom} className="!h-2 !w-2 !bg-slate-400" />
    </div>
  );
}

const nodeTypes = { dagEvent: DagEventNode };

interface DagViewerProps {
  primaryDag: RunDAG | null;
  forkDag: RunDAG | null;
  selectedEventId: string | null;
  onSelectEvent: (ev: ExecutionEvent) => void;
}

function FitViewSync({ watchKey }: { watchKey: string }) {
  const { fitView } = useReactFlow();
  useEffect(() => {
    const t = setTimeout(() => {
      void fitView({ padding: 0.25, duration: 220 });
    }, 40);
    return () => clearTimeout(t);
  }, [watchKey, fitView]);
  return null;
}

export function DagViewer({
  primaryDag,
  forkDag,
  selectedEventId,
  onSelectEvent,
}: DagViewerProps) {
  const watchKey = `${primaryDag?.run.run_id ?? ""}:${forkDag?.run.run_id ?? ""}:${primaryDag?.events.length ?? 0}:${forkDag?.events.length ?? 0}`;

  const { nodes, edges } = useMemo(() => {
    if (!primaryDag) {
      return { nodes: [] as Node<EventNodeData>[], edges: [] as Edge[] };
    }
    const builtNodes: Node<EventNodeData>[] = [];
    const builtEdges: Edge[] = [];

    primaryDag.events.forEach((ev, idx) => {
      builtNodes.push({
        id: ev.event_id,
        type: "dagEvent",
        position: { x: 60, y: idx * 125 + 20 },
        data: {
          event: ev,
          branchLabel: "main",
          isSelected: selectedEventId === ev.event_id,
        },
      });
      if (idx > 0) {
        const prev = primaryDag.events[idx - 1];
        builtEdges.push({
          id: `e-${prev.event_id}-${ev.event_id}`,
          source: prev.event_id,
          target: ev.event_id,
          markerEnd: { type: MarkerType.ArrowClosed, color: "#475569" },
          style: { stroke: "#475569", strokeWidth: 2 },
        });
      }
    });

    if (forkDag) {
      const forkStep = forkDag.run.fork_step_seq || 1;
      const divergedEvents = forkDag.events.filter((ev) => ev.seq_no >= forkStep);
      const anchorIdx = Math.max(0, forkStep - 2);
      const anchorEvent = primaryDag.events[anchorIdx] || primaryDag.events[0];

      divergedEvents.forEach((ev, idx) => {
        const yBase = (forkStep - 1 + idx) * 125 + 20;
        builtNodes.push({
          id: ev.event_id,
          type: "dagEvent",
          position: { x: 400, y: yBase },
          data: {
            event: ev,
            branchLabel: "fork",
            isSelected: selectedEventId === ev.event_id,
          },
        });
        if (idx === 0 && anchorEvent) {
          builtEdges.push({
            id: `fork-branch-${anchorEvent.event_id}-${ev.event_id}`,
            source: anchorEvent.event_id,
            target: ev.event_id,
            animated: true,
            label: `fork @ step ${forkStep}`,
            labelStyle: { fill: "#e879f9", fontSize: 11, fontWeight: 600 },
            labelBgStyle: { fill: "#1e1b2e" },
            markerEnd: { type: MarkerType.ArrowClosed, color: "#d946ef" },
            style: { stroke: "#d946ef", strokeWidth: 2, strokeDasharray: "5 3" },
          });
        } else if (idx > 0) {
          const prev = divergedEvents[idx - 1];
          builtEdges.push({
            id: `fe-${prev.event_id}-${ev.event_id}`,
            source: prev.event_id,
            target: ev.event_id,
            markerEnd: { type: MarkerType.ArrowClosed, color: "#d946ef" },
            style: { stroke: "#a855f7", strokeWidth: 2 },
          });
        }
      });
    }

    return { nodes: builtNodes, edges: builtEdges };
  }, [primaryDag, forkDag, selectedEventId]);

  return (
    <div className="relative h-[580px] w-full overflow-hidden rounded-xl border border-[#1e2736] bg-[#080b10]">
      <div className="pointer-events-none absolute top-2.5 left-2.5 z-10 flex flex-wrap gap-1.5 text-[10px]">
        <span className="rounded border border-amber-500/40 bg-amber-950/70 px-1.5 py-0.5 text-amber-300">PII</span>
        <span className="rounded border border-emerald-500/40 bg-emerald-950/70 px-1.5 py-0.5 text-emerald-300">Cache</span>
        <span className="rounded border border-indigo-500/40 bg-indigo-950/70 px-1.5 py-0.5 text-indigo-300">Tool</span>
        <span className="rounded border border-orange-500/40 bg-orange-950/70 px-1.5 py-0.5 text-orange-300">HITL</span>
        <span className="rounded border border-fuchsia-500/40 bg-fuchsia-950/70 px-1.5 py-0.5 text-fuchsia-300">Fork Mock</span>
        <span className="rounded border border-rose-500/40 bg-rose-950/70 px-1.5 py-0.5 text-rose-300">Deny/Err</span>
      </div>
      <ReactFlow
        nodes={nodes}
        edges={edges}
        nodeTypes={nodeTypes}
        onNodeClick={(_, node) => {
          const data = node.data as EventNodeData;
          if (data?.event) {
            onSelectEvent(data.event);
          }
        }}
        fitView
        fitViewOptions={{ padding: 0.25 }}
      >
        <FitViewSync watchKey={watchKey} />
        <Background color="#1a2232" gap={20} />
        <Controls />
      </ReactFlow>
    </div>
  );
}
