# ADR-0002: Append-Only PostgreSQL Event DAG and Lineage Tool Mocking

**Status:** Accepted  
**Date:** 2026-11-29

## Context

Enterprise agent audits require cryptographic confidence that recorded execution logs were not retroactively rewritten, while deterministic debugging requires re-running a failed multi-step agent turn from Step $N$ without repeating side-effecting API calls (refunds, SQL mutations, emails).

## Decision

1. Enforce append-only semantics directly in PostgreSQL (`001_init.sql`) using a `BEFORE UPDATE OR DELETE` trigger (`reject_event_mutation()`) on `execution_events` plus `SELECT 1 FROM runs ... FOR UPDATE` monotonic `seq_no` allocation (and client-preassigned `EventID`/`ParentEventID` batches under `CRESTREL_ASYNC_AUDIT=true`).
2. Normalize tool arguments recursively via key-sorted `CanonicalizeJSON` (`SHA-256` `canonical_hash`) and resolve replay lookups (`FindRecordedToolOutput`) with a 16-hop recursive CTE across `forked_from_run_id` lineage, flagging `ArgDrift` when replay args diverge and never fabricating mocks for unrecorded `WRITE`/`DELETE` calls.

## Consequences

- **Positive:** Immutability holds even against buggy application updates; multi-generation fork graphs work cleanly without duplicating live external mutations.
- **Negative:** High-concurrency sync audit acquires per-run row locks (`FOR UPDATE`); production 2,000+ RPS workloads require `CRESTREL_ASYNC_AUDIT=true`.
