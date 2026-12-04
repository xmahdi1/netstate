# Drivers

The internal driver contract covers capability declarations and offline rendering. The registry looks up explicitly registered drivers by the same name used in device documents and rejects duplicate registrations.

Capability checks require exactly one declaration matching the platform, OS release, feature, transport, operation, and management mode. Each declaration needs an evidence reference. Fixture evidence permits offline rendering. Live operations require lab evidence and a live transport.

`example.mock` renders a synthetic device-name preview for platform `mock`, release `fixture-v1`, transport `offline`, and scoped mode. It reports unknown device state. NetState currently has no live device drivers.

Drivers may register a typed extension schema under their own versioned namespace. The loader keeps extension settings separate from canonical workspace, management, and interface fields. See [Intent documents](intent.md) for the document format.
