# ADR 002 — Versioned intent and typed model

**Status** Proposed.

## Context

Equivalent operator intent should be reviewable across platforms even when each platform's configuration differs.

## Decision

Use versioned YAML and JSON as input to a strict loader and compile them into a canonical typed model. Reuse OpenConfig semantics where they preserve the same behavior. Keep platform-specific extensions explicit and validate them against the driver's capabilities.

## Alternatives

Expose native configuration directly, let every driver define its own input, or adopt an external model for every resource. The canonical model gives validation and planning a shared contract while requiring explicit mappings for platform differences.

## Consequences

Reject ambiguous inputs and unsupported mappings with resource-specific diagnostics. Schema namespaces and exact public model shapes remain subject to review.

## Revisit when

Implement the first equivalent feature on two platform families and compare the resulting semantics and diagnostics.
