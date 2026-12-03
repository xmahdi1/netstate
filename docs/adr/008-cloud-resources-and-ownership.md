# ADR 008 — Cloud resources and ownership

**Status** Blocked for live adapter and provider selection.

## Context

Some cloud resources resemble device resources yet have different lifecycle, identity, and ownership rules. Other controllers may already manage them.

## Proposal

Give cloud resources their own types where the semantics differ. Resolve one authorized writer for each resource. Observe resources managed by another controller with read permissions until an explicit ownership transfer.

## Alternatives

Map every cloud resource onto a device model, delegate all changes to external infrastructure tools, or let more than one tool manage the same resource. Distinct resource types allow appropriate validation while the ownership rule prevents conflicting writes.

## Consequences

The provider, scope, and implementation must be chosen against real authorized sandbox evidence. Resource modeling and fixture work can proceed offline.

## Revisit when

The first cloud adapter has a selected provider, an approved environment and budget, and a bounded feature to validate.
