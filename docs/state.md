# Local workspace state

The internal state store uses SQLite from Go and currently supports Linux. It keeps a workspace identity, canonical resource IDs, snapshot checksums and timestamps, explicit ownership records, and plan metadata. Snapshot contents, credentials and native configurations belong outside this database. [State architecture decision](adr/004-state-and-workspace-writers.md)

Use a dedicated state directory on a local filesystem under a trusted parent. NetState creates the directory with owner-only access and writes `state.db` with mode `0600`. It checks ownership and permissions on open and rejects linked or special database files. Keep state outside the workspace's version-controlled input files.

An exclusive directory lock admits one NetState store per workspace directory. The store holds the lock until it closes. Updates within the store run as SQLite transactions. On contention, close the other writer before retrying. Keep the directory in place while a store is open.

The state schema has its own version. Opening applies pending migrations transactionally and rejects unknown versions, another workspace's database, and detected corruption. First initialization publishes the database after the schema is committed. To back up local state, close the store and copy the state directory with its permissions intact. If opening reports corruption, retain the original state and restore a known-good backup into a separate private directory.
