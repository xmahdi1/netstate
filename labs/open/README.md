# Linux and FRRouting lab

This lab checks Linux VLAN isolation and IPv4 forwarding through two FRRouting routers. All links are created between disposable Linux network namespaces. The default test mode runs without the NetState binary or device credentials.

## Prerequisites

Use a disposable Linux host or VM with root access and support for network namespaces, veth pairs, Linux bridges and VLAN tagging. Install FRRouting, iproute2, iputils-ping, procps and util-linux. The lab was verified on Ubuntu 26.04, x86-64, with the Ubuntu FRRouting package `10.5.1-1ubuntu4.1`. Record the versions you run with.

~~~sh
uname -r
dpkg-query -W frr iproute2 iputils-ping procps util-linux
sudo ./labs/open/run.sh test
~~~

Installation packages are available from the [Ubuntu package archive](https://packages.ubuntu.com/en/resolute/frr). Running the lab with dependencies present requires no external network.

## Topology

~~~text
client-a (access VLAN 10) ──┐
                           switch ── tagged VLAN 10 ── router-a ── router-b ── client-b
guest    (access VLAN 20) ──┘                               │           │
                                                           └─ operator ─┘
~~~

| Network | Endpoints |
|---|---|
| Client A LAN | `192.0.2.0/24`, gateway `192.0.2.1`, client `192.0.2.10` |
| Guest control | `192.0.2.20/24`, initially on VLAN 20 without a path to the gateway |
| Router transit | `203.0.113.0/30`, routers `.1` and `.2` |
| Client B LAN | `198.51.100.0/24`, gateway `198.51.100.1`, client `198.51.100.10` |
| Management | `198.18.1.0/30` from operator to router A and `198.18.2.0/30` to router B, router addresses `.2` |

Linux supplies interfaces, VLAN membership and IP addresses. FRRouting supplies the transit routes for the remote LANs. Management uses separate veth links. [Linux bridge documentation](https://docs.kernel.org/networking/bridge.html) · [FRRouting static routes](https://docs.frrouting.org/en/stable-10.5/static.html)

The script uses kernel route inspection and ICMP probes from client namespaces. It checks that traffic is blocked before the static routes are added and passes in both directions after they are installed. It temporarily moves the guest to VLAN 10 to prove that the same probe can pass, then restores VLAN 20 and verifies isolation. A transit link failure cuts client traffic while the operator still reaches both routers. The final probe checks recovery after the link is restored.

## Check generated configuration

The checked-in workspace configures the two transit interfaces and routes. It builds on the same isolated topology and requires `jq` in addition to the lab dependencies.

~~~sh
go build -o bin/netstate ./cmd/netstate
bin/netstate compile --format json -f labs/open/intent/netstate.yaml > bin/open-lab.json
sudo ./labs/open/run.sh render bin/open-lab.json
~~~

The lab checks that the report contains exactly the expected native lines for the two routers before sending them to iproute2 and FRRouting. It then verifies the resulting interface state, routes, and forwarding. NetState compiles the report offline. The lab owns all configuration changes inside its disposable namespaces.

## Test static route changes

~~~sh
lab_dir=$(mktemp -d)
go test -c -o "$lab_dir/frr.test" ./internal/drivers/linuxfrr
sudo ./labs/open/run.sh apply "$lab_dir/frr.test"
rm "$lab_dir/frr.test"
rmdir "$lab_dir"
~~~

The test creates, changes, and removes one IPv4 route. It checks the running configuration and kernel route after each change. The script also verifies the existing client and operator paths.

## Test bounded route pruning

~~~sh
lab_dir=$(mktemp -d)
go test -c -o "$lab_dir/open.test" ./labs/open
sudo ./labs/open/run.sh prune "$lab_dir/open.test"
rm "$lab_dir/open.test"
rmdir "$lab_dir"
~~~

The test enrolls one IPv4 prefix in the lab router's default routing table. It refuses to delete the route when observations are incomplete, ownership is missing, or a dependent route is present. After approval, it checks that exactly one route is gone and that forwarding to the other LAN still works.

This capability is registered inside the test. See the [recorded run](testdata/bounded-route-prune.md).

## Test network assertions

~~~sh
lab_dir=$(mktemp -d)
go test -c -o "$lab_dir/assertion.test" ./internal/assertion
sudo ./labs/open/run.sh assert "$lab_dir/assertion.test"
rm "$lab_dir/assertion.test"
rmdir "$lab_dir"
~~~

The test checks client traffic, the separate operator path, the installed route, and the client's neighbor entry. A temporary discard route blocks client traffic while both control probes still pass. The final phase verifies that removing the discard route restores the path.

## Inspect and clean up

~~~sh
sudo ./labs/open/run.sh shell

# These commands run from the lab shell.
ip -n router-a -4 route show
ip netns exec router-a vtysh -N router-a -c 'show ip route'
ip netns exec operator ping -n -c 1 198.18.1.2
exit
~~~

The lab shell provides console access to each router independently of the data and management links. To recover the transit link within the lab, run `ip -n router-a link set transit up` and repeat the probes.

Exiting the shell, completing the test, or terminating the launcher tears down the lab. FRR instances run inside the child PID namespace. Named namespaces, configuration and runtime files use private mounts. The entry network namespace has only loopback, and all test links are created there or in child namespaces. Rerunning the lab creates fresh routers and clients.
