---
title: Recover a lab change
description: Restore a known MTU change or check the outcome of an interrupted write.
---

Use the same Linux shell, workspace, and enrollment as the [lab apply example](/tasks/apply-a-lab-change/). Keep the original plan file.

## Restore the previous MTU

After the lab's successful apply and verification, the interface has MTU `1450`. Use the source run ID and the fresh snapshot ID from `verify`. This example uses run `1` and snapshot `3`.

```sh
bin/netstate rollback --run 1 --plan "$lab/apply.json" --snapshot 3 \
  -f "$WORKSPACE_DIR/netstate.yaml" --enrollment "$lab/enrollment.json" \
  --state-dir "$lab/state" --key-file "$lab/snapshot.key" --out "$lab/recovery.json"
```

Review `Before 1450` and `After 1400`. `rollback` saves the plan without writing to the device. Copy its `Plan` ID and approve that ID in the next command.

```sh
bin/netstate apply --allow-lab-write --approve RECOVERY_ID --source-plan "$lab/apply.json" \
  -f "$WORKSPACE_DIR/netstate.yaml" --enrollment "$lab/enrollment.json" \
  --state-dir "$lab/state" --key-file "$lab/snapshot.key" "$lab/recovery.json"
```

Expect `Recovery of run 1 (recovered)` and exit code `8`. The recovery gets its own run ID. Use that ID to record the restored baseline.

```sh
bin/netstate verify --run 2 --plan "$lab/recovery.json" \
  -f "$WORKSPACE_DIR/netstate.yaml" --enrollment "$lab/enrollment.json" \
  --state-dir "$lab/state" --key-file "$lab/snapshot.key"
```

Expect `pass` with `Observed 1400`.

## Check an interrupted write

If the original run was interrupted, first inspect it. Replace `1` with the run ID you want to inspect.

```sh
bin/netstate history --workspace open-lab --state-dir "$lab/state" --run 1
```

Confirm that the device finished or canceled the earlier request. Then let NetState read the interface again. Use the exact plan file for the interrupted run.

```sh
bin/netstate reconcile --run 1 --plan "$lab/apply.json" --confirm-settled \
  -f "$WORKSPACE_DIR/netstate.yaml" --enrollment "$lab/enrollment.json" \
  --state-dir "$lab/state" --key-file "$lab/snapshot.key"
```

If the fresh MTU matches the original value or the intended value, history shows the readback alongside the original result. The workspace lock is released. Any further change needs a fresh plan and approval. A different value or unavailable read leaves the workspace locked and returns exit code `5`.

## What to do when a run stops

| What you see | Next step |
|---|---|
| Workspace locked | Use `history` to find the unfinished run. If it is interrupted, check its outcome before starting another write. |
| Stale plan | Discover again, review the new plan, and approve its new ID. |
| Earlier operation `applied`, later operation `not_applied` | Read the device again. Plan from the settings that are present now. |
| Operation `unknown` or `partial` | Confirm earlier requests have settled, then use `reconcile` for the supported lab MTU change. If readback cannot establish the result, inspect the device before making another change. |
| Recovery `needs_intervention` | Check the device from the management console. Inspect the recovery run in history and keep its plan file for reconciliation. |

### If the Linux lab rebooted

Use the console to confirm that the management interface is up. Run the MTU check in the namespace that contains the configured interface.

```sh
ip -br address
ip -j link show dev transit | jq -r '.[0].mtu'
```

The lab enrollment is tied to the old boot. When reconciliation reports an identity mismatch, keep the state directory and plan for manual review. Confirm the new device identity and collect fresh observations before planning a new change. The interrupted run stays locked for review.
