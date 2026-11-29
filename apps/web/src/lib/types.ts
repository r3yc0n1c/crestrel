export interface Run {
  run_id: string;
  tenant_id: string;
  protocol: string;
  model: string;
  status: "RUNNING" | "AWAITING_APPROVAL" | "COMPLETED" | "FAILED" | "REJECTED";
  forked_from_run_id?: string | null;
  fork_step_seq?: number | null;
  metadata?: Record<string, unknown>;
  created_at: string;
  updated_at: string;
}

export interface RedactionFinding {
  type: string;
  tier: string;
  start: number;
  end: number;
  hash: string;
  score: number;
}

export interface ExecutionEvent {
  event_id: string;
  run_id: string;
  seq_no: number;
  parent_event_id?: string | null;
  fork_source_event_id?: string | null;
  node_type: string;
  prompt_hash: string;
  canonical_hash: string;
  payload: Record<string, unknown>;
  redaction_audit: RedactionFinding[];
  latency_ms: number;
  tokens_in: number;
  tokens_out: number;
  cost_micros: number;
  created_at: string;
}

export interface Approval {
  approval_id: string;
  run_id: string;
  event_id: string;
  tool_name: string;
  tool_args_hash: string;
  tool_args?: Record<string, unknown>;
  status: "PENDING" | "APPROVED" | "REJECTED" | "EXPIRED";
  expires_at: string;
  resolved_by?: string | null;
  resolved_at?: string | null;
  created_at: string;
  demo_resume_token?: string;
}

export interface PlaygroundResult {
  status: number;
  latencyMs: number;
  runId: string;
  cache: string;
  piiRedactions: string;
  overheadUs: string;
  crestrelStatus: string;
  body: unknown;
}

export interface RunDAG {
  run: Run;
  events: ExecutionEvent[];
  approvals: Approval[];
}

export interface MetricsSummary {
  total_runs: number;
  total_events: number;
  pending_approvals: number;
  cache_hits: number;
  avg_latency_ms: number;
  total_cost_micros: number;
}

export interface EvalReport {
  passed: boolean;
  metrics: {
    total_cases: number;
    json_schema_rate: number;
    tool_accuracy_rate: number;
    hallucination_rate: number;
    policy_pass_rate: number;
    p50_latency_ms: number;
    p95_latency_ms: number;
    p99_latency_ms: number;
  };
  baseline: {
    min_json_schema_rate: number;
    min_tool_accuracy_rate: number;
    max_hallucination_rate: number;
    min_policy_pass_rate: number;
    max_p95_latency_ms: number;
  };
  cases: Array<{
    id: string;
    status: number;
    latency_ms: number;
    passed: boolean;
    failures: string[];
  }>;
}

export interface BenchmarkSummary {
  rps: number;
  p50_ms: number;
  p95_ms: number;
  p99_ms: number;
  proxy_overhead_p95_ms: number;
  error_rate: number;
  hardware: string;
  timestamp: string;
}

export interface ForkRequest {
  step_seq: number;
  system_prompt?: string;
  model?: string;
  temperature?: number;
  mode?: "deterministic" | "side_effects_mocked";
}
