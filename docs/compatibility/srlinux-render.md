# Nokia SR Linux offline rendering

The `nokia.srlinux` driver has one offline profile, `srlinux-ixr-d3` with release `25.10.5-111`. It targets the AMD64 7220 IXR-D3 lab. The pinned NOS image and guest environment are listed in the [transport evidence](srlinux-transports.md).

| Scoped configuration | Native preview |
|---|---|
| Existing Ethernet port admin state | SR Linux interface admin state |
| IPv4 addresses on an untagged routed Ethernet port | Subinterface 0, IPv4 enabled, attached to the default network instance |
| IPv4 static route with a directly connected gateway | A single next-hop group with recursive resolution disabled, referenced by the static route |

Use the native port name `ethernet-1/N` on an existing untagged port in the lab. If the gateway would resolve through a different port or has multiple equally specific interfaces in the input, the compiler rejects the route. Next-hop group names are derived from the route prefix. The lab starts with an unused group name and existing untagged ports. The preview derives egress from the supplied intent. [SR Linux interfaces](https://documentation.nokia.com/srlinux/25-10/books/interfaces/interfaces.html) · [SR Linux network instances and routes](https://documentation.nokia.com/srlinux/25-10/books/config-basics/network-instances.html)

Management ports, breakout ports, interface descriptions, MTU, switching, IPv6, non-default routing instances, routes without gateways, and authoritative mode are outside this profile. The driver reports unsupported requests without returning a partial preview.

## Lab workspace

~~~sh
go build -o bin/netstate ./cmd/netstate
bin/netstate compile --format json -f labs/srlinux/intent/netstate.yaml > bin/srlinux-lab.json
jq -er '.output.previews[0].text' bin/srlinux-lab.json > bin/srlinux-lab.cli
~~~

The fixture uses the default network instance. Connect a client at `192.0.2.10/24` to `ethernet-1/2` and an IPv4 peer at `203.0.113.2/30` to `ethernet-1/1`. The client uses `192.0.2.1` as its gateway. Put `198.51.100.10/32` on the peer and add a return route to `192.0.2.0/24` via `203.0.113.1`. Load the preview in a disposable NOS candidate, validate it, and inspect the resulting static route and egress. [Containerlab SR Linux interface mappings and configuration](https://containerlab.dev/manual/kinds/srl/) · [SR Linux candidate commands](https://documentation.nokia.com/srlinux/25-10/books/system-mgmt/general-operational-commands.html)

From the isolated NOS console after copying the preview into the guest:

~~~sh
sr_cli -d -E private --post-command 'commit validate' < /tmp/srlinux-lab.cli
sr_cli -d -E private -c < /tmp/srlinux-lab.cli
sr_cli -d 'show network-instance default route-table ipv4-unicast prefix 198.51.100.0/24 | as json'
~~~

The pinned NOS accepted candidate validation and commit for the generated file. The route table reported an active static route to `198.51.100.0/24` via `203.0.113.2` on `ethernet-1/1.0`. An invalid route admin-state value was rejected during parsing with exit status 1. Before loading the preview, the independent client probe to `198.51.100.10` failed. After the commit, the same guest-only path returned all three ICMP replies. The QEMU guest had no external network adapter. This evidence covers the emulated profile used in the lab.
