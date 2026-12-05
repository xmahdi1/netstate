---
title: Discover a Linux lab interface
description: Save and inspect a read-only observation from an isolated Linux namespace.
---

Build the CLI with the [quickstart](/getting-started/quickstart/). This example uses a disposable Linux host or VM with `ip`, `unshare`, `jq`, and OpenSSL. The qualified interface profile uses kernel `7.0.0-42-generic` and iproute2 `6.19.0`.

## Start the lab

From the repository root, enter a private network namespace.

```sh
sudo unshare --net bash
```

Inside that shell, create a test link and a private snapshot key.

```sh
ip link add transit type veth peer name test-peer
ip link set transit mtu 1400 up
ip address add 203.0.113.1/30 dev transit
umask 077
lab_dir=$(mktemp -d)
openssl rand -out "$lab_dir/snapshot.key" 32
```

## Enroll one interface

The fingerprint binds the enrollment to the namespace where you run discovery. Use the same key file for later discoveries in this state directory.

```sh
fingerprint="$(cat /proc/sys/kernel/random/boot_id):$(stat -Lc '%d:%i' /proc/self/ns/net)"
jq -n --arg fingerprint "$fingerprint" '{
  apiVersion: "netstate.io/lab-enrollment/v1alpha1",
  workspace: "open-lab",
  target: {name: "router-a"},
  fingerprint: $fingerprint,
  feature: "interface",
  resources: [{name:"transit",fields:["adminState","mtu","ipv4"]}]
}' > "$lab_dir/enrollment.json"
```

## Discover and inspect

```sh
bin/netstate discover -f labs/open/intent/netstate.yaml \
  --target router-a --enrollment "$lab_dir/enrollment.json" \
  --state-dir "$lab_dir/state" --key-file "$lab_dir/snapshot.key"
```

On the first run, expect snapshot `1`. Its fields show admin state `up`, MTU `1400`, and address `203.0.113.1/30`. A field the reader cannot confirm is reported as `unknown`.

```sh
bin/netstate show --snapshot 1 --state-dir "$lab_dir/state" \
  --workspace open-lab --key-file "$lab_dir/snapshot.key" --format json
exit
```

Leaving the shell removes the lab namespace and link. The local snapshot stays in the state directory.

You can [review a plan and drift](/tasks/plan-and-drift/) from this snapshot before you exit.

## FRRouting static routes

For route discovery, enter the router's namespace in the [open routing lab](https://github.com/xmahdi1/netstate/tree/main/labs/open). Set `feature` to `static-route` and include `prefix` on each resource. Choose the exact prefix assigned to the logical route name.

Add an `frr` object with the router's VTY `socketDirectory`, trusted `daemonDirectory`, and numeric `daemonUid`. The reader verifies both daemon peers and the FRRouting release. The qualified subset uses FRRouting `10.5.1-1ubuntu4.1`, one directly connected IPv4 gateway, and an explicit egress interface.
