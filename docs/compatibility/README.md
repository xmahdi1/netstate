# Compatibility matrix

The [JSON matrix](matrix.json) records tested capabilities for the reference platform drivers. Match the driver, platform, exact OS release, feature, transport, operation and management mode. The `coverage` list names the supported subset of each feature. Treat absent combinations and behavior outside that subset as unsupported.

| Certification | Evidence required |
|---|---|
| `render` | Offline preview contract tests and acceptance of native configuration in the reference lab. |
| `observed` | The driver reads and normalizes the stated resource through an authorized transport. |
| `live-certified` | The stated live operation passes its contract, isolated device and applicable recovery checks. |

The current rows certify scoped offline rendering, local Linux interface observation and local FRRouting static route observation. Native console reads and lab traffic verify the generated configuration. Independent FRRouting and kernel readback verify the observed values. Live execution and recovery have their own acceptance criteria.

Each row has a result, a recovery level and references to evidence by ID. Evidence records provide repository-relative links, a UTC check date and the test name when applicable. `not-tested` means the row has no driver recovery evidence. Passing rows require passing contract and lab evidence. The driver registry and evidence links are checked during the Go tests.

See the exact software, lab assumptions and limits in [Linux/FRRouting rendering](linux-frr-render.md), [Linux interface observation](linux-interface-observation.md), [FRRouting static route observation](frr-static-route-observation.md), [SR Linux rendering](srlinux-render.md) and the [mixed IPv4 routing lab](../../labs/mixed/README.md).
