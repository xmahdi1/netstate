---
title: Manage your first network
description: Preview a change, discover one interface, and review the plan with NetState.
---

This walkthrough takes you from a workspace to a saved plan. You'll preview a new MTU, read the current MTU from one Linux interface, and see what the plan does with that information.

## 1. Choose where to run NetState

On a real network, use a laptop, VM, or server that can reach the devices' management addresses. For example, put your laptop on management VLAN 99 at `10.99.0.50`. The router might be at `10.99.0.1` and the switches at `10.99.0.2` and `10.99.0.3`. Staff and guest devices can stay on their own VLANs.

On a Linux management computer, you can check which route it would use to reach a management address. Substitute your router's IP.

```sh
ip route get 10.99.0.1
```

Look for the expected interface after `dev` and the source address after `src`. This checks the route your computer picked. Your device's management service must also be reachable.

The rest of the walkthrough uses a disposable Linux interface. You can run it without a physical router or switch. Build the binary and run the commands below from the repository root. [Quickstart](/getting-started/quickstart/)

## 2. Pick an interface and preview one change

Copy the Linux example so you can edit it freely.

```sh
work=$(mktemp -d)
cp labs/open/intent/*.yaml "$work/"
```

Open `"$work/routers.yaml"`. In the `InterfaceProfile`, replace the first entry under `targets` with this entry. The target's MTU overrides the shared MTU for just `router-a`.

```yaml
    - device: {name: router-a}
      interface: transit
      mtu: 1450
      ipv4: {addresses: [203.0.113.1/30]}
```

The `Device` entry for `router-a` selects the `linux.frr` driver and maps the name `transit` to a Linux interface of the same name.

```sh
bin/netstate validate -f "$work/netstate.yaml"
bin/netstate compile -f "$work/netstate.yaml"
```

Validation prints `Workspace is valid.` In the preview, look for `link set dev transit mtu 1450` under `router-a` and `link set dev transit mtu 1400` under `router-b`. The preview leaves both devices untouched.

## 3. Read the current interface settings

Use a disposable Linux host or VM with `ip`, `unshare`, `jq`, and OpenSSL. The discovery reader checks the local Linux and iproute2 versions. [Linux requirements](/tasks/discover-linux-lab/)

From the repository root, enter a private network namespace. The `work` variable points to the workspace you just copied.

```sh
sudo unshare --net env WORKSPACE_DIR="$work" bash
```

Run the rest of the lab inside that shell. Make a link and record which interface NetState is allowed to read.

```sh
ip link add transit type veth peer name test-peer
ip link set transit mtu 1400 up
ip address add 203.0.113.1/30 dev transit

umask 077
lab=$(mktemp -d)
openssl rand -out "$lab/snapshot.key" 32
fingerprint="$(cat /proc/sys/kernel/random/boot_id):$(stat -Lc '%d:%i' /proc/self/ns/net)"
jq -n --arg fingerprint "$fingerprint" '{
  apiVersion: "netstate.io/lab-enrollment/v1alpha1",
  workspace: "open-lab",
  target: {name: "router-a"},
  fingerprint: $fingerprint,
  feature: "interface",
  resources: [{name:"transit",fields:["adminState","mtu","ipv4"]}]
}' > "$lab/enrollment.json"

bin/netstate discover -f "$WORKSPACE_DIR/netstate.yaml" \
  --target router-a --enrollment "$lab/enrollment.json" \
  --state-dir "$lab/state" --key-file "$lab/snapshot.key"
```

Expect `Snapshot 1 on router-a` and a line showing `Interface/transit.mtu present 1400`. Keep the shell and key file for the next step.

## 4. Review the plan and check drift

```sh
bin/netstate plan -f "$WORKSPACE_DIR/netstate.yaml" \
  --snapshot 1 --state-dir "$lab/state" --key-file "$lab/snapshot.key" \
  --out "$lab/plan.json"

bin/netstate drift -f "$WORKSPACE_DIR/netstate.yaml" \
  --snapshot 1 --state-dir "$lab/state" --key-file "$lab/snapshot.key"
```

The plan prints `Preview only.` and `No changes.` In the drift report, look for these lines.

```text
router-a Interface/transit.mtu unmanaged
  Observed present 1400
  Desired 1450
```

The workspace describes what you want. Discovery shows what's there. The MTU stays unmanaged because this workspace has no ownership claim for that field.

Run `echo "$lab"` to find your saved snapshot and plan. Keep the shell open if you plan to adopt the MTU. When you're done, type `exit` to remove the test namespace and link.

## What to try next

- Continue from the lab shell to claim the MTU and see how drift changes. [Adopt a field](/tasks/adopt-an-interface/)
- Explore another Linux interface or route example. [Linux and FRRouting](/platforms/linux-frr/)
- Preview a routed port and static route for Nokia. [Nokia SR Linux](/platforms/nokia-srlinux/)
- Look up commands and flags. [CLI reference](/reference/cli/)

The public CLI workflow currently ends at review. The apply and recovery commands are tracked in [issue #62](https://github.com/xmahdi1/netstate/issues/62).
