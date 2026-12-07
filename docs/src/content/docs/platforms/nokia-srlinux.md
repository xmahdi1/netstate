---
title: Nokia SR Linux
description: Preview routed interfaces and static routes, and see how the lab adapter connects.
---

Use the `nokia.srlinux` driver. The reference platform is the 7220 IXR-D3 with SR Linux `25.10.5-111`.

## Preview a router

Build the CLI from the [quickstart](/getting-started/quickstart/) and run these commands from the repository root.

```sh
bin/netstate validate -f labs/srlinux/intent/netstate.yaml
bin/netstate compile -f labs/srlinux/intent/netstate.yaml
```

The device document calls its uplink `transit` and maps that name to `ethernet-1/1`. The interface profile and static route use the logical name `transit`. [Example workspace](https://github.com/xmahdi1/netstate/blob/main/labs/srlinux/intent/router.yaml)

```yaml
apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: router}
spec:
  driver: nokia.srlinux
  interfaces:
    client: ethernet-1/2
    transit: ethernet-1/1
```

Look for lines like these in the preview.

```text
set / interface ethernet-1/1 admin-state enable
set / interface ethernet-1/1 subinterface 0 ipv4 address 203.0.113.1/30
set / network-instance default static-routes route 198.51.100.0/24 admin-state enable
```

The preview uses subinterface 0 on existing untagged routed Ethernet ports. It renders IPv4 static routes with a directly connected gateway in the default network instance.

## How the lab adapter connects

The adapter connects over gNMI with TLS. Run the controller on a computer that can reach the router’s gNMI address and port. The lab example uses a management address of `192.0.2.1:57400` and a connection from a separate client namespace.

An enrolled endpoint includes the TLS server name, trusted certificate material, and the router’s certificate fingerprint. A read account supplies observations. A separately enrolled write account is used for approved operations. Keep credentials outside the workspace YAML.

## What you can run today

The public CLI can validate and preview the SR Linux workspace. SR Linux discovery and writes are available through the internal adapter used in the [isolated SR Linux lab](https://github.com/xmahdi1/netstate/tree/main/labs/srlinux). For a public CLI workflow with saved observations and drift, use [Linux and FRRouting](/platforms/linux-frr/).
