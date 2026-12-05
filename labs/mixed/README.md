# Mixed IPv4 routing lab

This workspace gives a Linux/FRRouting router and a Nokia SR Linux router one IPv4 LAN each and a shared transit link. Both use the same interface profile and static route format. Inventory supplies the driver and native interface names.

~~~text
Linux client       Linux/FRRouting         Nokia SR Linux       SR Linux client
198.51.100.10 ── lan    transit ───────── ethernet-1/1   ethernet-1/2 ── 192.0.2.10
                 .1    203.0.113.2         203.0.113.1    192.0.2.1
~~~

## Set up the lab

Use an isolated guest with two clients and existing Ethernet links. Install `jq` where you build NetState.

- **Linux router** uses `lan` and `transit`, with IPv4 forwarding enabled and FRRouting's `mgmtd`, `zebra`, and `staticd` running. [Linux/FRRouting profile](../../docs/compatibility/linux-frr-render.md)
- **SR Linux router** uses the pinned IXR-D3 image, the default network instance, and untagged ports. Attach `ethernet-1/1` to the Linux transit link and `ethernet-1/2` to the SR Linux client. [SR Linux profile](../../docs/compatibility/srlinux-render.md) · [Lab interface mappings](https://containerlab.dev/manual/kinds/srl/)

| Client | Address | Gateway |
|---|---|---|
| Linux | `198.51.100.10/24` | `198.51.100.1` |
| SR Linux | `192.0.2.10/24` | `192.0.2.1` |

Create the lab links before compiling. Start with empty router interfaces and no static routes to the peer LAN.

## Compile once and inspect the previews

~~~sh
go build -o bin/netstate ./cmd/netstate
bin/netstate compile --format json -f labs/mixed/intent/netstate.yaml > bin/mixed-ipv4.json
jq -erj '.output.previews[] | select(.device.name == "linux-edge") | .text' bin/mixed-ipv4.json > bin/linux-native.txt
jq -erj '.output.previews[] | select(.device.name == "srl-edge") | .text' bin/mixed-ipv4.json > bin/srl-native.txt
awk '/^# FRRouting configuration$/{exit} !/^# /{print}' bin/linux-native.txt > bin/linux-interfaces.ip
awk '/^ip route /{print}' bin/linux-native.txt > bin/linux-routes.conf
awk '/^set \/ interface |^set \/ network-instance default interface /{print}' bin/srl-native.txt > bin/srl-interfaces.cli
awk '/^set \/ network-instance default (next-hop-groups |static-routes )/{print}' bin/srl-native.txt > bin/srl-routes.cli
~~~

Copy each reviewed file to its disposable router. Load the interface files from the corresponding lab consoles.

| Router | Interface load | Static route load |
|---|---|---|
| Linux/FRRouting | `ip -batch linux-interfaces.ip` | `vtysh -f linux-routes.conf` |
| SR Linux | `sr_cli -d -E private -c < srl-interfaces.cli` | `sr_cli -d -E private -c < srl-routes.cli` |

With only the interface settings in place, each client should reach its gateway. Both remote client probes should fail.

Load the static route files and check both routing tables. The Linux kernel should show `192.0.2.0/24` via `203.0.113.1`. SR Linux should show an active static route to `198.51.100.0/24` via `203.0.113.2` on `ethernet-1/1.0`.

Run `ping -4 -n -c 3 -W 2` from each client to the other client. Bring down the Linux transit link and repeat the probes to confirm loss of the remote path while both local gateways remain reachable. Restore the transit link, wait for both directions to respond, and verify forwarding again.

[Reference lab evidence](../../docs/compatibility/mixed-ipv4-lab.md)
