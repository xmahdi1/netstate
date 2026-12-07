#!/usr/bin/env bash
set -euo pipefail

fail() {
    printf 'Router reboot lab: %s\n' "$*" >&2
    exit 1
}

if [[ ${1:-} != --inside ]]; then
    [[ $# == 1 && -x $1 ]] || fail 'Usage: run.sh NETSTATE_BINARY'
    [[ $EUID == 0 ]] || fail 'Run as root on a disposable Linux host.'
    exec unshare --net bash "$(realpath -- "$0")" --inside "$(readlink /proc/self/ns/net)" "$(realpath -- "$1")"
fi

[[ $# == 3 && $2 != "$(readlink /proc/self/ns/net)" ]] || fail 'A private host network namespace is required.'
[[ $(ip -o link show | cut -d: -f2 | tr -d ' ') == lo ]] || fail 'The host namespace must start with loopback only.'

release=7.0.0-42-generic
kernel="/boot/vmlinuz-$release"
qemu=${QEMU_SYSTEM_X86_64:-qemu-system-x86_64}
for tool in "$qemu" ip jq busybox cpio gzip zstd mkfs.ext4 ping ldd modinfo; do
    command -v "$tool" >/dev/null || fail "Missing command $tool."
done
module=$(modinfo -k "$release" -F filename veth) || fail "Install the veth module for $release."
[[ $(uname -m) == x86_64 && -r $kernel && -r $module ]] || fail "Install the AMD64 $release test kernel and veth module."
ip -Version | grep -q '^ip utility, iproute2-6\.19\.0,' || fail 'The lab driver requires iproute2 6.19.0.'

umask 077
scratch=$(mktemp -d)
vm=
cleanup() {
    if [[ -n $vm ]]; then
        kill "$vm" 2>/dev/null || true
        wait "$vm" 2>/dev/null || true
    fi
    rm -rf -- "$scratch"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
lab=$(dirname -- "$(realpath -- "$0")")
root="$scratch/root"
install -d "$root"/{bin,usr/sbin,dev,etc,proc,sys,tmp,state}
install -m 0755 "$3" "$root/bin/netstate"
install -m 0755 "$lab/init.sh" "$root/init"
install -m 0755 "$lab/mtu.sh" "$root/mtu"
install -m 0755 "$(command -v busybox)" "$root/bin/busybox"
ln -s busybox "$root/bin/sh"
install -m 0755 "$(command -v ip)" "$root/bin/ip-real"
ln -s /bin/ip-real "$root/usr/sbin/ip"
install -m 0755 "$(command -v jq)" "$root/bin/jq"
# Copy the host loader and libraries required by iproute2 and jq.
ldd "$(command -v ip)" "$(command -v jq)" |
    awk '$1 ~ /^\// && $2 ~ /^\(0x/ {print $1} $2 == "=>" && $3 ~ /^\// {print $3}' |
    sort -u | while IFS= read -r library; do
        install -D -m 0755 "$library" "$root$library"
    done
zstd -dc -- "$module" > "$root/veth.ko"
(
    cd -- "$root"
    find . -print0 | cpio --null -o -H newc --quiet | gzip -1
) > "$scratch/guest.cpio.gz"
truncate -s 64M "$scratch/state.ext4"
mkfs.ext4 -q -F "$scratch/state.ext4"

ip tuntap add dev lab-mgmt mode tap
ip address add 198.18.1.1/30 dev lab-mgmt
ip link set lab-mgmt up
mkfifo "$scratch/serial.in"
exec 3<>"$scratch/serial.in"
: > "$scratch/serial.log"
"$qemu" -no-user-config -nodefaults -machine q35 -accel tcg -m 512 \
    -display none -monitor none -serial stdio \
    -kernel "$kernel" -initrd "$scratch/guest.cpio.gz" \
    -append 'console=ttyS0 rdinit=/init quiet' \
    -drive "file=$scratch/state.ext4,format=raw,if=virtio" \
    -netdev tap,id=mgmt,ifname=lab-mgmt,script=no,downscript=no \
    -device virtio-net-pci,netdev=mgmt <&3 >"$scratch/serial.log" 2>&1 &
vm=$!

wait_marker() {
    local marker=$1 timeout=$2
    local end=$((SECONDS + timeout))
    while ! grep -Fxq "$marker" <(tr -d '\r' < "$scratch/serial.log"); do
        if ! kill -0 "$vm" 2>/dev/null || grep -q '^LAB_ERROR' "$scratch/serial.log" || (( SECONDS >= end )); then
            tail -n 40 "$scratch/serial.log" >&2
            fail "Console did not reach $marker."
        fi
        sleep 0.1
    done
}

management_probe() {
    ping -n -I lab-mgmt -c 1 -W 1 198.18.1.2 >/dev/null
}

wait_marker LAB_BEFORE_REBOOT 90
management_probe || fail 'The separate management path was unreachable before reboot.'
printf 'PASS: Management answered before reboot.\n'
printf 'reboot\n' >&3

wait_marker LAB_CONSOLE_AFTER_REBOOT 90
probe_status=0
management_probe || probe_status=$?
[[ $probe_status == 1 ]] || fail 'Expected loss of management while the guest network was down.'
printf 'PASS: Serial console answered after reboot while management was down.\n'
printf 'resume\n' >&3

wait_marker LAB_RECOVERY_COMPLETE 60
management_probe || fail 'Management did not recover.'
printf 'PASS: Management answered after recovery.\n'
tr -d '\r' < "$scratch/serial.log" | grep '^PASS:'
printf 'finish\n' >&3
end=$((SECONDS + 15))
while kill -0 "$vm" 2>/dev/null; do
    (( SECONDS < end )) || fail 'The guest did not shut down.'
    sleep 0.1
done
wait "$vm"
vm=
