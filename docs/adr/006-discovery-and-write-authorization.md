# ADR 006 — Discovery and write authorization

**Status** Proposed. Live operations require explicit authorization and evidence.

## Context

Observation and change execution have different privileges and operational risks, especially when changes could interrupt management access.

## Decision

Keep compilation offline and offer authorized read-only discovery before live application. Route writes through policy and preflight checks with approval for the exact plan and target scope. Require management-path evidence and a tested recovery route for high-risk changes.

Authorize each discovery against enrolled inventory, capability and field scope. Verify identity before reading device configuration. Pass observers a scoped read interface and mark any unknown or omitted fields as incomplete. [Read-only discovery](../development/drivers.md#read-only-discovery)

## Alternatives

Apply immediately after compiling, or rely on operators to review external device commands. Explicit authorization and preconditions make NetState responsible for enforcing the boundaries of its own workflows.

## Consequences

Drivers need separate discovery and write capabilities. A useful preview remains available when write preconditions or evidence are missing.

## Revisit when

Assess the policy and evidence requirements before the first authorized live apply.
