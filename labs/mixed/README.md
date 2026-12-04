# Mixed IPv4 routing lab

This workspace gives a Linux/FRRouting router and a Nokia SR Linux router one IPv4 LAN each and a shared transit link. Both use the same interface profile and static route format. Inventory supplies the driver and native interface names.

~~~text
Linux client       Linux/FRRouting         Nokia SR Linux       SR Linux client
198.51.100.10 ── lan    transit ───────── ethernet-1/1   ethernet-1/2 ── 192.0.2.10
                 .1    203.0.113.2         203.0.113.1    192.0.2.1
~~~

## Set up the lab

Use an isolated guest with two clients and existing Ethernet links. The Linux router has interfaces `lan` and `transit`, IPv4 forwarding enabled and FRRouting's `mgmtd`, `zebra`, and `staticd` running. The SR Linux router uses the pinned IXR-D3 image, the default network instance, and untagged ports. Attach `ethernet-1/1` to the Linux transit link and `ethernet-1/2` to its client. [Linux/FRRouting profile](../../docs/compatibility/linux-frr-render.md) · [SR Linux profile](../../docs/compatibility/srlinux-render.md) · [SR Linux lab interface mappings](https://containerlab.dev/manual/kinds/srl/)

Set the Linux client to `198.51.100.10/24` with gateway `198.51.100.1`. Set the SR Linux client to `192.0.2.10/24` with gateway `192.0.2.1`. Start with empty router interfaces and without static routes to the peer LAN. The workspace link describes the topology. Create the lab links separately.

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

## Reference results

The reference run used a QEMU 10.2.1 guest with Linux `7.0.0-42-generic` and no external adapter. Linux used iproute2 `6.19.0-1ubuntu1.1` and FRRouting `10.5.1-1ubuntu4.1` in a separate guest network namespace. The other router ran the pinned SR Linux `25.10.5-111` AMD64 image's NOS in the guest on an emulated 7220 IXR-D3. The native loaders configured both routers from the same offline compile report.

| Phase | Linux client to SR Linux client | SR Linux client to Linux client |
|---|---:|---:|
| Before installing static routes | 0/3 replies | 0/3 replies |
| Both generated routes installed | 3/3 replies | 3/3 replies |
| Linux transit interface down | 0/3 replies | 0/3 replies |
| Transit restored and probes responding | 3/3 replies | 3/3 replies |

During the transit fault both local gateway probes received 3/3 replies. The first SR Linux gateway sample after interface setup and the first remote sample shortly after restoring transit each lost replies before the respective paths settled. These are observations from an emulated lab. Physical ports, optics, hardware forwarding and convergence timing still need separate testing.
