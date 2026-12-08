---
title: REST API contract
description: See the planned HTTP routes, job workflow, and error responses.
---

The [OpenAPI contract](https://github.com/xmahdi1/netstate/blob/main/api/openapi.yaml) defines the `/api/v1` interface. The server has routes for status, driver profiles, workspace inventory, validation, compilation, and plan previews. Starting a server from the [CLI](/reference/cli/) is tracked in [#71](https://github.com/xmahdi1/netstate/issues/71).

The listener defaults to `127.0.0.1:8080`. Use an IP address and port for the bind address. A non-loopback listener requires a TLS certificate and private key.

A server can reserve write access to its workspace state. While it owns that state, use the API for changes. Local read-only inspection is available between server operations.

## Choose workspace permissions

The server authenticates the bearer token and checks its roles in the requested workspace. Give a caller only the roles needed there. Workspace creation and service status use separate server-level permissions.

| Workspace role | Access |
|---|---|
| Viewer | Read workspace data and run offline validation and compilation. |
| Planner | View, discover enrolled devices, and create plans. |
| Approver | View and approve exact plans. |
| Operator | View, discover, apply approved plans, verify and recover runs, and cancel jobs. |
| Admin | Manage intent and ownership, perform workspace operations, and read the audit trail. |

Use the unpadded base64url encoding of 32 random bytes as the bearer token. The server configuration uses the lowercase SHA-256 digest of the original bytes. During rotation, both digests can be assigned briefly to the same identity.

## Inspect and validate a workspace

These requests assume an operator has configured a server and given you a token. Copy the workspace ID and revision from the workspace list.

```sh
api=http://127.0.0.1:8080/api/v1
curl -sS "$api/workspaces" -H "Authorization: Bearer $NETSTATE_TOKEN"

workspace_id=6610337f-9f8c-46ea-beb0-f3da95a78632
curl -sS "$api/workspaces/$workspace_id/devices?limit=25" \
  -H "Authorization: Bearer $NETSTATE_TOKEN"
curl -i "$api/workspaces/$workspace_id/validations" \
  -H "Authorization: Bearer $NETSTATE_TOKEN" \
  --json '{"revision":"rev-1"}'
```

The device list shows names, scopes, and drivers. Validation returns `200` for valid intent, `409` for a stale revision, or `422` with diagnostics for invalid intent.

## Compile a workspace

Use the server-issued workspace ID and an API token with permission for that workspace. Read the current revision from `GET /workspaces/{workspaceId}`.

```sh
api=http://127.0.0.1:8080/api/v1
workspace_id=6610337f-9f8c-46ea-beb0-f3da95a78632

curl -i "$api/workspaces/$workspace_id/compilations" \
  -H "Authorization: Bearer $NETSTATE_TOKEN" \
  -H "Idempotency-Key: compile-linux-edge-1" \
  --json '{"revision":"rev-1","targets":[{"name":"linux-edge"}]}'
```

Expect HTTP `202` and a `Location` header. Fetch that location with the same authorization header to get the job state and its result. If you lose the response, resend the same bytes with the same idempotency key. A different request with that key returns `409`.

```sh
# Use the job ID from Location.
job_id=dc1934ea-b03b-425a-8753-cb4aa75e21cb
curl -sS "$api/workspaces/$workspace_id/jobs/$job_id" \
  -H "Authorization: Bearer $NETSTATE_TOKEN"
```

In a successful response, `result.output.previews` contains the vendor configuration preview. Append `/events` to see the job's state changes.

| Task | Route after `/api/v1/workspaces/{workspaceId}` |
|---|---|
| Save an intent revision | `PUT /intent` with the workspace ETag in `If-Match` |
| Validate or compile | `POST /validations` or `POST /compilations` |
| Read devices | `POST /discoveries` with enrolled device names |
| Adopt observed fields | `POST /adoptions/preview`, then `POST /adoptions` with the exact adoption ID |
| Compare with intent | `POST /plans` with saved snapshot IDs |
| Review and approve | `GET /plans/{planId}`, then `POST /plans/{planId}/approvals` |
| Apply | `POST /plans/{planId}/applies` with `planId` and `approvalId` |
| Verify or recover | `POST /runs/{runId}/verifications` or `POST /runs/{runId}/recovery-plans` |
| Inspect or stop a job | `GET /jobs/{jobId}` or `POST /jobs/{jobId}/cancel` |
| Read the audit trail | `GET /audit-events` |

## Review a change

Submit a preview using snapshot IDs saved by discovery. Replace `1` with an ID from your workspace.

```sh
curl -i "$api/workspaces/$workspace_id/plans" \
  -H "Authorization: Bearer $NETSTATE_TOKEN" \
  -H "Idempotency-Key: review-transit-1" \
  --json '{"revision":"rev-1","snapshotIds":[1],"mode":"preview"}'
```

Follow `Location` to see the job result. Copy `result.output.id` and fetch the saved preview.

```sh
curl -sS "$api/workspaces/$workspace_id/plans/$plan_id" \
  -H "Authorization: Bearer $NETSTATE_TOKEN"
```

The server needs access to the workspace's saved observation state and its key file. The isolated Linux workflow can also request `for-apply` mode when the server has a matching lab enrollment and one saved snapshot.

Check the target, changes, and blockers in the saved plan. An approver can approve a qualified plan before it expires. Set `allowHighRisk` to true only after reviewing and accepting the plan's risk.

```sh
curl -i "$api/workspaces/$workspace_id/plans/$plan_id/approvals" \
  -H "Authorization: Bearer $NETSTATE_APPROVER_TOKEN" \
  -H "Idempotency-Key: approve-transit-1" \
  --json "{\"planId\":\"$plan_id\",\"allowHighRisk\":true}"
```

Expect `201` with the approval ID and expiry. A preview cannot be approved. High-risk changes need `allowHighRisk: true`. Applying a plan needs a valid approval and separate apply permission.

For the enrolled Linux lab workflow, submit the approved change with an operator token. Use the approval ID from the previous response.

```sh
curl -i "$api/workspaces/$workspace_id/plans/$plan_id/applies" \
  -H "Authorization: Bearer $NETSTATE_OPERATOR_TOKEN" \
  -H "Idempotency-Key: apply-transit-1" \
  --json "{\"planId\":\"$plan_id\",\"approvalId\":\"$approval_id\"}"
```

Follow `Location` and check the job state and its run journal.

An accepted apply binds the approval to one job. If you lose the response, resend the same request with the same idempotency key to find that job. For another attempt, prepare and approve a new plan.

If a write may have run and its result is unknown, the job reports `needs_intervention`. Inspect the run and resolve its outcome before attempting another change. Canceling a job stops future dispatch at safe boundaries. Use a separately approved recovery plan when compensation is available.

## Plan a recovery

For the enrolled Linux lab workflow, save a fresh observation after the original run. Use the run ID, its plan ID, and the new snapshot ID.

```sh
curl -i "$api/workspaces/$workspace_id/runs/$run_id/recovery-plans" \
  -H "Authorization: Bearer $NETSTATE_OPERATOR_TOKEN" \
  -H "Idempotency-Key: recover-transit-1" \
  --json "{\"planId\":\"$original_plan_id\",\"revision\":\"rev-1\",\"snapshotIds\":[$snapshot_id]}"
```

Follow `Location` and review the recovery plan ID in `result.output.id`. Approve that ID and submit it through the apply route. The recovery job records a new run and verifies the restored setting.

## Limits and errors

Request bodies are limited to 1 MiB. A job accepts up to 32 targets or 64 saved snapshots. List calls use `limit` (default 25, maximum 100). Pass `nextCursor` as `cursor` to get the next page.

The server queue holds up to 128 waiting jobs. Up to four jobs can run at once, with one active job per workspace. An identical submission can still retrieve its existing job when the queue is full.

Canceling a queued job removes it from dispatch. For running work, the server records the request and lets the worker stop at a safe boundary. On restart, queued work is still eligible. An interrupted apply stays in `needs_intervention` for review.

The server allows 60 authorized requests per minute per actor and up to 32 active HTTP requests. Device connections use the workspace's server-side enrollment and address allowlist. Keep device addresses and credentials in that enrollment.

Routed API errors include a stable `code` and a `correlationId` in the [Problem Details format](https://www.rfc-editor.org/rfc/rfc9457.html). The listener can reject malformed HTTP before routing. The job status carries execution outcomes that occur after the server accepts a request.

| HTTP status or job outcome | Meaning |
|---|---|
| `400` or `422` | Check request syntax or validation diagnostics. |
| `401`, `403`, or `404` | Check the token, permissions, and workspace or resource ID. |
| `409` | Inspect the conflict. A stale plan needs a new review. A locked workspace may have an interrupted run. |
| `412` | Read the latest workspace revision and review your changes before retrying. |
| `429` | Wait for the interval in `Retry-After`. |
| Job `failed` or `needs_intervention` | Read the job's problem and any journaled run. |
