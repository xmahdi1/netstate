---
title: Adopt a field
description: Review and approve ownership of one observed interface setting.
---

Adoption records which settings NetState can manage and saves the observed starting values. It changes workspace state only. Use a snapshot from the last 15 minutes.

Run steps 1–4 of the [first network workflow](/getting-started/network-workflow/) and stay in the lab shell. The interface MTU is `1400`, and your workspace asks for `1450`.

## Review the field

Open `"$WORKSPACE_DIR/netstate.yaml"`. Add the `management` block under `spec` in your workspace copy.

```yaml
spec:
  sources: [routers.yaml]
  management:
    adopt:
      - device: {name: router-a}
        resource: {kind: Interface, name: transit}
        fields: [mtu]
```

```sh
bin/netstate adopt -f "$WORKSPACE_DIR/netstate.yaml" \
  --snapshot 1 --state-dir "$lab/state" --key-file "$lab/snapshot.key"
```

Expect `router-a Interface/transit.mtu present 1400` and `Preview only.` Check the device, interface, and field. Copy the ID printed after `Adoption`.

## Approve ownership

Replace `PASTE_ID_HERE` with the ID you just reviewed.

```sh
bin/netstate adopt -f "$WORKSPACE_DIR/netstate.yaml" \
  --snapshot 1 --state-dir "$lab/state" --key-file "$lab/snapshot.key" \
  --approve PASTE_ID_HERE
```

Expect `Ownership recorded.`

## Compare with intent

Change `adopt:` to `ownership:` in the same manifest. Keep the device, interface, and field as shown above.

```sh
bin/netstate drift -f "$WORKSPACE_DIR/netstate.yaml" \
  --snapshot 1 --state-dir "$lab/state" --key-file "$lab/snapshot.key"
```

```text
router-a Interface/transit.mtu desired_change
  Observed present 1400
  Desired 1450
```

The drift report now shows an intended change on a field you own. The interface still has MTU `1400`. Stay in the lab shell to [apply the MTU change](/tasks/apply-a-lab-change/), or type `exit` to finish here.
