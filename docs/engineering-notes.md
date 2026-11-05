# Engineering notes

Why parts of this engine are built the way they are, and what a measured
problem changed. Each entry names the measurement that motivated it, so the
next reader can re-check the numbers instead of re-deriving the reasoning.

## 2026-11-04 — every command cost seconds; the diagnosis and its fixes

Measured at `ffb5d4b` against the production PostgreSQL database
(`ATASK_DB_URL`): one `select 1` took 100–195 ms, `atask show <id>` took
6.8–7.6 s of wall time with 0.1 s of CPU, and a live `atask list complete`
ran for more than three minutes with its connection idle in a transaction
on `check_history` queries. Nothing was slow locally; every cost was a round
trip, and the CLI made dozens of them per command.

### What was wrong

1. **A write transaction on every call.** `Store.Open` ran `migrate`, which
   issued a `CREATE TABLE IF NOT EXISTS` plus a write transaction even when
   the schema was current (`internal/sqlite/store.go`), and `Show`, `List`,
   `Summary` and `Context` each began with `Engine.reconcile` — an immediate
   transaction running six `UPDATE`s, a `SELECT`, and a process probe per
   running run (`internal/app/engine.go`, `internal/sqlite/submissions.go`).
2. **An N+1 on the listing.** `buildViewDepth` asked per task:
   `GetRecord(parent)`, `CheckChanges(id, 0)` for every started task and
   `RequirementIDs(id)` for every blocked one, with one `GetRecord` per
   required id (`internal/app/views.go`). `list complete` multiplied that by
   ~2,800 tasks.
3. **Cold snapshots against a default budget.** `--proof` defaults to
   `size=small` (30 s, `internal/cli/proofflags.go`) while each check
   category runs in a fresh disposable snapshot (`internal/app/verify.go`),
   so a warm 55–60 s suite became a cold full build inside its budget: the
   regression in run 2806 spent its whole 300 s medium budget and timed out.
4. **An unmeasured tail on completion.** The gap between the last check and
   the recorded result was 1–71 s over recent runs (the final transaction,
   snapshot cleanup, `Prune`, on-complete actions) and the result reported
   none of it.
5. **No way out of a wedged run.** A run whose owner process died stayed
   `running` until some other command reconciled it, and nothing but
   `--reset-attempts` ended an attempt whose lease expired unended (190 such
   rows in the production database).
6. **Runs and their logs were unaddressable.** Log directories are
   `<log root>/<project>/run-<id>` (`internal/app/runlog.go`), but nothing
   resolved a run id to its directory, and `--outcome` — the long-form
   specification field — was undocumented.

### What changed

**Opening a current database is one read.** `migrate` checks the ledger with
a single read-only `SELECT` and returns without writing when it already
records the embedded migration set (`Store.ledgerCurrent`); PostgreSQL
detects the recorded schema version the same way (`Store.migratePostgres`).
Measured: opening a current database issued two statements (a `CREATE` and a
`SELECT`) before, one read-only `SELECT` now.

**Reads do not write.** `List`, `Show` and `Summary` call
`Engine.reconcileIfStale` instead of `reconcile`: one read-only query answers
the rules SQL can decide (`Tx.AnyStaleRun`), the recorded owners of running
runs are probed read-only (`Tx.RunningRunOwners`), and the write path runs
only when that proves something stale. Mutation paths (claim, verify, group
runs) still reconcile unconditionally. A read therefore still reports a dead
verifier as reaped; it just no longer pays for a cleanup transaction when
there is nothing to clean.

**One set of queries per listing.** The listing loads its rows' relations
set-based, once — `Tx.CheckChangesFor`, `Tx.RequirementIDsFor`,
`Tx.RecordsByID` — and passes them into the view builder; `Show` keeps the
per-task queries because it builds exactly one view. Measured with the
statement observer: a `complete`-filter listing issued 47 statements for 40
rows and 247 for 240 rows before; 9 and 9 after. The count no longer grows
with the number of rows.

**`list complete` is bounded.** `ListQuery.Limit` caps a heavyweight filter
(complete, archived) at 200 rows by default, `PlanSnapshot.Truncated` says
when it did, and `atask list --limit N` overrides it (`--limit -1` removes
the cap).

**A complete run reports where its time went.** `VerifyResult.Phases` carries
one timing per stage — snapshot, checks, cleanup, record, prune, actions — so
a slow completion names its slow stage instead of showing one opaque total.

**The completion transaction is one guarded read and the writes it needs.**
`Tx.VerifyFence` returns authority, the newest run, and the contract, policy,
archive, prerequisite and submission facts in one statement (replacing
`AttemptByDigest` + `LatestRunID` + `GetRecord` + `EvidenceForRun` plus a
`run_results` attach), and `completionGuards` judges those facts in hand
rather than re-reading them. Measured: the finalization transaction dropped
from 10 statements to 6, and a whole `verify complete` from 41 to 36. Every
guard is kept — authority, supersession, run-still-running, prerequisites,
contract revision, regression digest, archive, resubmission, and the judged
evidence — and the fence's writes are unchanged.

**Pruning is off the critical path.** After the completion transaction
commits, the task's quarantined directories are removed by a detached prune
that a tracker on `Engine` joins in `Engine.Close`. The promise is therefore
"gone before the engine closes", not "gone before `verify` returns"; an
engine that is never closed lets the goroutine finish in the background of
the still-running process. Pruning uses only the workspace manager and a
context that does not depend on the request.

**Reconciliation ends the attempts it proved dead.** `Tx.ReconcileRuns` ends
an expired unended attempt only when a run of that attempt was itself closed
as interrupted or abandoned (the `InterruptedPrefix`/`AbandonedPrefix`
summaries the reaper owns), using `execution.EndReleased` as `ResetAttempts`
does. A plain expired claim keeps its `interrupted` status: that status is
the report that a worker died before verifying, it is claimable, and the next
claim ends the attempt (`internal/task/status.go`,
`internal/sqlite/attempts.go`).

**A run can be cancelled, and a signal cancels it for you.**
`Engine.CancelVerify` closes the caller's live complete run as an error
(`atask verify cancel [token]`). SIGTERM and SIGHUP are trapped for the
lifetime of a run in `heartbeatWithPulse` (`internal/app/run_pulse.go`),
which closes the run as an error, cancels the verifying context so no check
outlives the claim, and stops watching the signal when the run ends;
`Engine.InterruptLiveRuns` is the same sweep as a method
(`Tx.FinishRunsOfOwner`).

**A run's logs are addressable.** `atask run show ID` resolves the run
through the database (`Engine.RunLog`: run row → task → home project → log
directory) and prints its directory and files, so a directory whose project
no longer exists is still found rather than guessed.

**Heavy checks are visible at plan time.** A `run:` check that executes a
whole suite or build with no `size=` gets a planning warning
(`proof.HeavyCheckWarning`), because the verifier builds it cold in a
snapshot. The warning is advisory; `proof.Vacuity` still owns what is
refused.

**Snapshot checks see the build cache.** The check environment admits
`CARGO_*` (as it already admitted `GO*`), the sandbox treats
`CARGO_TARGET_DIR` as writable, and cargo's own build state
(`~/.cargo/registry`, `~/.cargo/git`, `~/.cargo/.package-cache`) joins the
writable home paths — but not `~/.cargo` itself, so a check cannot write the
registry token that lives beside those caches. A Rust check therefore does
not rebuild the world inside every snapshot.

### Decisions worth keeping

- **A read that fixes state is still a read.** The alternative — no
  reconciliation on read paths at all — makes a dead verifier invisible until
  someone claims or verifies, which is the wedge this entry exists to remove.
  Deciding staleness read-only, then writing only when the answer is yes,
  keeps the report and drops the cost.
- **Status is a signal, not garbage.** Automatically ending every expired
  unended attempt would erase `interrupted` and hide workers that died. The
  reap is scoped to attempts reconciliation has already concluded dead.
- **A closer's status and summary are final.** `FinishRun`'s predicate
  admits a row that is not running, so any later writer can overwrite a
  closer's verdict; every closer therefore goes through
  `CloseRunIfRunning` (the cancel, the reaper's per-owner sweep, the signal
  trap) and a completion whose record finds the run already closed refuses
  instead of recording. On SQLite the single writer hides this; on
  PostgreSQL, where the fence read takes no row lock, a cancel committing
  between the fence and the record is a real interleaving.
- **The read probe and the write path are one rule set.** Every effect
  `Tx.ReconcileRuns` can decide in SQL must appear in `Tx.AnyStaleRun`, or a
  read path skips the write it should have made and the same database
  reports different state depending on which command ran last. That is why
  the probe carries the attempt-reap predicate too, and why the two are
  tested together.
- **Budgets are per check, sizes own them.** A size belongs on the check
  (`size=medium|large`); the warning tells a planner when a check's shape and
  its size disagree, rather than silently raising every default.
- **A test seam instead of an inferred number.** The diagnosis could only
  derive statement counts from latency. `internal/sqlite/observer.go`
  (`SetStatementObserver`) counts statements exactly, is nil in production,
  and is what the counts above were measured with.
- **A fast test proves the same thing.** The listing's query-count test
  builds its rows with batched applies and two set-based statements instead
  of per-task work: 453 s → 0.4 s, same assertion.

### Not fixed here

- **PostgreSQL paths were not run.** The production database is never touched
  by the suite, so the Postgres ledger check, `AnyStaleRun`, and the
  guarded-close interleavings are portable by construction (the dialect
  rewrites placeholders; `SELECT 1 WHERE EXISTS …` is valid on both engines;
  the guards are single-statement predicates) but were only exercised on
  SQLite. The fence-versus-cancel and select-versus-close windows are
  reasoned from transaction semantics, not reproduced.
- **`Engine.Close` joins the prunes handed off before it began.** A prune
  handed off while a close is already in flight runs on its caller's
  goroutine, so it is not covered by that wait; it touches only the
  workspace manager, never the store. Only an embedded caller closing an
  engine concurrently with a verifier can observe this.
- **A deliberate cancel hands the claim back.** A canceled run's summary is
  not matched by the attempt reaper (by design: the worker keeps its claim),
  so a worker that cancels and then dies leaves an attempt in the same
  claimable `interrupted` state as a worker that died before verifying.
- Postgres pool and statement-timeout settings are unchanged.
- Group and cohort runs are not driven by `heartbeatWithPulse`; a signal
  closes their run rows through the trap's `InterruptLiveRuns` sweep, but
  their in-flight verification context is not canceled by it (only a run
  registered live in this process is). Not proven either way.
- Which specific 15-minute wedge an operator saw was never identified; the
  database showed run 2806 as a clean 307 s timeout.
