# FRRouting static route observation

The `linux.frr` driver has qualified read-only static route observation for the Ubuntu 26.04 AMD64 package `frr=10.5.1-1ubuntu4.1`. The lab used Linux `7.0.0-42-generic` and iproute2 `6.19.0`.

Trusted local enrollment binds a device to its network namespace, FRR account, daemon executables and Unix socket directory. The reader verifies both daemon peers and their reported FRR version. Each logical route ID is bound to an exact IPv4 prefix in the default routing context.

The reader queries the running configuration for that prefix through FRR's management daemon. The qualified subset is one IPv4 next hop on one explicit native egress interface, with default route options. The driver reports destination, next hop, the inventory binding for the observed egress, and the default routing context. An egress without a matching inventory binding stays unknown. [FRRouting management daemon](https://docs.frrouting.org/en/stable-10.5/mgmtd.html), [FRRouting static route schema](https://github.com/FRRouting/frr/blob/frr-10.5.1/yang/frr-staticd.yang)

Configured values remain present when the route drops out of the kernel table. When the scoped running configuration is empty, the reader checks the exact prefix in Zebra. A routing-table-only entry leaves the configured values unknown. The reader confirms absence when both queries report the prefix missing. Incomplete running configuration leaves fields unknown, and malformed or failed reads return a discovery error. The configuration and routing table queries sample separate views. [FRRouting static routes](https://docs.frrouting.org/en/stable-10.5/static.html), [Zebra exact-prefix query](https://github.com/FRRouting/frr/blob/frr-10.5.1/zebra/zebra_vty.c)

The FRR sockets in this lab use local OS permissions. The NetState adapter issues fixed read commands and exposes scoped resource reads to the driver. This qualification covers the isolated lab and its trusted daemon configuration.

## Lab check

The observation check compared the driver output with independent FRRouting configuration and Linux kernel readback. The configured route matched while its egress was up and after the kernel withdrew it. A route learned from the second router over RIP stayed unknown as a configured static route. An unused prefix was confirmed absent. The lab also verified denial for an unbound route, rejection of a mismatched daemon identity and an error for an unavailable socket.

## Reproduce the observation check

Build the driver test binary and run the observation check on the qualified host. The open lab starts two routers, programs an IPv4 static route, and advertises a different prefix with RIP. The test compares read-only NetState observations with FRRouting configuration and kernel state before and after the static route's egress goes down.

```sh
mkdir -p bin
go test -c -o bin/linuxfrr-observation.test ./internal/drivers/linuxfrr
sudo ./labs/open/run.sh observe bin/linuxfrr-observation.test
```
