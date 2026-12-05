# SR Linux static route observation

The `nokia.srlinux` driver reads configured IPv4 static routes in the default network instance. It uses the same verified gNMI connection as the interface reader. [SR Linux interface lab](srlinux-interface-observation.md), [Nokia static route configuration](https://documentation.nokia.com/srlinux/25-10/books/config-basics/network-instances.html#static-routes)

The reader requests the enrolled prefix and the next-hop group referenced by that route. It covers one IPv4 gateway with recursive resolution disabled. Egress stays unknown because SR Linux resolves it at runtime.

| What the device returns | What NetState reports |
|---|---|
| Configured static route | Destination, default network instance, and supported next hop. The configured values remain present when the route is inactive. |
| Routing table entry only | Unknown static configuration. |
| Missing fields or incomplete read coverage | Unknown for the affected fields. |
| Both lookups confirm an empty result under complete read coverage | Absent. |

SR Linux can return an empty result when the account lacks access. Set `RouteEnrollment.CompleteReadAccess` only after verifying that the account can see both models for every enrolled prefix. Leave it unset for filtered or uncertain access.

## Run the lab test

Use the isolated [interface lab](srlinux-interface-observation.md). Add the following two routes. The first uses a connected gateway. The second uses a gateway with no connected route in the default instance.

```text
set / network-instance default next-hop-groups group lab-routed admin-state enable
set / network-instance default next-hop-groups group lab-routed nexthop 0 ip-address 203.0.113.2
set / network-instance default next-hop-groups group lab-routed nexthop 0 resolve false
set / network-instance default static-routes route 198.18.30.0/24 admin-state enable
set / network-instance default static-routes route 198.18.30.0/24 next-hop-group lab-routed
set / network-instance default next-hop-groups group lab-unresolved admin-state enable
set / network-instance default next-hop-groups group lab-unresolved nexthop 0 ip-address 192.0.2.22
set / network-instance default next-hop-groups group lab-unresolved nexthop 0 resolve false
set / network-instance default static-routes route 198.18.31.0/24 admin-state enable
set / network-instance default static-routes route 198.18.31.0/24 next-hop-group lab-unresolved
```

Set up the `netstate-mask` account with the same lab-only password as `netstate-read`. Use these role rules to test filtered replies.

```text
set / system aaa authorization role netstate-mask services [ gnmi ]
set / system configuration role netstate-mask rule "/" action read
set / system configuration role netstate-mask rule "network-instance default static-routes" action deny
set / system configuration role netstate-mask rule "network-instance default route-table" action deny
set / system aaa authentication user netstate-mask role [ netstate-mask ]
```

Save these files next to `server.pem` and `reader.pass`.

```sh
sr_cli -d 'info flat network-instance default static-routes' > readback-routes.txt
sr_cli -d 'info flat network-instance default next-hop-groups' > readback-groups.txt
sr_cli -d 'info flat from state network-instance default route-table ipv4-unicast' > readback-rib.txt
```

Build the test binary and copy it to the isolated client.

```sh
mkdir -p bin
go test -c -o bin/srlinux-observation.test ./internal/drivers/srlinux
```

Run the check with the same lab address and files as the interface test.

```sh
NETSTATE_SRLINUX_LAB_DIR=/path/to/lab-files \
NETSTATE_SRLINUX_LAB_ADDRESS=192.0.2.1:57400 \
  ./bin/srlinux-observation.test -test.run '^TestSRLinuxStaticRouteObservationLab$' -test.v
```

The test checks the active route, the inactive route, the connected prefix `203.0.113.0/30`, and the unused prefix `198.18.32.0/24`. It also checks that the restricted account leaves hidden routes unknown.
