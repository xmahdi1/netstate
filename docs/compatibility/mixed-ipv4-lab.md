# Mixed IPv4 routing lab evidence

Reproduce the setup with the [mixed routing lab guide](../../labs/mixed/README.md).

The reference run used a QEMU 10.2.1 guest with Linux `7.0.0-42-generic` and no external adapter. Linux used iproute2 `6.19.0-1ubuntu1.1` and FRRouting `10.5.1-1ubuntu4.1` in a separate guest network namespace. The other router ran the pinned SR Linux `25.10.5-111` AMD64 image's NOS in the guest on an emulated 7220 IXR-D3. The native loaders configured both routers from the same offline compile report.

| Phase | Linux client to SR Linux client | SR Linux client to Linux client |
|---|---:|---:|
| Before installing static routes | 0/3 replies | 0/3 replies |
| Both generated routes installed | 3/3 replies | 3/3 replies |
| Linux transit interface down | 0/3 replies | 0/3 replies |
| Transit restored and probes responding | 3/3 replies | 3/3 replies |

During the transit fault both local gateway probes received 3/3 replies. The first SR Linux gateway sample after interface setup and the first remote sample shortly after restoring transit each lost replies before the respective paths settled. These are observations from an emulated lab. Physical ports, optics, hardware forwarding and convergence timing still need separate testing.
