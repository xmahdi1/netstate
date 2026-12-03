# Drivers

The internal driver contract covers capability declarations and offline rendering. The registry looks up explicitly registered drivers by the same name used in device documents and rejects duplicate registrations.

`example.mock` renders a synthetic preview containing the fixture's device name. It reports unknown device state and fails requests outside its single fixture feature. The preview is test output with no device configuration or vendor syntax. NetState currently has no live device drivers.
