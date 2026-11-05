# ADR 0021: Local SQLite read replica for hot reads

**Status:** accepted

**Decision.** When a remote PostgreSQL primary is selected (`ATASK_DB_URL`)
and a local path is also configured (`ATASK_DB`), the engine opens a local
SQLite read replica beside it (`app.Config.ReplicaPath`; `sqlite.Replica`).
Hot reads — `list`, `show`, the status boards — read the replica. Writes
(`add`, `claim`, `log`, `verify`) go to the primary, and on success write the
tables they touched through to the replica (`SyncTables`), so a read after a
write is current. Authoritative reads — claim checks (`Whoami`, `Context`,
the group-claim home), `atask verify` preparation and replay, and the stop
gate through `HookContext` — call `ReadPrimary` and bypass the replica. No
schema or claims change.

Readiness is a marker file beside the local database (`<replica>.replica-ready`),
not a schema fact. An absent marker means the replica is not servable: a read
primes it with a full copy (clear and refill) and, until that succeeds, falls
back to the primary. A write-through that fails, or any write that deletes
rows (which an upsert cannot express), removes the marker, so later reads
bypass the replica and re-prime it. A local (non-PostgreSQL) primary builds
no replica unless a replica path is set explicitly.

**Rationale.** A remote primary makes every `list` and `show` pay a network
round trip per query. A local copy answers them from disk, and the write-through
keeps the copy current without a second writer: the primary stays the only
authority, so claim authorization and verification never read a copy that
could lag.

**Consequences.** The local file is rebuilt from the primary on first use and
after any delete or failed write-through, so a stale replica never serves
authorization or verification. Writes keep the touched tables current, so the
common write-then-read sequence stays local. `atask sync` is unchanged: it
still copies the local state into the remote database.
