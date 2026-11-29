# ADR-0003: Single-Round-Trip Redis Lua Token Bucket and Daily Cost Governor

**Status:** Accepted  
**Date:** 2026-11-29

## Context

Separate rate-limiter and budget-check round-trips create check-then-write TOCTOU races under high RPS (`2,000+ RPS`) and inflate proxy tail latency.

## Decision

Bundle token refill, strict `DefaultBurst` check (without dynamic capacity escalation), and UTC daily microdollar spend check/debit into one embedded Lua script (`internal/ratelimit/token_bucket.lua`) executed via Redis `EVALSHA`. Estimated cost is debited upfront from the daily bucket and reconciled asynchronously (`actualCost - estCost`) via `ReconcileBudget` once upstream token counts return. `budgets.fail_open` controls boot/runtime availability behavior cleanly.

## Consequences

- **Positive:** One Redis network round-trip per request; sub-millisecond overhead at `2,200 RPS`; race-free enforcement under concurrency.
- **Negative:** Requires Redis time consistency (`redis.call('TIME')`) and assumes reconciliations can slightly adjust daily spend near exact cap boundaries.
