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
| `netstate adopt --snapshot ID --state-dir DIR --key-file FILE` | Preview ownership for fields listed in `management.adopt`. Pass `--approve ID` to record it. |
| `netstate plan --snapshot ID --state-dir DIR --key-file FILE` | Compare saved observations with intent. Use `--out FILE` to save a preview. |
| `netstate plan --for-apply --enrollment FILE --out FILE` | Prepare an execution plan for one adopted Linux lab MTU. Also pass the workspace, snapshot, state directory, and key. |
| `netstate apply --allow-lab-write --approve ID [options] FILE` | Apply an exact reviewed Linux lab plan. Pass the same workspace, enrollment, state directory, and key. |
| `netstate verify --run ID --plan FILE [options]` | Read back a finished lab MTU change and record the result. Pass the workspace, enrollment, state directory, and key used by the run. |
| `netstate rollback --run ID --plan FILE --snapshot ID --out FILE` | Prepare a recovery plan using the original plan and a fresh snapshot. Apply it separately with `--source-plan FILE` and its own approval ID. |
| `netstate reconcile --run ID --plan FILE --confirm-settled` | Resolve an interrupted lab MTU write from fresh readback after confirming the old request has settled. |
| `netstate drift --snapshot ID --state-dir DIR --key-file FILE` | Compare saved observations with ownership and desired state. |
| `netstate show --id ID FILE` | Verify and display a saved plan. |
| `netstate show --snapshot ID` | Read a saved observation from existing workspace state. |
| `netstate history --state-dir DIR --workspace NAME` | List recent execution runs. Add `--run ID` to inspect one run's journal. |
| `netstate serve --config FILE` | Start the authenticated REST API. See [Start a server](/reference/rest-api/#start-a-server). |
| `netstate version` | Print the build version. `--version` also works. |

## Options

| Option | Commands | Default |
|---|---|---|
| `-f FILE` | `validate`, `compile`, `generate`, `discover`, `adopt`, `plan`, `apply`, `verify`, `rollback`, `reconcile`, `drift` | `netstate.yaml` |
| `--out DIR` | `compile`, `generate` | Print to standard output only. |
| `--out FILE` | `plan` | Print the preview without saving a file. |
| `--max-age DURATION` | `plan`, `drift` | `15m` |
| `--limit N` | `history` | `20` runs per page, up to `100` |
| `--format human\|json` | All commands above except `schema`, `serve`, and `version` | `human` |

Put flags before positional arguments, for example `netstate init --format json example`. Run `netstate compile --help` for command help.

## Use a remote workspace

Follow [Start a server](/reference/rest-api/#start-a-server) first. Save the API token in a private file. The token must have access to the workspace you select.

```sh
umask 077
printf '%s\n' "$NETSTATE_TOKEN" > client.token

ns() {
  netstate --server http://127.0.0.1:8080 --token-file client.token "$@"
}
ns workspaces
```

Use HTTPS for another machine. NetState verifies the certificate using the system trust store. Add `--ca-file` for a private CA.

```sh
netstate --server https://netstate.example:8443 --token-file client.token \
  --ca-file site-ca.pem ready
```

Copy the workspace ID and revision from the workspace list. Connection flags and `--workspace` go before the command. Remote commands read intent and state from the server and return JSON.

```sh
workspace_id=6610337f-9f8c-46ea-beb0-f3da95a78632
ns --workspace "$workspace_id" devices
ns --workspace "$workspace_id" validate --revision rev-1
ns --workspace "$workspace_id" compile --revision rev-1 --request-id compile-example-1
```

Compilation returns a job ID. Use that ID to read its result.

```sh
# Replace JOB_ID with the returned ID.
ns --timeout 2m --workspace "$workspace_id" job --id JOB_ID --wait
```

`--timeout` defaults to 30 seconds. When waiting times out, check the same job ID again. If a submission loses its response, repeat the same command with the same `--request-id`. Choose a fresh request ID for a different operation.

| Remote command | Example options |
|---|---|
| `plan` | `--revision rev-1 --snapshot 1 --request-id plan-1` |
| `show` | `--id PLAN_ID` |
| `approve` | `--id PLAN_ID --request-id approve-1` |
| `apply` | `--id PLAN_ID --approval APPROVAL_ID --request-id apply-1` |
| `rollback` | `--run 1 --plan PLAN_ID --snapshot 2 --revision rev-1 --request-id recovery-1` |
| `job-events` | `--id JOB_ID` |

Use `plan --for-apply` for the [enrolled Linux workflow](/reference/rest-api/#review-a-change). A recovery plan needs its own approval. Remote mode rejects local options such as `-f`, `--state-dir`, and `--key-file`.

Remote `job --wait` exits with 0 for success, 4 for failure or cancellation, and 5 if the job needs intervention. A server rejects unauthenticated or forbidden requests with exit code 6. Connection, TLS, and timeout errors use 7.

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

For an example with explicit approval and a device write, follow [Apply one lab change](/tasks/apply-a-lab-change/).

For rollback and uncertain write examples, see [Recover a lab change](/tasks/recover-a-lab-change/).

## Inspect an execution run

Use the state directory and workspace from your execution. History only reads the journal and needs no snapshot key.

```sh
netstate history --state-dir ./state --workspace lab
netstate history --state-dir ./state --workspace lab --run 2
netstate history --state-dir ./state --workspace lab --run 2 --format json
```

Replace `2` with a run ID from the first command. An interrupted operation and its later readback can appear together.

```text
  0  edge  Interface/uplink  unknown
     Readback applied (snapshot 4)
```

A `finished` run has released the workspace lock. Check its operation and recovery outcomes before deciding whether to make another change.

To see older runs, pass the suggested `--before` ID, or use `nextBefore` from the JSON report. History lists newer IDs first. A workspace with no execution runs prints `No runs found.`

## Exit codes

| Code | Meaning |
|---|---|
| `0` | Success. |
| `1` | File operation failed, an internal error occurred, or the command was canceled. |
| `2` | Invalid arguments, invalid workspace, or an unsupported command or rendering capability. |
| `3` | Output exists, a plan is blocked, expired, or changed, a snapshot is missing or stale, discovery found a mismatch, or execution history is unavailable for the selected state or run. |
| `4` | The approved write failed and did not take effect. |
| `5` | Apply needs intervention, or verification failed or could not read the field. Read the result before making another change. |
| `6` | An explicit apply approval or reconciliation confirmation is missing. |
| `8` | The recovery plan ran and the restored setting was verified. |
