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
| `netstate version` | Print the build version. `--version` also works. |

## Options

| Option | Commands | Default |
|---|---|---|
| `-f FILE` | `validate`, `compile`, `generate` | `netstate.yaml` |
| `--out DIR` | `compile`, `generate` | Print to standard output only. |
| `--format human\|json` | `init`, `validate`, `compile`, `generate` | `human` |

Put flags before positional arguments, for example `netstate init --format json example`. Run `netstate compile --help` for command help.

## Save a report

```sh
netstate compile -f netstate.yaml --out artifacts
netstate validate -f netstate.yaml --format json
netstate schema > netstate.schema.json
```

Compile reports include desired state, the previews, and their source locations. Previews are offline and provisional. In JSON mode, reports go to standard output. Argument and file-write errors go to standard error in both formats.

`init` and `compile --out` refuse to overwrite existing files. They require a filesystem that supports hard links and create files with owner-only permissions.

## Exit codes

| Code | Meaning |
|---|---|
| `0` | Success. |
| `1` | File operation failed, an internal error occurred, or the command was canceled. |
| `2` | Invalid arguments, invalid workspace, or an unsupported command or rendering capability. |
| `3` | Output already exists. Choose a new path or move the existing files. |
