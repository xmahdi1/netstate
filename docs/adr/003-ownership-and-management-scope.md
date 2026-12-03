# ADR 003 — Ownership and management scope

**Status** Proposed. Full replacement requires capability and recovery evidence.

## Context

NetState must support adoption of existing networks and deliberate ownership of bounded greenfield resources.

## Decision

Use scoped management by default and preserve resources outside explicit ownership. Authoritative management requires a declared boundary. Account for observed, unmanaged, and unknown state before proposing removal. Gate full replacement on complete observation and demonstrated recovery.

## Alternatives

Treat all desired state as authoritative, or permit additive changes only. Scoped ownership supports incremental adoption. Explicit authority enables managed retirement of resources within a reviewed boundary.

## Consequences

The plan must show which resources could be removed and why. Incomplete evidence blocks destructive operations within the affected boundary.

## Revisit when

Review these guarantees once a supported driver demonstrates observation completeness and recovery for the affected resources.
