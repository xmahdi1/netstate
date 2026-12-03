# ADR 004 — State and workspace writers

**Status** Proposed.

## Context

Ownership, snapshots, plans, and durable operation records need a consistent workspace history. Network devices may also be edited outside NetState.

## Decision

Start with transactional SQLite state in standalone mode and keep a single NetState writer for each workspace. In server mode, remote CLI requests go through that writer. Consider PostgreSQL and coordinated leases when multiple workers become necessary.

## Alternatives

Use files without transactional state, require a database service for every installation, or let each client write independently. SQLite keeps local deployment simple while providing transactions and a place to version migrations.

## Consequences

Persisted state needs migration and backup procedures. Workspace locking coordinates NetState processes. Operations still need fresh device preconditions because other tools can edit network state independently.

## Revisit when

Multi-worker server requirements justify a shared database, fencing, and failure testing.
