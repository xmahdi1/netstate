# Linux interface observation

The `linux.frr` driver has qualified read-only interface observation for the `linux-netns` profile with kernel `7.0.0-42-generic` and iproute2 `6.19.0`. The lab used the Ubuntu 26.04 AMD64 package `iproute2=6.19.0-1ubuntu1.1`. Discovery matches the combined kernel and iproute2 release.

The session is bound to an enrolled device, a trusted `ip` executable, and a fingerprint derived from the Linux boot ID and network namespace identity. It checks the namespace before running each command. Native reads use `ip -json link show dev NAME` or `ip -json address show dev NAME` for explicitly bound interfaces. An address read includes the interface record even when it has zero IPv4 addresses. [ip(8)](https://man7.org/linux/man-pages/man8/ip.8.html), [ip-address(8)](https://man7.org/linux/man-pages/man8/ip-address.8.html)

| Field | Observation |
|---|---|
| Administrative state | The kernel `UP` flag determines administrative state independently of carrier. |
| MTU | The reported interface MTU within the canonical model's supported range. |
| IPv4 addresses | Static addresses and prefix lengths in the default routing context, sorted by address. |

An empty IPv4 address set is confirmed only when the interface record includes its address list. Missing fields are unknown. IPv4 state also remains unknown for dynamic or peer addresses and interfaces with a reported master. A failed native read produces a discovery error. This profile covers interface reads through the internal discovery service.

## Lab check

Run on the qualified Linux profile from an account that can create a network namespace and a veth pair. The test creates a fresh network namespace, checks empty and populated interface state against independent Go kernel readback, and verifies that unbound resources and a mismatched namespace are rejected. The namespace and its links are removed when the test subprocess exits.

```sh
NETSTATE_LINUX_INTERFACE_LAB=1 go test -count=1 -v ./internal/drivers/linuxfrr -run '^TestLinuxInterfaceObservationLab$'
```
