# Local workspace state

This page describes internal Go APIs. The current CLI exposes offline workspace commands. See the [CLI reference](../cli.md).

The local state store uses SQLite on Linux. It keeps workspace IDs, encrypted discovery snapshots, ownership, approval records, and plan metadata. [State architecture decision](../adr/004-state-and-workspace-writers.md)

## State directory

Use a dedicated state directory on a local filesystem under a trusted parent. NetState creates the directory with owner-only access and writes `state.db` with mode `0600`. It checks ownership and permissions on open and rejects linked or special database files. Keep state outside the workspace's version-controlled input files.

An exclusive directory lock admits one NetState store per workspace directory. The store holds the lock until it closes. Updates within the store run as SQLite transactions. On contention, close the other writer before retrying. Keep the directory in place while a store is open.

## Snapshots and adoption

`SaveObservation` stores a normalized discovery result for a registered device. It keeps known values, confirmed absence, and unknown fields. Observed fields remain unmanaged until a separate adoption succeeds.

The store asks a `SnapshotKeyProvider` for the workspace's 32-byte key. It checksums the encrypted payload and verifies it before reading. Keep the key outside the state directory and available when restoring a backup. Raw device replies and credentials stay outside the snapshot.

| Step | Internal API | Result |
|---|---|---|
| Save a discovery result | `SaveObservation(ctx, observation, keys)` | A snapshot ID. |
| Review observed values | `Observation(ctx, id, keys)` | The saved result and its provenance. |
| Pick fields to adopt | `ProposeAdoption(ctx, id, scope, keys)` | A proposal with a digest for approval. |
| Record ownership | `Adopt(ctx, plan, approval, keys)` | Ownership and an audit record in one transaction. |

For example, adopt `mtu` on an uplink and leave its other fields unmanaged. Review the saved MTU, then give the proposal digest to the approval workflow. Submit the same proposal with the approver's identity and approval time.

A field must have a present value in the snapshot. An unknown value or confirmed absence cannot be adopted. If any selected field already has an owner, the whole request fails.

Run the local checks from the repository root.

```sh
go test -count=1 -v ./internal/state -run 'Test(Observation|Adopt|Migration)'
```

The tests cover encrypted snapshots across reopen, explicit adoption, and rollback on overlapping ownership.

## Backups and upgrades

Opening applies pending schema migrations in one transaction. Older snapshot metadata and ownership records stay available.

Close the store before copying the state directory. Preserve its permissions. If opening reports corruption, keep the original and restore a known-good backup into a separate private directory.
