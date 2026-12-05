---
title: Review a plan and drift
description: Compare a saved observation with intent and inspect the resulting plan.
---

Follow [Discover a Linux lab interface](/tasks/discover-linux-lab/). Run these commands from the same lab shell, using the snapshot ID printed by `discover`.

## Save a plan

```sh
bin/netstate plan -f labs/open/intent/netstate.yaml \
  --snapshot 1 --state-dir "$lab_dir/state" --key-file "$lab_dir/snapshot.key" \
  --out "$lab_dir/plan.json" --format json > "$lab_dir/plan-review.json"
```

The example workspace has no declared ownership scope, so expect an empty change list. In a workspace with managed fields, the plan shows scoped changes or the reasons they are blocked. A proposal that could affect management reachability stays blocked until that risk can be verified.

## Inspect the saved plan

Get the trusted plan ID from the earlier command output.

```sh
plan_id=$(jq -er .id "$lab_dir/plan-review.json")
bin/netstate show --id "$plan_id" "$lab_dir/plan.json"
```

## Check drift

```sh
bin/netstate drift -f labs/open/intent/netstate.yaml \
  --snapshot 1 --state-dir "$lab_dir/state" --key-file "$lab_dir/snapshot.key"
```

Expect the lab's observed interface fields to be marked `unmanaged`. Discovery saves observations. Ownership requires a separate approval.

| Result | Meaning |
|---|---|
| `desired_change` | An owned field still matches its baseline and differs from intent. |
| `external_drift` | An owned field changed since its baseline. |
| `unmanaged` | The observation has no recorded owner. |
| `unknown` | The snapshot could not confirm the value, or the field was outside its coverage. |

The default observation age limit is 15 minutes. Use `--max-age` to set the limit. Run `discover` again if a snapshot is stale. Review commands read saved state and leave device configuration alone.
