# ADR 011 — Initial management transports

**Status** Proposed.

## Context

The first two deployment environments differ in how they expose configuration. Linux and FRRouting have separate local control paths for Linux interfaces and routing state. Nokia SR Linux exposes versioned model-driven interfaces alongside its operator CLI. The first drivers need explicit scope, target identity, and bounded operations without changing the existing offline compiler contract.

## Decision

Use local, explicitly authorized access for the Linux and FRRouting lab. Use the Linux interface APIs for Linux-owned state and the FRR management interface for the FRR-owned subset. The open lab exercises local `vtysh` for static route readback. Selecting a durable, restricted Linux driver interface remains part of its driver implementation. [Open lab](../../labs/open/README.md)

For SR Linux, prefer gNMI over verified TLS for supported, modelled resource reads. Select the transport and exact model coverage before a session opens. SSH is an operator and qualification path. NETCONF over verified SSH is an alternative for explicitly supported operations. A failed operation does not change the selected transport or retry a mutation. [SR Linux transport evidence](../compatibility/srlinux-transports.md)

## Alternatives

- SSH CLI covers operator workflows, but prompts and command errors are platform-specific. A successful SSH session is insufficient evidence that a command succeeded.
- NETCONF provides schema-shaped RPCs and structured errors. Its capabilities and supported datastores are negotiated. Drivers still need platform-specific semantics.
- gNMI provides typed RPC status and explicit paths, models and encodings. Available paths, deviations and feature semantics need per-release tests.

## Consequences

- Keep TLS enrollment, SSH host trust, credential resolution, target authorization, bounds and error classification in reusable transport code. Each authorized session belongs to one target.
- Keep platform paths, CLI commands and error interpretation in the driver. Model unsupported paths and operations explicitly.
- Record deadline, cancellation, authentication, trust and application failures separately. A failure after a possible write has an unknown outcome until independent observation establishes what happened.
- The evidence here permits only the operations actually exercised in the lab. Approval, change execution, rollback and production compatibility have separate requirements.

## Revisit when

Revisit the selected paths and libraries when the drivers validate equivalent features, when the release changes, or when an explicitly required operation lacks evidence through the chosen transport.
