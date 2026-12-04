# Linux and FRRouting offline rendering

The `linux.frr` driver has one offline profile, `linux-frr` with release `10.5.1-1ubuntu4.1`. The reference run used Ubuntu 26.04 on x86-64, Linux `7.0.0-42-generic`, iproute2 `6.19.0-1ubuntu1.1` and the Ubuntu FRRouting `10.5.1-1ubuntu4.1` package.

| Scoped configuration | Native preview |
|---|---|
| Existing Linux interface admin state and MTU | `link set dev` lines for an iproute2 batch |
| IPv4 addresses in the default routing context | Additive `address add` lines for the same batch |
| IPv4 static route with a directly connected gateway | FRRouting `ip route` configuration with the canonical egress interface |

The compiler emits separate sections for the Linux and FRRouting syntax. It uses existing interface bindings and limits native names to a shared token syntax and the Linux 15-byte name limit. The Linux address command assumes a new address on the interface. An offline preview cannot check the current address, link-specific MTU limits, or whether the gateway is reachable. [ip-link manual](https://man7.org/linux/man-pages/man8/ip-link.8.html) · [ip-address manual](https://man7.org/linux/man-pages/man8/ip-address.8.html) · [FRRouting 10.5 static routes](https://docs.frrouting.org/en/stable-10.5/static.html)

Descriptions, switching, VLANs, IPv6, non-default routing contexts, routes without a gateway, and authoritative mode are outside this profile. The driver reports unsupported requests without returning a partial preview. The supported operation is offline rendering.

The disposable lab starts both transit links down and without IPv4 addresses. It loads the generated iproute2 batches, checks the link and address state, then confirms that FRRouting installs both expected routes via the transit interfaces. Independent ICMP probes cover reachability, VLAN isolation, management access during a transit fault, and restored forwarding. The VLANs and management links are lab setup, separate from the driver preview. [Run the lab with generated configuration](../../labs/open/README.md#check-generated-configuration)
