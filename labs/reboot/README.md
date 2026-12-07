# Router reboot lab

The lab runs a Linux guest with a separate management link and serial console. It reboots the guest after the kernel changes a test interface's MTU and before NetState receives the command result.

## Run it

Use a disposable AMD64 Linux host with these tools installed:

- QEMU with `qemu-system-x86_64` and Linux kernel `7.0.0-42-generic` with its veth module.
- iproute2 `6.19.0`, a static BusyBox, and `jq`.
- `cpio`, `gzip`, `zstd`, `mkfs.ext4`, `ping`, and `modinfo`.

From the repository root:

~~~sh
mkdir -p bin
CGO_ENABLED=0 go build -o bin/netstate ./cmd/netstate
sudo ./labs/reboot/run.sh bin/netstate
~~~

The launcher creates a host network namespace with a single TAP link to the guest. The approved MTU change runs in a separate guest namespace with one veth pair. The VM, network links, and temporary state disk are removed on exit.

## Expected result

| Check | Expected result |
|---|---|
| Before reboot | The management peer can reach the guest. The kernel MTU is `1450` while the operation is still in progress. |
| After reboot, before bringing up management | The serial console responds. The management probe gets no reply. |
| After management returns | The peer can reach the guest again. The fixture's startup settings put the MTU at `1400`. |
| Journal and approval | The original operation is `unknown`, the run is `interrupted`, and the old plan is refused. |

The old enrollment belongs to the previous boot. A fresh enrollment applies to the current boot. Save the original plan and journal, inspect the device from the console, and confirm the new identity before issuing another plan. See the [recovery guide](../../docs/src/content/docs/tasks/recover-a-lab-change.md) and [recorded run](testdata/reboot-result.md).
