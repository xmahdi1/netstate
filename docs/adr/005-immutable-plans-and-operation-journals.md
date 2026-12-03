# ADR 005 — Immutable plans and operation journals

**Status** Proposed.

## Context

Review, application, and crash recovery must refer to the same intended change, including the target scope and assumptions that made it safe.

## Decision

Give each serialized plan a content identity and bind approval to it. Revalidate the plan's observations and preconditions before execution. Persist operation intent before dispatch and journal the observed result. Treat recovery across devices as coordinated per-operation work. Require reconciliation before repeating a write with an uncertain result.

## Alternatives

Recompute changes at apply time, log only overall job status, or model a multi-device change as one transaction. Explicit plans and per-operation records make review and recovery possible on platforms with different transaction capabilities.

## Consequences

Changes to plan inputs may require a new plan and approval. Partial completion and recovery are distinct outcomes that callers must handle.

## Revisit when

Run the first failure-injection lab covering a lost write response, interrupted execution, and recovery verification.
