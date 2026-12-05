# Changelog

## Unreleased

- Added the initial Go module, a minimal CLI with help and version output, and CLI tests.
- Added local checks and GitHub workflows for builds, security analysis, and release previews.
- CI verifies the installed Go release against the version declared in go.mod.
- Added architecture decision records and documented component, error, and compatibility boundaries.
- Added a version command and shared application service while keeping the existing help and version flags.
- Added experimental workspace and device document types and offline JSON fixtures.
- Added a driver registry and a synthetic offline renderer for tests.
- Added strict YAML and JSON workspace loading with file, nesting, and path limits.
- Added canonical device identities, deterministic ordering, and typed management addresses.
- Added offline site and link validation, interface bindings, and management credential references.
- Added interface profiles, workspace defaults, and diagnostics for conflicting settings.
- Added offline validation for interface MTUs, VLAN segments and port modes, and IPv4 static routes.
- Added scoped management defaults and explicit ownership, adoption, and authority boundaries.
- Added exact capability checks and versioned, typed driver extension settings.
- Added offline compilation with deterministic previews, source locations, and structured diagnostics.
- Added offline workspace initialization, validation, preview generation, and JSON Schema commands.
- Added an isolated Linux and FRRouting lab with independent routing, VLAN isolation, management and recovery probes.
- Added internal SSH and TLS verification with enrolled targets, bounded sessions, and a redacting credential resolver interface.
- Added first-party driver contracts for rendering, observation, planning, execution, verification, and recovery, with shared renderer tests.
- Added offline Linux/FRRouting rendering for selected interface and IPv4 static route settings, with a reproducible lab check.
- Added offline Nokia SR Linux rendering for routed IPv4 interfaces and static routes on the reference IXR-D3 profile.
- Published a machine-readable compatibility matrix with evidence for each qualified reference profile.
- Added a local SQLite workspace store with versioned migrations, transactional metadata writes, and single-writer locking.
- Added an internal read-only discovery interface with inventory authorization, identity checks, deadlines, and explicit observation completeness.
- Added read-only observation of administrative state, MTU, and IPv4 addresses on enrolled Linux interfaces.
- Added read-only observation of configured IPv4 static routes in the default FRRouting context.
- Added read-only SR Linux interface observation over verified gNMI.
- Added read-only observation of SR Linux IPv4 static routes in the default network instance.
- Added encrypted discovery snapshots and approval records for adopting observed fields.
- Added scoped field diffs that compare desired intent, saved observations, and approved ownership.
- Added authoritative field previews that block pruning unless observations cover the full declared boundary.
- Added dependency ordering and risk reasons for proposed changes. Unverified management paths block network changes.
- Added versioned plan previews with stable IDs, tamper checks, and input freshness checks.
- Added `show` for reviewing saved plans and observation snapshots in text or JSON.
- Added `discover` for explicitly enrolled Linux lab interfaces and FRRouting static routes.
- Added `plan` and `drift` from saved observations, with exportable plan previews and errors for missing or stale snapshots.
