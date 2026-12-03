# ADR 001 — Go and driver distribution

**Status** Go accepted. Driver distribution proposed.

## Context

The CLI, application services, and first-party drivers need a consistent toolchain. The existing Go module and CI pin establish the language choice.

## Decision

Keep the core in Go. Start with first-party drivers registered in the executable. Revisit an out-of-process, versioned RPC interface after the driver contract stabilizes. Select transport libraries through targeted evaluation.

## Alternatives

Use Python for its device libraries, load native Go plugins, or require separate driver processes from the start. Static registration keeps bootstrap packaging and contract tests simple. RPC can later reduce language and build coupling at the cost of protocol and deployment complexity.

## Consequences

Adding a built-in driver involves rebuilding NetState. External processes will need explicit trust, versioning, and compatibility policies before distribution.

## Revisit when

Review the distribution and library choices after the transport spike and demonstrated cross-platform builds.
