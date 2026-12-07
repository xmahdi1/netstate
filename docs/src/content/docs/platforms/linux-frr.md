---
title: Linux and FRRouting
description: Preview Linux interface and FRRouting route settings, then discover and review a lab target.
---

Use the `linux.frr` driver. The public CLI can preview configuration offline and read an explicitly enrolled local lab target.

## Preview a router

Build the CLI from the [quickstart](/getting-started/quickstart/) and run these commands from the repository root.

```sh
bin/netstate validate -f labs/open/intent/netstate.yaml
bin/netstate compile -f labs/open/intent/netstate.yaml
```

In the preview for `router-a`, look for an interface address and a route to the other client network.

```text
address add 203.0.113.1/30 dev transit
ip route 198.51.100.0/24 203.0.113.2 transit
```

The [example intent](https://github.com/xmahdi1/netstate/blob/main/labs/open/intent/routers.yaml) maps the logical interface name `transit` to a Linux interface with the same name. The driver uses iproute2 syntax for interface settings and FRRouting syntax for static routes. These previews cover admin-up, MTU, IPv4 addresses, and direct IPv4 static routes in the default routing context.

Try changing the shared transit MTU. Copy the workspace, edit the `mtu: 1400` line in `routers.yaml` to `mtu: 1450`, then compile your copy.

```sh
lab_dir=$(mktemp -d)
cp labs/open/intent/*.yaml "$lab_dir/"
# Edit "$lab_dir/routers.yaml".
bin/netstate compile -f "$lab_dir/netstate.yaml"
```

Both router previews should show `link set dev transit mtu 1450`.

To see traffic cross the routers, follow [Try the Linux and FRRouting lab](/tasks/run-linux-lab/). That lab loads the preview and verifies it in disposable namespaces.

## Connect and read a device

Run discovery in the enrolled Linux network namespace. The interface reader uses local iproute2. The route reader uses local FRRouting VTY sockets and verifies the daemon peers. The current CLI workflow is local, so a router IP address by itself is insufficient to enroll a remote Linux host.

Follow [Discover a Linux lab interface](/tasks/discover-linux-lab/) to create a test link, record its namespace fingerprint, and save a snapshot. The reference profile uses Linux `7.0.0-42-generic`, iproute2 `6.19.0`, and FRRouting `10.5.1-1ubuntu4.1`.

## Review what would change

From the same lab, follow [Review a plan and drift](/tasks/plan-and-drift/). A fresh observation lets `plan` compare the saved state with your intent. The bundled lab has no ownership claims, so the first drift report marks the discovered fields as `unmanaged`.

You can change an adopted MTU on an enrolled veth in a private namespace. [Apply one lab change](/tasks/apply-a-lab-change/)

For static-route writes, see the [isolated static-route write test](https://github.com/xmahdi1/netstate/tree/main/labs/open#test-static-route-changes).
