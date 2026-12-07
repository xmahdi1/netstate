#!/usr/bin/env bash
set -euo pipefail

fail() {
    printf 'Open lab: %s\n' "$*" >&2
    exit 1
}

if [[ ${1:-} != --inside ]]; then
    mode=${1:-test}
    input=
    case "$mode" in
        test|shell) [[ $# -le 1 ]] || fail 'Usage: run.sh [test|shell|render REPORT|observe TEST_BINARY|apply TEST_BINARY|prune TEST_BINARY|assert TEST_BINARY]' ;;
        render)
            [[ $# -eq 2 && -f $2 ]] || fail 'Usage: run.sh render REPORT'
            input=$(realpath -- "$2")
            ;;
        observe|apply|prune|assert)
            [[ $# -eq 2 && -f $2 && -x $2 ]] || fail "Usage: run.sh $mode TEST_BINARY"
            input=$(realpath -- "$2")
            ;;
        *) fail 'Usage: run.sh [test|shell|render REPORT|observe TEST_BINARY|apply TEST_BINARY|prune TEST_BINARY|assert TEST_BINARY]' ;;
    esac
    [[ $EUID -eq 0 ]] || fail 'Run as root on the disposable Linux lab host.'
    [[ $mode != shell || -t 0 ]] || fail 'Shell mode requires a terminal.'
    script=$(readlink -f -- "${BASH_SOURCE[0]}")
    exec unshare --mount --net --pid --fork --mount-proc --kill-child --propagation private \
        bash "$script" --inside "$mode" "$(readlink /proc/self/ns/net)" "$(readlink /proc/self/ns/mnt)" "$input"
fi

# Check isolation before touching interfaces or runtime directories.
[[ $# -eq 5 && $$ -eq 1 && $3 != "$(readlink /proc/self/ns/net)" &&
    $4 != "$(readlink /proc/self/ns/mnt)" ]] || fail 'Network, PID and mount isolation are required.'
[[ $(ip -o link show | cut -d: -f2 | tr -d ' ') == lo ]] || fail 'The lab namespace must begin with loopback only.'
trap 'exit 130' INT
trap 'exit 143' TERM
umask 077

export PATH="/usr/lib/frr:$PATH"
for dependency in ip bridge ping sysctl timeout zebra mgmtd staticd vtysh; do
    command -v "$dependency" >/dev/null || fail "Missing dependency: $dependency"
done
if [[ $2 == render ]]; then
    command -v jq >/dev/null || fail 'The render check requires jq.'
fi
if [[ $2 == observe ]]; then
    command -v ripd >/dev/null || fail 'The observation check requires ripd.'
fi
if [[ ! -d /etc/frr || ! -d /var/lib/frr ]] || ! getent passwd frr >/dev/null; then
    fail 'Install the FRRouting package with its service account and directories.'
fi

# Hide host sockets, named namespaces and FRR runtime files.
mount -t tmpfs -o mode=0755,nosuid,nodev,size=16m tmpfs /run
mount -t tmpfs -o mode=1777,nosuid,nodev,size=16m tmpfs /var/tmp
for directory in /etc/frr /etc/netns /var/log/frr; do
    if [[ -d $directory ]]; then
        mount -t tmpfs -o mode=0755,nosuid,nodev,size=4m tmpfs "$directory"
    fi
done
install -d -m 0755 /run/frr
install -d -o frr -g frr -m 0750 /run/frr-state
mount --bind /run/frr-state /var/lib/frr

make_link() {
    local left=$1 left_if=$2 right=$3 right_if=$4
    ip link add left-end type veth peer name right-end
    ip link set left-end netns "$left" name "$left_if"
    ip link set right-end netns "$right" name "$right_if"
    ip -n "$left" link set "$left_if" up
    ip -n "$right" link set "$right_if" up
}

address() {
    ip -n "$1" -4 addr add "$3" dev "$2"
}

ping_from() {
    ip netns exec "$1" ping -4 -n -q -c 1 -W 1 -w 2 "$2"
}

expect_blocked() {
    local status=0
    ping_from "$1" "$2" >/dev/null 2>&1 || status=$?
    [[ $status -eq 1 ]] || fail "$1 to $2: expected no ping reply, got exit status $status"
}

wait_for() {
    local attempt
    for ((attempt=0; attempt<50; attempt++)); do
        if "$@"; then
            return
        fi
        sleep 0.1
    done
    return 1
}

frr_cli() {
    local router=$1
    shift
    ip netns exec "$router" timeout 5s vtysh -N "$router" "$@"
}

start_frr() {
    local router=$1 daemon pid
    local -a daemons=(mgmtd zebra staticd)
    if [[ $2 == observe ]]; then
        daemons+=(ripd)
    fi
    install -d -o frr -g frr -m 0750 "/run/frr/$router"
    install -d -m 0755 "/etc/frr/$router"
    install -m 0644 /dev/null "/etc/frr/$router/vtysh.conf"
    install -m 0644 /dev/null "/etc/frr/$router/frr.conf"
    for daemon in "${daemons[@]}"; do
        ip netns exec "$router" "$daemon" -N "$router" -P 0 --limit-fds 256 --log stdout \
            >"/run/frr/$router/$daemon.log" 2>&1 &
        pid=$!
        if ! wait_for test -S "/run/frr/$router/$daemon.vty" || ! kill -0 "$pid"; then
            cat "/run/frr/$router/$daemon.log" >&2
            fail "$daemon failed to start on $router"
        fi
    done
}

has_static_route() {
    local router=$1 prefix=$2 next_hop=$3
    ip -n "$router" -4 route show exact "$prefix" | grep -q -F "via $next_hop dev transit "
}

wait_for_routes() {
    wait_for has_static_route router-a 198.51.100.0/24 203.0.113.2 || fail 'Router A did not install its static route.'
    wait_for has_static_route router-b 192.0.2.0/24 203.0.113.1 || fail 'Router B did not install its static route.'
}

load_rendered_preview() {
    local router=$1 address=$2 destination=$3 next_hop=$4 report=$5 preview expected routes
    local -a lines
    preview=$(jq -er --arg router "$router" '
        select(.output.provisional == true and .output.applicable == false)
        | [.output.previews[] | select(.driver == "linux.frr" and .device.workspace == "open-lab" and .device.name == $router)]
        | select(length == 1) | .[0].text
    ' "$report") || fail "No offline Linux/FRR preview for $router."
    # Accept only the commands for this lab fixture before passing data to either native loader.
    printf -v expected '# iproute2 batch\nlink set dev transit up\nlink set dev transit mtu 1400\naddress add %s dev transit\n# FRRouting configuration\nip route %s %s transit' \
        "$address" "$destination" "$next_hop"
    [[ $preview == "$expected" ]] || fail "Unexpected rendered commands for $router."
    mapfile -t lines <<< "$preview"
    printf '%s\n' "${lines[@]:1:3}" | ip -n "$router" -batch -
    routes="/run/frr/$router/rendered.conf"
    printf '%s\n' "${lines[5]}" >"$routes"
    frr_cli "$router" -f "$routes"
    ip -n "$router" -j link show dev transit |
        jq -e '.[0] | .mtu == 1400 and (.flags | index("UP") != null)' >/dev/null
    ip -n "$router" -4 -j address show dev transit | jq -e --arg address "$address" '
        any(.[0].addr_info[]; "\(.local)/\(.prefixlen)" == $address)
    ' >/dev/null
}

for node in client-a guest switch router-a router-b client-b operator; do
    ip netns add "$node"
    ip -n "$node" link set lo up
done

make_link client-a eth0 switch client
make_link guest eth0 switch guest
make_link router-a lan switch trunk
make_link router-a transit router-b transit
make_link client-b eth0 router-b lan
make_link operator mgmt-a router-a mgmt
make_link operator mgmt-b router-b mgmt

ip -n switch link add br0 type bridge vlan_filtering 1 vlan_default_pvid 0
for port in client guest trunk; do
    ip -n switch link set "$port" master br0
done
ip -n switch link set br0 up
bridge -n switch vlan add dev client vid 10 pvid untagged
bridge -n switch vlan add dev guest vid 20 pvid untagged
bridge -n switch vlan add dev trunk vid 10

ip -n router-a link add link lan name lan.10 type vlan id 10
ip -n router-a link set lan.10 up
address router-a lan.10 192.0.2.1/24
address router-b lan 198.51.100.1/24
if [[ $2 == render ]]; then
    ip -n router-a link set dev transit down
    ip -n router-b link set dev transit down
else
    address router-a transit 203.0.113.1/30
    address router-b transit 203.0.113.2/30
fi
address client-a eth0 192.0.2.10/24
address guest eth0 192.0.2.20/24
address client-b eth0 198.51.100.10/24
ip -n client-a route add 198.51.100.0/24 via 192.0.2.1
ip -n guest route add 198.51.100.0/24 via 192.0.2.1
ip -n client-b route add 192.0.2.0/24 via 198.51.100.1

address operator mgmt-a 198.18.1.1/30
address router-a mgmt 198.18.1.2/30
address operator mgmt-b 198.18.2.1/30
address router-b mgmt 198.18.2.2/30
for router in router-a router-b; do
    ip netns exec "$router" sysctl -q -w net.ipv4.ip_forward=1
    start_frr "$router" "$2"
done

expect_blocked client-a 198.51.100.10
if [[ $2 == render ]]; then
    load_rendered_preview router-a 203.0.113.1/30 198.51.100.0/24 203.0.113.2 "$5"
    load_rendered_preview router-b 203.0.113.2/30 192.0.2.0/24 203.0.113.1 "$5"
elif [[ $2 == observe ]]; then
    frr_cli router-a -c 'configure terminal' -c 'ip route 198.51.100.0/24 203.0.113.2 transit'
    ip -n router-b link add advertised type dummy
    ip -n router-b address add 198.18.30.1/24 dev advertised
    ip -n router-b link set dev advertised up
    frr_cli router-a -c 'configure terminal' -c 'router rip' -c 'network transit'
    frr_cli router-b -c 'configure terminal' -c 'router rip' -c 'network transit' -c 'redistribute connected'
    wait_for has_static_route router-a 198.51.100.0/24 203.0.113.2 || fail 'Router A did not install its static route.'
    for phase in active inactive; do
        if [[ $phase == inactive ]]; then
            ip -n router-a link set dev transit down
        fi
        ip netns exec router-a env NETSTATE_FRR_OBSERVATION_SOCKET_DIR=/run/frr/router-a NETSTATE_FRR_OBSERVATION_PHASE="$phase" \
            "$5" -test.run '^TestFRRStaticRouteObservationLab$' -test.timeout=50s -test.v
    done
    exit
elif [[ $2 == apply ]]; then
    address router-a transit 203.0.113.5/30
    address router-b transit 203.0.113.6/30
    frr_cli router-a -c 'configure terminal' -c 'ip route 198.51.100.0/24 203.0.113.2 transit'
    frr_cli router-b -c 'configure terminal' -c 'ip route 192.0.2.0/24 203.0.113.1 transit'
    wait_for_routes
    ip netns exec router-a env NETSTATE_FRR_APPLY_SOCKET_DIR=/run/frr/router-a NETSTATE_FRR_APPLY_OUTER_NET="$3" \
        "$5" -test.run '^TestFRRStaticRouteApplyLab$' -test.timeout=50s -test.v
    wait_for_routes
    ping_from client-a 198.51.100.10 >/dev/null || fail 'The existing data path changed during the route test.'
    ping_from operator 198.18.1.2 >/dev/null || fail 'Management path to router A failed.'
    exit
elif [[ $2 == prune ]]; then
    frr_cli router-a -c 'configure terminal' -c 'ip route 198.51.100.0/24 203.0.113.2 transit' \
        -c 'ip route 198.51.102.0/24 203.0.113.2 transit'
    frr_cli router-b -c 'configure terminal' -c 'ip route 192.0.2.0/24 203.0.113.1 transit'
    wait_for_routes
    wait_for has_static_route router-a 198.51.102.0/24 203.0.113.2 || fail 'The prune fixture route is missing.'
    ping_from client-a 198.51.100.10 >/dev/null || fail 'Client forwarding must work before prune.'
    ping_from operator 198.18.1.2 >/dev/null || fail 'Management must be reachable before prune.'
    ip netns exec router-a env NETSTATE_FRR_PRUNE_OUTER_NET="$3" \
        "$5" -test.run '^TestBoundedRoutePrune$' -test.timeout=50s -test.v
    [[ -z $(ip -n router-a -4 route show exact 198.51.102.0/24) ]] || fail 'Pruned route is still installed.'
    wait_for_routes
    ping_from client-a 198.51.100.10 >/dev/null || fail 'Client forwarding changed during prune.'
    ping_from operator 198.18.1.2 >/dev/null || fail 'Management path changed during prune.'
    printf 'PASS: Exact kernel route removed. Existing forwarding and management stayed reachable.\n'
    exit
else
    frr_cli router-a -c 'configure terminal' -c 'ip route 198.51.100.0/24 203.0.113.2'
    frr_cli router-b -c 'configure terminal' -c 'ip route 192.0.2.0/24 203.0.113.1'
fi
wait_for_routes
if [[ $2 == assert ]]; then
    for phase in reachable blocked restored; do
        case "$phase" in
            blocked) ip -n router-a -4 route add blackhole 198.51.100.10/32 ;;
            restored) ip -n router-a -4 route del blackhole 198.51.100.10/32 ;;
        esac
        NETSTATE_ASSERTION_PHASE="$phase" NETSTATE_ASSERTION_OUTER_NET="$3" \
            "$5" -test.run '^TestNetworkAssertionsLab$' -test.timeout=20s -test.v
    done
    exit
fi
if [[ $2 == render ]]; then
    printf 'PASS: Both routers accepted the generated Linux interface and FRRouting configuration.\n'
fi
ping_from client-a 198.51.100.10 >/dev/null || fail 'Client A could not reach client B.'
ping_from client-b 192.0.2.10 >/dev/null || fail 'Client B could not reach client A.'
printf 'PASS: FRR routes carry traffic in both directions.\n'

expect_blocked guest 198.51.100.10
bridge -n switch vlan del dev guest vid 20
bridge -n switch vlan add dev guest vid 10 pvid untagged
ping_from guest 198.51.100.10 >/dev/null || fail 'The guest probe failed on the permitted VLAN.'
bridge -n switch vlan del dev guest vid 10
bridge -n switch vlan add dev guest vid 20 pvid untagged
expect_blocked guest 198.51.100.10
printf 'PASS: VLAN isolation blocks the guest, with a successful same-path control.\n'

ip -n router-a link set transit down
expect_blocked client-a 198.51.100.10
ping_from operator 198.18.1.2 >/dev/null || fail 'Management path to router A failed.'
ping_from operator 198.18.2.2 >/dev/null || fail 'Management path to router B failed.'
ip -n router-a link set transit up
wait_for_routes
ping_from client-a 198.51.100.10 >/dev/null || fail 'Traffic did not recover after restoring the transit link.'
printf 'PASS: Management stays reachable during a transit fault and client traffic recovers.\n'

if [[ $2 == shell ]]; then
    printf 'Inside the open lab. Exit this shell to tear it down.\n'
    HISTFILE=/dev/null PS1='netstate-lab# ' bash --noprofile --norc -i
fi
