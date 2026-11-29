"use client";

import React, { useCallback, useEffect, useMemo, useState } from "react";
import {
  Activity,
  GitBranch,
  Globe,
  Lock,
  RefreshCw,
  Shield,
  Terminal,
} from "lucide-react";
import { ApprovalQueue } from "@/components/ApprovalQueue";
import { DagViewer } from "@/components/DagViewer";
import { TelemetryPanel } from "@/components/TelemetryPanel";
import { TimeTravelDrawer } from "@/components/TimeTravelDrawer";
import {
  buildSimulatedFork,
  CrestrelClient,
  FixtureBundle,
  getSavedGatewayURL,
  loadStaticBundle,
  saveGatewayURL,
} from "@/lib/client";
import type {
  Approval,
  ExecutionEvent,
  ForkRequest,
  MetricsSummary,
  Run,
  RunDAG,
} from "@/lib/types";

export default function HomePage() {
  const [bundle, setBundle] = useState<FixtureBundle | null>(null);
  const [gatewayInput, setGatewayInput] = useState("");
  const [activeGateway, setActiveGateway] = useState("");
  const [runs, setRuns] = useState<Run[]>([]);
  const [selectedRunId, setSelectedRunId] = useState<string>("");
  const [primaryDag, setPrimaryDag] = useState<RunDAG | null>(null);
  const [forkDag, setForkDag] = useState<RunDAG | null>(null);
  const [selectedEvent, setSelectedEvent] = useState<ExecutionEvent | null>(null);
  const [approvals, setApprovals] = useState<Approval[]>([]);
  const [metrics, setMetrics] = useState<MetricsSummary | null>(null);
  const [activeTab, setActiveTab] = useState<"dag" | "approvals" | "telemetry">("dag");
  const [isForking, setIsForking] = useState(false);
  const [statusMsg, setStatusMsg] = useState("Static 24/7 Fixture Mode");
  const [errorMsg, setErrorMsg] = useState<string | null>(null);

  const client = useMemo(() => new CrestrelClient(activeGateway), [activeGateway]);

  const loadData = useCallback(async (gwUrl: string) => {
    setErrorMsg(null);
    const staticData = await loadStaticBundle();
    setBundle(staticData);

    if (!gwUrl) {
      setRuns(staticData.runs);
      setApprovals(staticData.approvals);
      setMetrics(staticData.metrics);
      const firstId = staticData.runs[0]?.run_id || "";
      setSelectedRunId(firstId);
      const dag = staticData.dags[firstId] || null;
      setPrimaryDag(dag);
      const matchingFork = staticData.runs.find((r) => r.forked_from_run_id === firstId);
      setForkDag(matchingFork ? staticData.dags[matchingFork.run_id] || null : null);
      setSelectedEvent(dag?.events[0] || null);
      setStatusMsg("Static 24/7 Fixture Mode");
      return;
    }

    const live = new CrestrelClient(gwUrl);
    try {
      const hz = await live.healthz();
      const [liveRuns, liveApprovals, liveMetrics] = await Promise.all([
        live.listRuns(),
        live.listApprovals(),
        live.getMetrics(),
      ]);
      setRuns(liveRuns);
      setApprovals(liveApprovals);
      setMetrics(liveMetrics);
      const firstId = liveRuns[0]?.run_id || "";
      setSelectedRunId(firstId);
      if (firstId) {
        const dag = await live.getRunDAG(firstId);
        setPrimaryDag(dag);
        setSelectedEvent(dag.events[0] || null);
      } else {
        setPrimaryDag(null);
        setSelectedEvent(null);
      }
      setForkDag(null);
      setStatusMsg(`Live Gateway (${hz.ner_onnx ? "ONNX NER" : "Regex"} · PG:${hz.postgres ? "OK" : "ERR"})`);
    } catch (err) {
      setErrorMsg(`Gateway unreachable at ${gwUrl}: ${(err as Error).message}`);
      setStatusMsg("Fallback to Static Fixtures");
      setRuns(staticData.runs);
      setApprovals(staticData.approvals);
      setMetrics(staticData.metrics);
    }
  }, []);

  useEffect(() => {
    const saved = getSavedGatewayURL();
    setGatewayInput(saved);
    setActiveGateway(saved);
    void loadData(saved);
  }, [loadData]);

  const handleSelectRun = async (run: Run) => {
    setSelectedRunId(run.run_id);
    setErrorMsg(null);
    if (!client.isLive && bundle) {
      const dag = bundle.dags[run.run_id] || null;
      setPrimaryDag(dag);
      const childFork = runs.find((r) => r.forked_from_run_id === run.run_id);
      setForkDag(childFork ? bundle.dags[childFork.run_id] || null : null);
      setSelectedEvent(dag?.events[0] || null);
      return;
    }
    try {
      const dag = await client.getRunDAG(run.run_id);
      setPrimaryDag(dag);
      const childFork = runs.find((r) => r.forked_from_run_id === run.run_id);
      if (childFork) {
        try {
          const fDag = await client.getRunDAG(childFork.run_id);
          setForkDag(fDag);
        } catch {
          setForkDag(null);
        }
      } else {
        setForkDag(null);
      }
      setSelectedEvent(dag.events[0] || null);
    } catch (err) {
      setErrorMsg((err as Error).message);
    }
  };

  const handleFork = async (req: ForkRequest) => {
    if (!primaryDag) return;
    setIsForking(true);
    setErrorMsg(null);
    try {
      if (client.isLive) {
        const res = await client.forkRun(primaryDag.run.run_id, req);
        setForkDag(res.dag);
        setRuns((prev) => [res.forked_run, ...prev]);
        setSelectedEvent(res.dag.events.at(-1) || null);
      } else {
        const sim = buildSimulatedFork(primaryDag, req);
        if (bundle) {
          bundle.dags[sim.run.run_id] = sim;
        }
        setForkDag(sim);
        setRuns((prev) => [sim.run, ...prev]);
        setSelectedEvent(sim.events.at(-1) || null);
      }
    } catch (err) {
      setErrorMsg((err as Error).message);
    } finally {
      setIsForking(false);
    }
  };

  const handleResolveApproval = async (
    token: string,
    decision: "approve" | "reject",
    approvalId: string,
  ) => {
    setErrorMsg(null);
    if (!client.isLive) {
      setApprovals((prev) =>
        prev.map((a) =>
          a.approval_id === approvalId
            ? { ...a, status: decision === "approve" ? "APPROVED" : "REJECTED" }
            : a,
        ),
      );
      return;
    }
    try {
      const res = await client.resolveApproval(token, decision);
      setApprovals((prev) =>
        prev.map((a) => (a.approval_id === res.approval.approval_id ? res.approval : a)),
      );
    } catch (err) {
      setErrorMsg((err as Error).message);
    }
  };

  return (
    <div className="min-h-screen bg-[#080b10] text-slate-100">
      <header className="border-b border-[#1e2736] bg-[#0b0f17]/90 px-4 py-3 backdrop-blur">
        <div className="mx-auto flex max-w-7xl flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-3">
            <div className="flex h-9 w-9 items-center justify-center rounded-lg border border-cyan-500/40 bg-cyan-500/10 text-cyan-400">
              <Shield className="h-5 w-5" />
            </div>
            <div>
              <div className="flex items-center gap-2">
                <h1 className="text-base font-bold tracking-tight">Crestrel</h1>
                <span className="rounded bg-cyan-500/15 px-2 py-0.5 font-mono text-[10px] font-semibold text-cyan-300">
                  ZERO-TRUST AI RUNTIME
                </span>
              </div>
              <p className="text-xs text-slate-400">{statusMsg}</p>
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <div className="flex items-center rounded-lg border border-[#1e2736] bg-[#080b10] px-2.5 py-1">
              <Globe className="mr-2 h-3.5 w-3.5 text-slate-400" />
              <input
                value={gatewayInput}
                onChange={(e) => setGatewayInput(e.target.value)}
                placeholder="Static fixtures (or http://localhost:8080 / trycloudflare.com)"
                className="w-64 bg-transparent font-mono text-xs text-slate-200 placeholder:text-slate-600 focus:outline-none sm:w-80"
              />
            </div>
            <button
              onClick={() => {
                saveGatewayURL(gatewayInput);
                const clean = gatewayInput.trim().replace(/\/+$/, "");
                setActiveGateway(clean);
                void loadData(clean);
              }}
              className="rounded-lg bg-cyan-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-cyan-500"
            >
              Connect
            </button>
            <button
              onClick={() => {
                setGatewayInput("");
                saveGatewayURL("");
                setActiveGateway("");
                void loadData("");
              }}
              className="rounded-lg border border-[#1e2736] px-2.5 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
            >
              Static Demo
            </button>
            <button
              onClick={() => void loadData(activeGateway)}
              title="Refresh"
              className="rounded-lg border border-[#1e2736] p-1.5 text-slate-300 hover:bg-slate-800"
            >
              <RefreshCw className="h-3.5 w-3.5" />
            </button>
          </div>
        </div>
      </header>

      <main className="mx-auto max-w-7xl space-y-5 px-4 py-5">
        {errorMsg && (
          <div className="rounded-lg border border-rose-500/40 bg-rose-950/30 px-4 py-2 text-xs text-rose-200">
            {errorMsg}
          </div>
        )}

        {metrics && (
          <div className="grid grid-cols-2 gap-3 sm:grid-cols-5">
            <MetricTile label="Audited Runs" value={String(metrics.total_runs)} />
            <MetricTile label="DAG Events" value={String(metrics.total_events)} />
            <MetricTile label="Pending HITL" value={String(metrics.pending_approvals)} accent="text-orange-300" />
            <MetricTile label="Semantic Cache Hits" value={String(metrics.cache_hits)} accent="text-emerald-300" />
            <MetricTile label="Avg LLM Latency" value={`${metrics.avg_latency_ms.toFixed(1)} ms`} accent="text-cyan-300" />
          </div>
        )}

        <div className="flex gap-2 border-b border-[#1e2736] pb-2">
          <TabButton active={activeTab === "dag"} onClick={() => setActiveTab("dag")} icon={<GitBranch className="h-3.5 w-3.5" />} label="Execution DAG & Time-Travel" />
          <TabButton active={activeTab === "approvals"} onClick={() => setActiveTab("approvals")} icon={<Lock className="h-3.5 w-3.5" />} label={`HITL Approvals (${approvals.filter((a) => a.status === "PENDING").length})`} />
          <TabButton active={activeTab === "telemetry"} onClick={() => setActiveTab("telemetry")} icon={<Activity className="h-3.5 w-3.5" />} label="CI Evals & k6 Benchmarks" />
        </div>

        {activeTab === "dag" && (
          <div className="grid gap-4 lg:grid-cols-12">
            <div className="space-y-2 lg:col-span-3">
              <div className="flex items-center gap-1.5 text-xs font-semibold text-slate-300">
                <Terminal className="h-3.5 w-3.5 text-cyan-400" />
                Recent Execution Runs
              </div>
              <div className="max-h-[550px] space-y-2 overflow-auto pr-1">
                {runs.map((r) => (
                  <button
                    key={r.run_id}
                    onClick={() => void handleSelectRun(r)}
                    className={`w-full rounded-xl border p-3 text-left transition ${
                      selectedRunId === r.run_id
                        ? "border-cyan-500/70 bg-cyan-950/20"
                        : "border-[#1e2736] bg-[#0f141d] hover:border-slate-600"
                    }`}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono text-xs font-semibold text-slate-200">
                        {r.run_id.slice(0, 12)}
                      </span>
                      <span
                        className={`rounded px-1.5 py-0.5 text-[10px] font-semibold ${
                          r.status === "COMPLETED"
                            ? "bg-emerald-500/20 text-emerald-300"
                            : r.status === "AWAITING_APPROVAL"
                              ? "bg-orange-500/20 text-orange-300"
                              : r.status === "FAILED"
                                ? "bg-rose-500/20 text-rose-300"
                                : "bg-sky-500/20 text-sky-300"
                        }`}
                      >
                        {r.status}
                      </span>
                    </div>
                    <div className="mt-1 flex items-center justify-between text-[11px] text-slate-400">
                      <span>{r.model}</span>
                      <span className="uppercase">{r.protocol}</span>
                    </div>
                    {r.forked_from_run_id && (
                      <div className="mt-1 font-mono text-[10px] text-fuchsia-300">
                        forked from {r.forked_from_run_id.slice(0, 8)} @ step {r.fork_step_seq}
                      </div>
                    )}
                  </button>
                ))}
              </div>
            </div>

            <div className="lg:col-span-5">
              <DagViewer
                primaryDag={primaryDag}
                forkDag={forkDag}
                selectedEventId={selectedEvent?.event_id || null}
                onSelectEvent={setSelectedEvent}
              />
            </div>

            <div className="lg:col-span-4">
              <TimeTravelDrawer
                dag={primaryDag}
                selectedEvent={selectedEvent}
                onFork={handleFork}
                isForking={isForking}
              />
            </div>
          </div>
        )}

        {activeTab === "approvals" && (
          <ApprovalQueue
            approvals={approvals}
            isLive={client.isLive}
            onResolve={handleResolveApproval}
          />
        )}

        {activeTab === "telemetry" && bundle && (
          <TelemetryPanel evalReport={bundle.evalReport} benchmark={bundle.benchmark} />
        )}
      </main>
    </div>
  );
}

function MetricTile({ label, value, accent = "text-slate-100" }: { label: string; value: string; accent?: string }) {
  return (
    <div className="rounded-xl border border-[#1e2736] bg-[#0f141d] px-4 py-3">
      <div className="text-[11px] text-slate-400">{label}</div>
      <div className={`mt-1 font-mono text-xl font-bold ${accent}`}>{value}</div>
    </div>
  );
}

function TabButton({
  active,
  onClick,
  icon,
  label,
}: {
  active: boolean;
  onClick: () => void;
  icon: React.ReactNode;
  label: string;
}) {
  return (
    <button
      onClick={onClick}
      className={`inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-semibold transition ${
        active
          ? "bg-slate-800 text-cyan-300"
          : "text-slate-400 hover:bg-slate-900 hover:text-slate-200"
      }`}
    >
      {icon}
      {label}
    </button>
  );
}
