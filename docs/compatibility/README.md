# Compatibility matrix

The [JSON matrix](matrix.json) records tested capabilities for the reference platform drivers. Match the driver, platform, exact OS release, feature, transport, operation and management mode. The `coverage` list names the supported subset of each feature. Treat absent combinations and behavior outside that subset as unsupported.

| Certification | Evidence required |
|---|---|
| `render` | Offline preview contract tests and acceptance of native configuration in the reference lab. |
| `observed` | The driver reads and normalizes the stated resource through an authorized transport. |
| `live-certified` | The stated live operation passes its contract, isolated device and applicable recovery checks. |

The current rows cover scoped offline rendering and read-only observation. Use the profile pages to see which fields and releases each driver supports.

Each row has a result, a recovery level and references to evidence by ID. Evidence records provide repository-relative links, a UTC check date and the test name when applicable. `not-tested` means the row has no driver recovery evidence. Passing rows require passing contract and lab evidence. The driver registry and evidence links are checked during the Go tests.

- Linux and FRRouting. [Rendering](linux-frr-render.md), [Interface observation](linux-interface-observation.md), [Static route observation](frr-static-route-observation.md)
- Nokia SR Linux. [Rendering](srlinux-render.md), [Interface observation](srlinux-interface-observation.md), [Static route observation](srlinux-static-route-observation.md)
- [Mixed IPv4 routing lab](../../labs/mixed/README.md)
- [Mixed IPv4 routing lab evidence](mixed-ipv4-lab.md)
