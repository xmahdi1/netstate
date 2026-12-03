# ADR 010 — REST and local-first serving

**Status** Proposed.

## Context

NetState needs both standalone use and a route to team workflows without separate implementations of the same operation.

## Decision

Keep the standalone CLI as the initial interface. Introduce a versioned REST API over the same application services in server mode, with loopback binding by default and authorization at the service boundary. Use durable jobs for long operations. Keep a single state writer when a CLI connects to the server. A browser UI can be evaluated separately.

## Alternatives

Remain CLI-only, start with a remote service, or prioritize a browser UI. The staged design supports offline and standalone use while preserving an application boundary for API clients.

## Consequences

The server needs explicit request authorization, structured errors, and cancellation semantics before it can expose privileged operations. Its HTTP contract evolves independently of intent schemas.

## Revisit when

Design and review the M5 authorization, OpenAPI, and job contracts before stabilizing the server interface.
