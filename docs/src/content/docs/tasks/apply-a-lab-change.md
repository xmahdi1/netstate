---
title: Apply one lab change
description: Review and approve one MTU change on an isolated Linux interface.
---

This example changes the MTU of a virtual interface from `1400` to `1450`. It runs in a private Linux namespace containing loopback and one veth pair. [Adopt a field](/tasks/adopt-an-interface/) first, then stay in that lab shell.

## Save and review the plan

```sh
bin/netstate plan --for-apply -f "$WORKSPACE_DIR/netstate.yaml" \
  --snapshot 1 --state-dir "$lab/state" --key-file "$lab/snapshot.key" \
  --enrollment "$lab/enrollment.json" --out "$lab/apply.json"
```

Check that the plan lists only `router-a Interface/transit.mtu` with `Before 1400` and `After 1450`. Copy the ID after `Plan` into `PLAN_ID` below. An ordinary preview cannot be applied.

```sh
PLAN_ID=PASTE_ID_HERE
bin/netstate show --id "$PLAN_ID" "$lab/apply.json"
```

## Apply the reviewed change

```sh
bin/netstate apply --allow-lab-write --approve "$PLAN_ID" \
  -f "$WORKSPACE_DIR/netstate.yaml" --enrollment "$lab/enrollment.json" \
  --state-dir "$lab/state" --key-file "$lab/snapshot.key" "$lab/apply.json"
```

NetState rechecks the interface before writing. If the MTU changed since the snapshot, discover it again and review a new plan. Check the `applied` result and confirm the interface MTU.

```sh
ip -j link show dev transit | jq -r '.[0].mtu'
bin/netstate history --workspace open-lab --state-dir "$lab/state" --run 1
```

Expect `1450`. Use the run ID printed by `apply` if it differs from `1`.

## Check that the plan is empty

```sh
bin/netstate discover -f "$WORKSPACE_DIR/netstate.yaml" --target router-a \
  --enrollment "$lab/enrollment.json" --state-dir "$lab/state" --key-file "$lab/snapshot.key"
bin/netstate plan --for-apply -f "$WORKSPACE_DIR/netstate.yaml" \
  --snapshot 2 --state-dir "$lab/state" --key-file "$lab/snapshot.key" \
  --enrollment "$lab/enrollment.json" --out "$lab/replan.json"
```

Expect `No changes.` Use the new snapshot ID if it differs from `2`.

## Verify the run

```sh
bin/netstate verify --run 1 --plan "$lab/apply.json" \
  -f "$WORKSPACE_DIR/netstate.yaml" --enrollment "$lab/enrollment.json" \
  --state-dir "$lab/state" --key-file "$lab/snapshot.key"
```

Use the run ID from `apply` and the workspace used for that plan. The result should look like this.

```text
Run 1  router-a Interface/transit.mtu  pass
  Expected 1450
  Observed 1450 (snapshot 3)
```

A match records `1450` as the starting point for the next change. A different MTU or an unavailable read leaves the last confirmed value in place and returns exit code `5`.

Stay in the same shell to [recover the original MTU](/tasks/recover-a-lab-change/). When you're done, type `exit` to remove the test namespace and interface.

If apply exits with code `5`, inspect the run before doing anything else. [Execution history](/reference/cli/#inspect-an-execution-run)
