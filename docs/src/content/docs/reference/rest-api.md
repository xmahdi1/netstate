---
title: REST API
description: Start a server, authenticate requests, and run jobs.
---

## Start a server

On Linux, create an example workspace and generate a token. Keep the token for API requests and put its digest in the server configuration.

```sh
netstate init example
cd example
umask 077
openssl rand -out api-token.bin 32
NETSTATE_TOKEN=$(openssl base64 -A -in api-token.bin | tr '+/' '-_' | tr -d '=')
TOKEN_DIGEST=$(sha256sum api-token.bin | cut -d ' ' -f 1)
rm api-token.bin
```

Save the configuration and start the server.

```sh
cat > server.yaml <<EOF
apiVersion: netstate.io/server/v1alpha1
jobsDir: jobs
identities:
  - id: local-viewer
    tokenDigests: ["$TOKEN_DIGEST"]
    global: ["server:read"]
    workspaces:
      6610337f-9f8c-46ea-beb0-f3da95a78632: [viewer]
workspaces:
  - id: 6610337f-9f8c-46ea-beb0-f3da95a78632
    name: example-lab
    revision: rev-1
    manifest: netstate.yaml
EOF
netstate serve --config server.yaml &
server_pid=$!
```

Once NetState prints its listening address, check readiness and list the workspace.

```sh
api=http://127.0.0.1:8080/api/v1
curl -fsS "$api/readyz" -H "Authorization: Bearer $NETSTATE_TOKEN"
curl -fsS "$api/workspaces" -H "Authorization: Bearer $NETSTATE_TOKEN"
```

Run `kill "$server_pid"` when you finish. In the foreground, use Ctrl+C.

| Setting | Usage |
|---|---|
| `listen` | Defaults to `127.0.0.1:8080`. Use a literal IP and port. |
| `certificateFile`, `privateKeyFile` | Required for a bind outside loopback. Use regular PEM files and set the private key to mode `0600`. |
| `jobsDir` | Dedicated directory for the durable queue. NetState creates it if needed. |
| `workspaces` | Give each workspace a UUID, name, revision, and manifest path. Change the revision and restart when you update its intent. |
| `stateDir`, `keyFile` | Set both on a workspace to use its existing observation state for plans. |
| `labEnrollment` | Optional workspace enrollment for the qualified Linux lab apply and recovery workflow. |

Use YAML or JSON. Relative paths start at the configuration file's directory. While the server owns a configured `stateDir`, local state writes return a busy error. Stop the server to release ownership.

See the [OpenAPI contract](https://github.com/xmahdi1/netstate/blob/main/api/openapi.yaml) for request and response schemas.

Use the [remote CLI](/reference/cli/#use-a-remote-workspace) to call the same API from another shell or computer.

## Choose workspace permissions

The server checks the token and its workspace roles. Use `server:read` for service status and driver profiles.

| Workspace role | Access |
|---|---|
| Viewer | Read workspace data and run offline validation and compilation. |
| Planner | View and create plans. |
| Approver | View and approve exact plans. |
| Operator | View, apply approved plans, and plan recovery. |
| Admin | Use all of the workspace operations above. |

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
| Validate or compile | `POST /validations` or `POST /compilations` |
| List inventory | `GET /devices` |
| Compare with intent | `POST /plans` with saved snapshot IDs |
| Review and approve | `GET /plans/{planId}`, then `POST /plans/{planId}/approvals` |
| Apply | `POST /plans/{planId}/applies` with `planId` and `approvalId` |
| Plan recovery | `POST /runs/{runId}/recovery-plans` |
| Inspect a job | `GET /jobs/{jobId}` or `GET /jobs/{jobId}/events` |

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

## Read workspace audit events

Use a workspace admin token to list approvals and job transitions, newest first.

```sh
curl -fsS "$api/workspaces/$workspace_id/audit-events?limit=25" \
  -H "Authorization: Bearer $NETSTATE_ADMIN_TOKEN"
```

Match a job's events by `jobId`. Apply events include the linked `approvalId`, and the run ID appears once NetState records it. Use `nextCursor` to read older events.

Authorization denials are written as JSON to the server's standard error. Use the response's `correlationId` to find the corresponding entry. Logs include the permission checked and the response code. The actor and workspace appear when the request establishes them.

```sh
umask 077
netstate serve --config server.yaml 2>> server.log
# In another shell, replace CORRELATION_ID with the value from the response.
jq --arg id CORRELATION_ID 'select(.correlationId == $id)' server.log
```

## Limits and errors

Request bodies are limited to 1 MiB. A job accepts up to 32 targets or 64 saved snapshots. List calls use `limit` (default 25, maximum 100). Pass `nextCursor` as `cursor` to get the next page.

The server queue holds up to 128 waiting jobs. Up to four jobs can run at once, with one active job per workspace. An identical submission can still retrieve its existing job when the queue is full.

Queued work is still eligible after a restart. An interrupted apply stays in `needs_intervention` for review.

The server allows 60 authorized requests per minute per identity and up to 32 active HTTP requests.

Routed API errors include a stable `code` and a `correlationId` in the [Problem Details format](https://www.rfc-editor.org/rfc/rfc9457.html). The listener can reject malformed HTTP before routing. The job status carries execution outcomes that occur after the server accepts a request.

| HTTP status or job outcome | Meaning |
|---|---|
| `400` or `422` | Check request syntax or validation diagnostics. |
| `401`, `403`, or `404` | Check the token, permissions, and workspace or resource ID. |
| `409` | Inspect the conflict. A stale plan needs a new review. A locked workspace may have an interrupted run. |
| `412` | Read the latest workspace revision and review your changes before retrying. |
| `429` | Wait for the interval in `Retry-After`. |
| Job `failed` or `needs_intervention` | Read the job's problem and any journaled run. |
