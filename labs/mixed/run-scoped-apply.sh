#!/usr/bin/env bash
set -euo pipefail
umask 077

if [[ ${NETSTATE_MIXED_APPLY_LAB:-} != 1 || ! -e /run/netns/mixed-linux || ! -x /lab/mixed.test ]]; then
    echo 'Run only in the prepared isolated mixed guest. See labs/mixed/README.md.' >&2
    exit 2
fi

cd /lab
out=$(mktemp -d /lab/native-readback.XXXXXXXX)
capture() {
    local phase=$1
    ip netns exec mixed-linux /lab/vtysh -N mixed-linux -c 'show running-config' |
        grep '^ip route ' > "$out/frr-routes-$phase.txt"
    sr_cli -d 'info flat network-instance default static-routes' > "$out/srl-routes-$phase.txt"
    sr_cli -d 'info flat network-instance default next-hop-groups' > "$out/srl-groups-$phase.txt"
    sr_cli -d 'info flat interface ethernet-1/1' > "$out/srl-transit-$phase.txt"
    sr_cli -d 'info flat interface ethernet-1/2' > "$out/srl-lan-$phase.txt"
}

capture before
grep -Fq '198.18.34.0/24' "$out/frr-routes-before.txt"
grep -Fq '198.18.35.0/24' "$out/srl-routes-before.txt"
grep -Fq 'ethernet-1/1 admin-state disable' "$out/srl-transit-before.txt"
ip netns exec mixed-linux env NETSTATE_MIXED_APPLY_LAB=1 \
    /lab/mixed.test -test.run '^TestMixedScopedApply$' -test.v -test.timeout=150s

capture after
cmp "$out/frr-routes-before.txt" "$out/frr-routes-after.txt"
cmp "$out/srl-routes-before.txt" "$out/srl-routes-after.txt"
cmp "$out/srl-groups-before.txt" "$out/srl-groups-after.txt"
cmp "$out/srl-lan-before.txt" "$out/srl-lan-after.txt"
sed 's/ethernet-1\/1 admin-state disable$/ethernet-1\/1 admin-state enable/' "$out/srl-transit-before.txt" |
    cmp - "$out/srl-transit-after.txt"
ip -n mixed-linux -4 route show exact 192.0.2.0/24 |
    grep -F 'via 203.0.113.1 dev transit'
sr_cli -d 'info flat from state network-instance default route-table ipv4-unicast' > "$out/srl-rib.txt"
grep -F 'route 198.51.100.0/24' "$out/srl-rib.txt" | grep ' active true$'

printf 'Native readback preserved both static route configurations and the unrelated SR Linux settings.\n'
printf 'Saved readback in %s and probe results in /lab/mixed-apply-result.json.\n' "$out"
