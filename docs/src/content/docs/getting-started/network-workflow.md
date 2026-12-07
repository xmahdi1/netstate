---
title: Manage your first network
description: Choose a management computer, start with a small change, and review the plan.
---

Start with one device and one change. You can describe the rest of the network as you need it.

## 1. Pick a computer for NetState

Run NetState on a laptop, VM, or server that can reach your devices’ management IPs. For example, plug your laptop into a port already assigned to management VLAN 99.

| Device | Example management IP |
|---|---|
| Laptop running NetState | `10.99.0.50` |
| Router | `10.99.0.1` |
| First switch | `10.99.0.2` |
| Second switch | `10.99.0.3` |

These are example addresses. Use the management addresses your devices already have. A routed connection or VPN also works when the computer can reach the devices and their management services allow the connection.

The laptop can stay on VLAN 99 while hosts use VLAN 10 for staff and VLAN 20 for guests. A probe that needs to test the guest experience should run from an authorized computer on the guest network.

## 2. Add the devices you need

In the workspace, give each device a name and a [platform driver](/reference/platforms/). Map the interfaces you want to refer to. An intent file can use a name like `transit` while the driver uses the native name, such as `ethernet-1/1`.

Online enrollment is separate from the YAML. It binds a target to its management endpoint, identity, and credential reference. For example, the SR Linux lab adapter verifies a TLS certificate and uses a separate account for writes.

## 3. Discover first and manage a small scope

On an existing network, start with supported read-only discovery. Save the observation and inspect what NetState could confirm. Choose the fields you want to manage. For repeated settings, a profile lets you reuse settings such as an interface MTU across multiple ports.

Suppose VLAN 20 already reaches the second switch and the router provides its gateway. Moving port 8 to the guest network should require a change to that port. You can leave the other ports, hosts, and router settings outside the change. This illustrates how to choose a scope. The current platform guides list the operations available today.

## 4. Preview and review

Try the [quickstart](/getting-started/quickstart/) first. From the repository root, run these commands against the bundled example.

```sh
bin/netstate validate -f labs/mixed/intent/netstate.yaml
bin/netstate compile -f labs/mixed/intent/netstate.yaml
```

`validate` checks the YAML and references. `compile` prints provisional native configuration for both lab routers. To compare intent with observed settings, use `discover` on a supported target, then `plan` and `drift` against its saved snapshot.

| Command | What it tells you |
|---|---|
| `validate` | Whether the workspace is valid |
| `compile` | What configuration the driver can render |
| `discover` | What the enrolled target reported |
| `plan` | What would change and what blocks it |
| `drift` | Which observed settings differ from intent or the recorded baseline |

## 5. Know where the current workflow stops

The public CLI supports offline previews and [read-only Linux/FRRouting lab discovery](/platforms/linux-frr/). [Nokia SR Linux](/platforms/nokia-srlinux/) has a public preview workflow and separate lab-tested adapters.

The planned deployment workflow adds approval of an exact plan, checks the current state again before writing, and verifies the result. For the port example, that would mean testing from a guest host and checking that the management connection remains reachable. The public apply and recovery commands are tracked in [issue #62](https://github.com/xmahdi1/netstate/issues/62).

## Pick a platform

- [Linux and FRRouting](/platforms/linux-frr/) for IPv4 previews, lab discovery, and plan review.
- [Nokia SR Linux](/platforms/nokia-srlinux/) for IPv4 previews and the gNMI connection model.
