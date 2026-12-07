# Mixed IPv4 routing lab

This workspace gives a Linux/FRRouting router and a Nokia SR Linux router one IPv4 LAN each and a shared transit link. Both use the same interface profile and static route format. Inventory supplies the driver and native interface names.

~~~text
Linux client       Linux/FRRouting         Nokia SR Linux       SR Linux client
198.51.100.10 ── lan    transit ───────── ethernet-1/1   ethernet-1/2 ── 192.0.2.10
                 .1    203.0.113.2         203.0.113.1    192.0.2.1
~~~

## Set up the lab

Use an isolated guest with two clients and existing Ethernet links. Install `jq` where you build NetState.

- **Linux router** uses `lan` and `transit`, with IPv4 forwarding enabled and FRRouting's `mgmtd`, `zebra`, and `staticd` running. The reference package is `10.5.1-1ubuntu4.1`.
- **SR Linux router** uses the AMD64 IXR-D3 image at release `25.10.5-111`, the default network instance, and untagged ports. Attach `ethernet-1/1` to the Linux transit link and `ethernet-1/2` to the SR Linux client. [Lab interface mappings](https://containerlab.dev/manual/kinds/srl/)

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

## Run the scoped apply test

Use the same routing setup in a disposable AMD64 guest with no external network adapter. This test changes only `adminState` on the two transit interfaces. Start with the LAN interfaces up, the transit IPv4 addresses and routes configured, and the two transit interfaces administratively down.

| Namespace | Interface | Address or role |
|---|---|---|
| `mixed-linux` | `lan`, `transit` | Linux router ports from the workspace. FRRouting uses pathspace `mixed-linux`. |
| `mixed-linux` | `client0` | `198.18.0.2/30`, on a separate link to SR Linux management. |
| `mixed-a` | `eth0` | Linux client from the table above. |
| `mixed-b` | `eth0` | SR Linux client from the table above. |

Seed a separate FRRouting static route to `198.18.34.0/24` and an SR Linux static route to `198.18.35.0/24` so the test can check that unrelated routes survive. Enable gNMI on the isolated SR Linux management address `198.18.0.1:57400`. Use a lab certificate for `srl-test`, a read-only account named `netstate-read`, and a separate `netstate-write` account authorized for `ethernet-1/1 admin-state`. [SR Linux role configuration](https://documentation.nokia.com/srlinux/25-10/books/config-basics/secur-access.html#role-configuration)

Build the test on the host. Copy `mixed.test`, `run-scoped-apply.sh`, and the `intent/` directory to `/lab` in the guest. Place `server.pem`, `reader.pass`, and `writer.pass` there with private permissions. Expose compatible binaries as `/lab/ip`, `/lab/nsenter`, `/lab/ping`, and `/lab/vtysh`. The Linux interface reader checks Linux `7.0.0-42-generic` and iproute2 `6.19.0`.

~~~sh
CGO_ENABLED=0 go test -c -o mixed.test ./labs/mixed
~~~

Run inside the guest.

~~~sh
NETSTATE_MIXED_APPLY_LAB=1 bash /lab/run-scoped-apply.sh
~~~

The test checks both client gateways and the management link before and after the change. It expects no client-to-client forwarding until the approved apply brings both transit interfaces up. The next plan must have zero managed changes and zero blockers. The script compares native configuration and reads both installed routes independently. It writes the probe results to `/lab/mixed-apply-result.json` and reports the native readback directory.

See the [recorded guest run](testdata/scoped-apply-result.json) for the application journal and probe results.
