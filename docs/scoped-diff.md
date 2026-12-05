# Scoped diff

The planner compares canonical intent with saved observations. It returns field changes for review. It reads workspace state and sends no commands to devices.

## Set the scope

Declare the fields you want to manage. For example, scope the diff to the MTU on one port.

```yaml
management:
  mode: scoped
  deletion: preserve
  ownership:
    - device: {name: edge-a}
      resource: {kind: Interface, name: uplink}
      fields: [mtu]
```

In the calling service, pass this canonical workspace and the current snapshot IDs to `planner.DiffScoped`. Use the same key provider that saved the snapshots. [Local workspace state](state.md)

## Read the result

| What the planner finds | Result |
|---|---|
| Current and desired values match | No change. |
| A desired field is confirmed absent | Propose creation within the declared scope. |
| An owned field differs from desired state | Propose an update if the current value still matches its adoption baseline. |
| An owned field is omitted from intent | Preserve it unless a separate deletion was requested. |
| A requested field is unknown or has drifted | Return a blocker and no changes. |

For example, if the approved baseline and current MTU are both `1400`, a desired MTU of `1500` produces an `update`. The diff shows `1400` before and `1500` after. Other fields on that port stay outside the diff.

To propose removal, set `deletion: explicit` and pass the exact omitted field in `ScopedRequest.Delete`. Removal requires saved ownership and a matching baseline.

## Run the checks

```sh
go test -count=1 -v ./internal/planner -run '^TestScopedDiff'
```

The fixtures cover create, update, and delete previews, equal values, unrelated fields, and missing observations.
