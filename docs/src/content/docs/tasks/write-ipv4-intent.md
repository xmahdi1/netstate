---
title: Write an IPv4 workspace
description: Configure one Linux interface and one FRRouting static route in YAML.
---

Create an empty directory called `example` and save both files below in it. Build the CLI with the [quickstart](/getting-started/quickstart/).

## Workspace manifest

Save this as `netstate.yaml`.

```yaml
apiVersion: netstate.io/v1alpha1
kind: Workspace
metadata: {name: demo}
spec:
  sources: [network.yaml]
```

Source paths are relative to the manifest. Use forward slashes and keep the sources inside the workspace directory. A YAML source can hold several documents separated by `---`. A JSON source holds one document.

## Devices and interfaces

Save this as `network.yaml` beside the manifest. `transit` is the alias used in intent. `eth1` is the native interface name used by the driver.

```yaml
apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: edge-a}
spec:
  driver: linux.frr
  interfaces: {transit: eth1}
---
apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: transit-ports}
spec:
  adminState: up
  targets:
    - device: {name: edge-a}
      interface: transit
      ipv4: {addresses: [203.0.113.2/30]}
---
apiVersion: netstate.io/v1alpha1
kind: StaticRoute
metadata: {name: remote-lan}
spec:
  device: {name: edge-a}
  destination: 192.0.2.0/24
  nextHop: 203.0.113.1
  interface: transit
```

From the repository root, replace `example` with the directory where you saved both files.

```sh
bin/netstate validate -f example/netstate.yaml
bin/netstate compile -f example/netstate.yaml
```

Expect a preview with `address add 203.0.113.2/30 dev eth1` and `ip route 192.0.2.0/24 203.0.113.1 eth1`.
