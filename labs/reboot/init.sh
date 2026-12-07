#!/bin/sh
set -eu

export PATH=/bin:/usr/sbin
umask 077
/bin/busybox mount -t devtmpfs devtmpfs /dev
exec </dev/ttyS0 >/dev/ttyS0 2>&1
/bin/busybox --install -s /bin
mount -t proc proc /proc
mount -t sysfs sysfs /sys
mount -t ext4 /dev/vda /state
trap 'echo LAB_ERROR: Guest stopped before completing the scenario; poweroff -f' EXIT

[ "$(ip-real -o link show | wc -l)" -eq 2 ]
insmod /veth.ko

management_up() {
    ip-real address add 198.18.1.2/30 dev eth0
    ip-real link set eth0 up
}

if [ -f /state/boot-before ]; then
    [ "$(cat /proc/sys/kernel/random/boot_id)" != "$(cat /state/boot-before)" ]
    echo LAB_CONSOLE_AFTER_REBOOT
    read -r action
    [ "$action" = resume ]
    management_up
    unshare -n /mtu after
    echo LAB_RECOVERY_COMPLETE
    read -r action
    [ "$action" = finish ]
    trap - EXIT
    poweroff -f
else
    management_up
    unshare -n /mtu before
    cat /proc/sys/kernel/random/boot_id > /state/boot-before
    sync
    echo LAB_BEFORE_REBOOT
    read -r action
    [ "$action" = reboot ]
    trap - EXIT
    reboot -f
fi
