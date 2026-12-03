# ADR 007 — Reference lab platforms

**Status** Blocked for commercial platform selection.

## Context

A cross-platform architecture needs evidence from genuinely different implementations of the same network feature.

## Proposal

Start with a reproducible Linux/FRR lab and add one commercial network OS when the exact release, legal access, and a suitable test environment are confirmed. Qualify specific features with repeatable positive and negative checks.

## Alternatives

Start with several commercial platforms, certify against mocks alone, or build only the open-platform driver. The selected sequence keeps the first lab accessible while reserving cross-platform claims for actual evidence.

## Consequences

Mocks support development and contract tests. Live support requires tested operation and recovery behavior on the named platform release.

## Revisit when

Lawful image or device access is available and user demand identifies the first commercial feature worth validating.
