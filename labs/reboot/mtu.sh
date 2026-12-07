#!/bin/sh
set -eu

cd /state
ip-real link add transit type veth peer name peer
ip-real link set transit mtu 1400 up
ip-real link set peer up

fingerprint="$(cat /proc/sys/kernel/random/boot_id):$(stat -L -c '%d:%i' /proc/self/ns/net)"
enroll() {
    jq -n --arg fingerprint "$fingerprint" '{
        apiVersion:"netstate.io/lab-enrollment/v1alpha1",
        workspace:"reboot-lab",
        target:{name:"router"},
        fingerprint:$fingerprint,
        feature:"interface",
        resources:[{name:"transit",fields:["mtu"]}]
    }' > "$1"
}

netstate_workspace() {
    command=$1
    shift
    netstate "$command" -f /state/netstate.yaml --state-dir /state/workspace --key-file /state/key "$@"
}

mtu() {
    ip-real -j link show dev transit | jq -er '.[0].mtu'
}

history() {
    netstate history --workspace reboot-lab --state-dir /state/workspace --run 1 --format json
}

if [ "$1" = before ]; then
    head -c 32 /dev/urandom > key
    enroll enrollment.json
    cat > netstate.yaml <<'YAML'
apiVersion: netstate.io/v1alpha1
kind: Workspace
metadata: {name: reboot-lab}
spec:
  sources: [router.yaml]
  management:
    adopt:
      - device: {name: router}
        resource: {kind: Interface, name: transit}
        fields: [mtu]
YAML
    cat > router.yaml <<'YAML'
apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: router}
spec:
  driver: linux.frr
  interfaces: {transit: transit}
---
apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: transit}
spec:
  mtu: 1450
  targets:
    - device: {name: router}
      interface: transit
YAML
    netstate_workspace discover --target router --enrollment enrollment.json
    adoption=$(netstate_workspace adopt --snapshot 1 | awk '$1 == "Adoption" {print $2}')
    netstate_workspace adopt --snapshot 1 --approve "$adoption"
    sed -i 's/^    adopt:/    ownership:/' netstate.yaml
    netstate_workspace plan --for-apply --enrollment enrollment.json --snapshot 1 --out apply.json

    # Pause the reply after the real kernel write. The next boot uses the
    # original iproute2 binary and the persisted journal.
    rm /usr/sbin/ip
    cat > /usr/sbin/ip <<'SH'
#!/bin/sh
set -eu
if [ "$*" = 'link set dev transit mtu 1450' ]; then
    /bin/ip-real "$@"
    touch /state/write-done
    sleep 60
    exit 1
fi
exec /bin/ip-real "$@"
SH
    chmod +x /usr/sbin/ip
    netstate_workspace apply --allow-lab-write --approve "$(jq -er .id apply.json)" \
        --enrollment enrollment.json apply.json > apply.log 2>&1 &
    apply=$!
    for _ in $(seq 1 100); do
        [ ! -f write-done ] || break
        kill -0 "$apply" 2>/dev/null || { cat apply.log >&2; exit 1; }
        sleep 0.1
    done
    [ -f write-done ]
    [ "$(mtu)" = 1450 ]
    kill -0 "$apply" 2>/dev/null
    echo 'PASS: Kernel MTU was 1450 before the write returned.'
else
    [ "$1" = after ]
    [ "$(mtu)" = 1400 ]
    enroll restarted.json
    original_fingerprint=$(jq -er .fingerprint enrollment.json)
    [ "$original_fingerprint" != "$fingerprint" ]
    history | jq -e '.runs[0] | .state == "unfinished" and .prepared and (.operations | length == 1 and .[0].status == "started")' >/dev/null
    echo 'PASS: The started operation survived reboot on disk.'
    refuse_reconciliation() {
        code=0
        netstate_workspace reconcile --run 1 --plan apply.json --confirm-settled \
            --enrollment "$1" > reconcile.log 2>&1 || code=$?
        [ "$code" = 5 ]
        grep -Fq "$2" reconcile.log
    }
    refuse_reconciliation enrollment.json 'could not confirm the enrolled lab interface and namespace'
    refuse_reconciliation restarted.json 'device or interface identity differs'
    code=0
    netstate_workspace apply --allow-lab-write --approve "$(jq -er .id apply.json)" \
        --enrollment restarted.json apply.json > replay.log 2>&1 || code=$?
    [ "$code" = 3 ]
    grep -Fq 'plan inputs changed or the plan expired' replay.log
    netstate history --workspace reboot-lab --state-dir /state/workspace --limit 2 --format json |
        jq -e '.runs | length == 1' >/dev/null
    history | jq -e '.runs[0] | .state == "interrupted" and .prepared and (.finishedAt == null)
        and (.operations | length == 1 and .[0].status == "unknown" and .[0].readbackSnapshot == null)' >/dev/null
    [ "$(mtu)" = 1400 ]
    echo 'PASS: Startup settings restored MTU 1400. Both enrollments were refused for the earlier run.'
    echo 'PASS: Replaying the old plan was refused.'
    echo 'PASS: Journal retained an interrupted run with an unknown operation and no readback.'
fi
