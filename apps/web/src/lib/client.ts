import type {
  Approval,
  BenchmarkSummary,
  EvalReport,
  ExecutionEvent,
  ForkRequest,
  MetricsSummary,
  Run,
  RunDAG,
} from "./types";

export interface FixtureBundle {
  runs: Run[];
  dags: Record<string, RunDAG>;
  approvals: Approval[];
  metrics: MetricsSummary;
  evalReport: EvalReport;
  benchmark: BenchmarkSummary;
}

export type EndpointMode = "static" | "live";

const STORAGE_KEY = "crestrel_gateway_url";

export function getSavedGatewayURL(): string {
  if (typeof window === "undefined") {
    return process.env.NEXT_PUBLIC_CRESTREL_API_URL || "";
  }
  return (
    window.localStorage.getItem(STORAGE_KEY) ||
    process.env.NEXT_PUBLIC_CRESTREL_API_URL ||
    ""
  );
}

export function saveGatewayURL(url: string): void {
  if (typeof window !== "undefined") {
    if (url.trim()) {
      window.localStorage.setItem(STORAGE_KEY, url.trim().replace(/\/+$/, ""));
    } else {
      window.localStorage.removeItem(STORAGE_KEY);
    }
  }
}

export async function loadStaticBundle(): Promise<FixtureBundle> {
  const res = await fetch("/fixtures/bundle.json", { cache: "no-store" });
  if (!res.ok) {
    throw new Error(`Failed to load static fixtures (${res.status})`);
  }
  return res.json();
}

export class CrestrelClient {
  constructor(private readonly baseUrl: string) {}

  get isLive(): boolean {
    return Boolean(this.baseUrl);
  }

  private async req<T>(path: string, init?: RequestInit): Promise<T> {
    const res = await fetch(`${this.baseUrl}${path}`, {
      ...init,
      headers: {
        "Content-Type": "application/json",
        ...(init?.headers || {}),
      },
    });
    if (!res.ok) {
      const txt = await res.text();
      throw new Error(`${res.status}: ${txt}`);
    }
    return res.json();
  }

  async healthz(): Promise<{ status: string; postgres: boolean; ner_onnx: boolean }> {
    return this.req("/healthz");
  }

  async listRuns(): Promise<Run[]> {
    const data = await this.req<{ runs: Run[] }>("/v1/runs?limit=50");
    return data.runs || [];
  }

  async getRunDAG(runID: string): Promise<RunDAG> {
    return this.req(`/v1/runs/${encodeURIComponent(runID)}/dag`);
  }

  async forkRun(runID: string, payload: ForkRequest): Promise<{ forked_run: Run; dag: RunDAG }> {
    return this.req(`/v1/runs/${encodeURIComponent(runID)}/fork`, {
      method: "POST",
      body: JSON.stringify(payload),
    });
  }

  async listApprovals(): Promise<Approval[]> {
    const data = await this.req<{ approvals: Approval[] }>("/v1/approvals");
    return data.approvals || [];
  }

  async resolveApproval(
    token: string,
    decision: "approve" | "reject",
    resolvedBy = "dashboard-operator",
  ): Promise<{ approval: Approval }> {
    return this.req(`/v1/approvals/${encodeURIComponent(token)}/resolve`, {
      method: "POST",
      body: JSON.stringify({ decision, resolved_by: resolvedBy }),
    });
  }

  async getMetrics(): Promise<MetricsSummary> {
    return this.req("/v1/metrics/summary");
  }
}

export function buildSimulatedFork(sourceDag: RunDAG, req: ForkRequest): RunDAG {
  const newRunId = `fork-${Date.now().toString(36)}`;
  const stepSeq = Math.max(1, Math.min(req.step_seq, sourceDag.events.length));
  const prefix = sourceDag.events.slice(0, Math.max(0, stepSeq - 1)).map((ev, idx) => ({
    ...ev,
    event_id: `${newRunId}-ev-${idx + 1}`,
    run_id: newRunId,
    fork_source_event_id: ev.event_id,
    latency_ms: 0,
  }));

  const mockedToolNodes: ExecutionEvent[] = sourceDag.events
    .filter((ev) => ev.node_type === "TOOL_EXECUTED" || ev.node_type === "TOOL_MOCKED")
    .slice(0, 1)
    .map((ev, idx) => ({
      ...ev,
      event_id: `${newRunId}-mock-${idx + 1}`,
      run_id: newRunId,
      seq_no: prefix.length + 2 + idx,
      node_type: "TOOL_MOCKED",
      fork_source_event_id: ev.event_id,
      payload: {
        ...ev.payload,
        mocked: true,
        source_event_id: ev.event_id,
        arg_drift: false,
      },
      latency_ms: 0.4,
    }));

  const forkReqEv: ExecutionEvent = {
    event_id: `${newRunId}-req`,
    run_id: newRunId,
    seq_no: prefix.length + 1,
    parent_event_id: prefix.at(-1)?.event_id || null,
    node_type: "LLM_REQUEST",
    prompt_hash: "sim-fork-hash",
    canonical_hash: "",
    payload: {
      model: req.model || sourceDag.run.model,
      system_prompt: req.system_prompt || "(inherited)",
      temperature: req.temperature ?? 0,
      replay_mode: req.mode || "deterministic",
    },
    redaction_audit: [],
    latency_ms: 0,
    tokens_in: 0,
    tokens_out: 0,
    cost_micros: 0,
    created_at: new Date().toISOString(),
  };

  const finalEv: ExecutionEvent = {
    event_id: `${newRunId}-resp`,
    run_id: newRunId,
    seq_no: prefix.length + mockedToolNodes.length + 2,
    parent_event_id: mockedToolNodes.at(-1)?.event_id || forkReqEv.event_id,
    node_type: "LLM_RESPONSE",
    prompt_hash: "sim-fork-hash",
    canonical_hash: "",
    payload: {
      model: req.model || sourceDag.run.model,
      content: `Deterministic replay from Step ${stepSeq} succeeded with mocked external side effects.`,
      stop_reason: "stop",
    },
    redaction_audit: [],
    latency_ms: 18.4,
    tokens_in: 42,
    tokens_out: 24,
    cost_micros: 21,
    created_at: new Date().toISOString(),
  };

  const forkedRun: Run = {
    run_id: newRunId,
    tenant_id: sourceDag.run.tenant_id,
    protocol: sourceDag.run.protocol,
    model: req.model || sourceDag.run.model,
    status: "COMPLETED",
    forked_from_run_id: sourceDag.run.run_id,
    fork_step_seq: stepSeq,
    created_at: new Date().toISOString(),
    updated_at: new Date().toISOString(),
  };

  return {
    run: forkedRun,
    events: [...prefix, forkReqEv, ...mockedToolNodes, finalEv],
    approvals: [],
  };
}
