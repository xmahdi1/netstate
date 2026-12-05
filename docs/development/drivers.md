# Driver contracts

This page describes internal Go APIs. The current CLI exposes offline workspace commands. See the [CLI reference](../cli.md).

Built-in drivers register explicitly under the names used in device documents. Every driver declares its capabilities. The registry rejects duplicate driver IDs and capability declarations, missing evidence, and operations without a corresponding implementation.

Capability checks require exactly one declaration matching the platform, OS release, feature, transport, operation, and management mode. Each declaration needs an evidence reference. Fixture evidence permits offline rendering. Live operations require lab evidence and a live transport.

The reference platforms' tested feature subsets and evidence are listed in the [compatibility matrix](../compatibility/README.md).

`Renderer` receives the canonical configuration for one device and returns a deterministic offline preview. It checks the exact target profile and refuses unsupported intent. A preview is for review and carries no authority to make changes.

`Observer`, `Planner`, `Executor`, `Verifier`, and `Recoverer` are optional contracts. Observations distinguish unknown values from confirmed absence. Planners translate semantic changes into structured operations without connecting to devices. Execution and recovery require separate capabilities and approved operations. If a write may have happened, the result must report uncertainty so the engine can reconcile before trying again.

`example.mock` renders a synthetic device-name preview for platform `mock`, release `fixture-v1`, transport `offline`, and scoped mode. It reports unknown device state.

`linux.frr` renders Linux interface settings and FRRouting IPv4 static routes for its qualified offline profile. Its local discovery profiles observe bound Linux interfaces and configured FRRouting IPv4 static routes in the default routing context. [Linux/FRRouting rendering](../compatibility/linux-frr-render.md), [Linux interface observation](../compatibility/linux-interface-observation.md), [FRRouting static route observation](../compatibility/frr-static-route-observation.md)

`nokia.srlinux` renders IPv4 interface and route configuration for the pinned 7220 IXR-D3 lab. It reads interface settings and configured static routes over gNMI. [Rendering](../compatibility/srlinux-render.md), [Interface observation](../compatibility/srlinux-interface-observation.md), [Static route observation](../compatibility/srlinux-static-route-observation.md)

Drivers may register a typed extension schema under their own versioned namespace. The loader keeps extension settings separate from canonical workspace, management, and interface fields. See [Intent documents](../intent.md) for the document format.

Use `conformance.CheckRender` with expected native output and an unsupported request to exercise a driver through the registry. Run it for each supported feature and profile, including invalid or unsupported combinations of fields. Live operations also require protocol and isolated device tests. The Go contracts are internal while the first platform drivers exercise them.

## Read-only discovery

The internal discovery service accepts a single enrolled inventory device and an explicit set of resource fields. It checks the requested profile, authorizes the scope before opening a session, and verifies the device fingerprint, platform, and release before any configuration reads. The session factory supplies verified transport and read-only credentials.

Transports receive scoped resource and field reads under the discovery deadline. Observers normalize the response through a reader that exposes only those reads. Returned observations distinguish confirmed absence from unknown fields. Missing or unknown fields mark the requested scope incomplete, and failed sessions return a diagnostic. Platform-specific readers and normalizers have separate qualification work.

## Management transport

The internal verifier opens SSH or TLS sessions only for enrolled workspace and device identities. An enrollment specifies the protocol, a literal IP address and port, and approved trust material. SSH pins the host key. TLS checks the expected certificate name and an explicit set of roots.

SSH resolves an enrolled `secret://` password reference after the host key matches. The resolver must honor cancellation and avoid logging credentials. Returned diagnostic categories omit peer and provider error text. Secret values remain in Go memory while in use. The resolver interface makes no guarantee about when that memory is cleared.

Each session has a deadline and closes on caller cancellation. The transport exposes session lifecycle only. Driver operations, credential provider selection and capability evidence remain separate. [Management transport decision](../adr/011-management-transports.md)
