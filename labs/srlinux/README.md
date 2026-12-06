# SR Linux write lab

Use the SR Linux 25.10.5-111 image on an emulated 7220 IXR-D3 in an isolated guest. The client namespace needs a link to the router's management namespace. Use a disposable configuration and a read account and write account with separate credentials.

The fixture uses these settings.

| Setting | Value |
| --- | --- |
| gNMI endpoint | `192.0.2.1:57400` |
| TLS certificate name | `srl-test` |
| Fixture directory | `/lab` with `server.pem`, `reader.pass` and `writer.pass` |
| Read and write accounts | `netstate-read` and `netstate-write` |
| Denied account | `netstate-deny`, read-only, with the fixture password in `writer.pass` |
| Starting ports | `ethernet-1/1` up and `ethernet-1/2` down |
| Existing IPv4 addresses | `198.51.100.1/24`, `203.0.113.1/30`, and `203.0.113.5/30` on untagged routed subinterface 0 of `ethernet-1/1` |
| Existing next-hop groups | `apply-group-one` via `203.0.113.2`, and `apply-group-two` via `203.0.113.6` |

Build the test binary and copy it to `/lab/apply.test` in the guest.

~~~sh
CGO_ENABLED=0 go test -c -o apply.test ./internal/drivers/srlinux
~~~

Run the phases in order from the guest. The create phase enables the spare port, adds an address, and creates the route. The update phase removes the added address and changes the next-hop group. The delete phase removes the route and restores the spare port.

~~~sh
for phase in create update delete; do
  ip netns exec client env NETSTATE_SRLINUX_APPLY_LAB_DIR=/lab \
    NETSTATE_SRLINUX_LAB_ADDRESS=192.0.2.1:57400 NETSTATE_SRLINUX_APPLY_PHASE="$phase" \
    /lab/apply.test -test.run '^TestSRLinuxScopedApplyLab$' -test.v || break
  sr_cli -d 'info flat network-instance default static-routes'
done
~~~

The test prefix is `198.18.35.0/24`. It should use the first group after create, the second group after update, and be absent after delete. Both groups should remain configured. The reference Ethernet profile rejects `/32` interface addresses. The test only changes running configuration.
