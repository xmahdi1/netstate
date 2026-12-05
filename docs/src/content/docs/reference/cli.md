---
title: CLI reference
description: NetState commands, flags, output, and exit codes.
---

The examples use the `netstate` executable. If you built it in the repository as shown in [Getting started](/getting-started/quickstart/), use `bin/netstate`.

| Command | What it does |
|---|---|
| `netstate init [path]` | Create `netstate.yaml` and `device.yaml` in `path`. The default is the current directory. |
| `netstate validate [-f FILE]` | Check workspace files and references. Prints `Workspace is valid.` on success. |
| `netstate compile [-f FILE] [--out DIR]` | Print provisional, offline config previews. `--out` also writes `DIR/compile.json`. |
| `netstate generate` | Same as `compile`, with the same options. |
| `netstate schema` | Print the JSON Schema for one intent document. |
| `netstate discover --target NAME --enrollment FILE --state-dir DIR --key-file FILE` | Read a local Linux lab target and save an encrypted snapshot. |
| `netstate plan --snapshot ID --state-dir DIR --key-file FILE` | Compare saved observations with intent. Use `--out FILE` to save a preview. |
| `netstate drift --snapshot ID --state-dir DIR --key-file FILE` | Compare saved observations with ownership and desired state. |
| `netstate show --id ID FILE` | Verify and display a saved plan. |
| `netstate show --snapshot ID` | Read a saved observation from existing workspace state. |
| `netstate version` | Print the build version. `--version` also works. |

## Options

| Option | Commands | Default |
|---|---|---|
| `-f FILE` | `validate`, `compile`, `generate`, `discover`, `plan`, `drift` | `netstate.yaml` |
| `--out DIR` | `compile`, `generate` | Print to standard output only. |
| `--out FILE` | `plan` | Print the preview without saving a file. |
| `--max-age DURATION` | `plan`, `drift` | `15m` |
| `--format human\|json` | All commands above except `schema` and `version` | `human` |

Put flags before positional arguments, for example `netstate init --format json example`. Run `netstate compile --help` for command help.

## Save a report

```sh
netstate compile -f netstate.yaml --out artifacts
netstate validate -f netstate.yaml --format json
netstate schema > netstate.schema.json
```

Compile reports include desired state, the previews, and their source locations. Previews are offline and provisional. In JSON mode, reports go to standard output. Argument and file-write errors go to standard error in both formats.

`init` and `compile --out` refuse to overwrite existing files. They require a filesystem that supports hard links and create files with owner-only permissions.

## Inspect a saved plan or snapshot

Use the plan ID from a trusted record or review decision.

```sh
netstate show --id "$PLAN_ID" plan.json
netstate show --format json --id "$PLAN_ID" plan.json
```

The view lists changes, risks, and blockers. An expired plan remains readable and returns exit code `3`.

To inspect an existing snapshot on Linux, provide its ID, state directory, workspace name, and the 32-byte private key file used to save it.

```sh
netstate show --snapshot 1 --state-dir ./state --workspace lab --key-file ./snapshot.key
```

The view shows the capture time and each field's state. An `unknown` field needs a fresh observation. The key file must belong to you and have no group or other permissions.

See [Discover a Linux lab interface](/tasks/discover-linux-lab/) to create a snapshot. `discover` accepts one target and one feature per run.

See [Review a plan and drift](/tasks/plan-and-drift/) for examples of `plan`, `show`, and `drift` together. Repeat `--snapshot` for multiple snapshots with different fields.

## Exit codes

| Code | Meaning |
|---|---|
| `0` | Success. |
| `1` | File operation failed, an internal error occurred, or the command was canceled. |
| `2` | Invalid arguments, invalid workspace, or an unsupported command or rendering capability. |
| `3` | Output exists, a plan is blocked, expired, or changed, a snapshot is missing or stale, or discovery found a mismatched identity or release. |
