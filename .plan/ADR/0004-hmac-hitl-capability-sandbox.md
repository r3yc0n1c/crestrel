# ADR-0004: Declarative YAML Capability Sandbox & Single-Use HMAC HITL Tokens

**Status:** Accepted  
**Date:** 2026-11-29

## Context

Autonomous agents calling tools (`exec_sql`, `delete_user`, `shell_exec`) need tiered enforcement where safe reads execute immediately, banned commands fail closed, and state-mutating operations wait for explicit human approval—even over streamed SSE completions—without exposing unauthenticated resume links or allowing double execution.

## Decision

1. Evaluate every tool call (both live `/v1/tools/execute` and buffered OpenAI/Anthropic SSE `tool_calls` before flushing final stream frames) against precompiled ordered rules in `deploy/policies/default.yaml` (disallowing stacked SQL in `SELECT` rules).
2. Centralize suspension in `policy.Engine.SuspendForApproval`, which scrubs PII in tool arguments, logs `APPROVAL_REQUESTED`, stores only `SHA-256(token)` + expires timestamp, returns `resume_token` only when `CRESTREL_DEV_RETURN_RESUME_TOKEN=true`, and signs optional webhooks (`X-Crestrel-Signature-256`).
3. Verify approvals via HMAC-SHA256 signature + atomic SQL `UPDATE ... WHERE token_hash = $1 AND status = 'PENDING' AND expires_at > now()`.

## Consequences

- **Positive:** Single-use guarantee even under concurrent operator clicks; zero plaintext secret arguments in Postgres approvals or webhooks; SSE clients cannot receive bypassed tool deltas before policy checks.
- **Negative:** Multi-tool turns suspend at the first `REQUIRE_APPROVAL` call rather than batch-resuming later tool calls in the same turn.
