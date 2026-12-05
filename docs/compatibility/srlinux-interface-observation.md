# SR Linux interface observation

The `nokia.srlinux` driver reads interface configuration in the pinned 7220 IXR-D3 lab. It uses gNMI `Get` over verified TLS. [Reference image and lab](srlinux-transports.md), [Nokia gNMI Get](https://documentation.nokia.com/srlinux/25-10/books/system-mgmt/gnmi.html#gnmi-get-rpc)

| Field | What you get |
|---|---|
| Admin state | `up` or `down` from the enrolled Ethernet port. |
| IPv4 | Configured prefixes from enabled, untagged routed subinterface 0 in the default network instance. |

The reader verifies the server name, certificate, chassis, and release. A missing field stays unknown. An IPv4 reply without an address list also stays unknown.

## Run the lab test

Use the isolated reference lab and a gNMI account named `netstate-read` with read access. Give the lab server certificate the name `srl-test`.

Configure two ports on the lab device.

```text
set / interface ethernet-1/1 admin-state enable
set / interface ethernet-1/1 subinterface 0 type routed
set / interface ethernet-1/1 subinterface 0 admin-state enable
set / interface ethernet-1/1 subinterface 0 ipv4 admin-state enable
set / interface ethernet-1/1 subinterface 0 ipv4 address 203.0.113.1/30
set / network-instance default interface ethernet-1/1.0
set / interface ethernet-1/2 admin-state disable
set / interface ethernet-1/2 subinterface 0 type routed
set / interface ethernet-1/2 subinterface 0 admin-state enable
set / interface ethernet-1/2 subinterface 0 ipv4 admin-state enable
set / network-instance default interface ethernet-1/2.0
```

Save independent CLI readback from the same device.

```sh
sr_cli -d 'info flat interface ethernet-1/1' > readback-up.txt
sr_cli -d 'info flat interface ethernet-1/2' > readback-down.txt
```

Put the readback files, the self-signed lab certificate `server.pem`, and the password file `reader.pass` in one private directory. Build the test binary.

```sh
mkdir -p bin
go test -c -o bin/srlinux-observation.test ./internal/drivers/srlinux
```

Copy the binary and the lab files to the isolated client. Run the test there.

```sh
NETSTATE_SRLINUX_LAB_DIR=/path/to/lab-files \
NETSTATE_SRLINUX_LAB_ADDRESS=192.0.2.1:57400 \
  ./bin/srlinux-observation.test -test.run '^TestSRLinuxInterfaceObservationLab$' -test.v
```

Use the lab device's management IP and gNMI port for `NETSTATE_SRLINUX_LAB_ADDRESS`. The test passes when the readback matches. With the example above, the first port reports `up` and `203.0.113.1/30`. The second reports `down` with unknown IPv4 state.
