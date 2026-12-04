# Drivers

The internal driver contract covers capability declarations and offline rendering. The registry looks up explicitly registered drivers by the same name used in device documents and rejects duplicate registrations.

Capability checks require exactly one declaration matching the platform, OS release, feature, transport, operation, and management mode. Each declaration needs an evidence reference. Fixture evidence permits offline rendering. Live operations require lab evidence and a live transport.

`example.mock` renders a synthetic device-name preview for platform `mock`, release `fixture-v1`, transport `offline`, and scoped mode. It reports unknown device state. NetState currently has no live device drivers.

Drivers may register a typed extension schema under their own versioned namespace. The loader keeps extension settings separate from canonical workspace, management, and interface fields. See [Intent documents](intent.md) for the document format.

## Management transport

The internal verifier opens SSH or TLS sessions only for enrolled workspace and device identities. An enrollment specifies the protocol, a literal IP address and port, and approved trust material. SSH pins the host key. TLS checks the expected certificate name and an explicit set of roots.

SSH resolves an enrolled `secret://` password reference after the host key matches. The resolver must honor cancellation and avoid logging credentials. Returned diagnostic categories omit peer and provider error text. Secret values remain in Go memory while in use. The resolver interface makes no guarantee about when that memory is cleared.

Each session has a deadline and closes on caller cancellation. The transport exposes session lifecycle only. Driver operations, credential provider selection and capability evidence remain separate. [Management transport decision](adr/011-management-transports.md)
