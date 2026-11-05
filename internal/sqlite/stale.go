package sqlite

import (
	"time"

	"github.com/zachbornheimer/ai-task/internal/discard"
	"github.com/zachbornheimer/ai-task/internal/process"
)

// AnyStaleRun reports, with one read-only query, whether anything the
// reconcile write path would change is decidable in SQL alone: a running
// complete/proof/regression run whose heartbeat stopped for two intervals,
// a running complete run whose attempt lease expired, a diagnostic run
// whose attempt ended or expired, a group run whose job lease expired,
// a running job whose lease expired, or an expired unended attempt of a
// verifier whose run the reaper already closed as dead.
//
// The one rule SQL cannot decide — a run whose owner process died while
// its lease and heartbeat still look live — is covered by RunningRunOwners:
// the caller probes those owners read-only and only the write path closes
// what the probe proves dead.
//
// Every effect of ReconcileRuns must appear here: a rule it can decide but
// this probe cannot see makes a read path skip the write, and the same
// database then reports different state depending on which command ran last.
func (t *Tx) AnyStaleRun(now time.Time) (bool, error) {
	const anyStale = `SELECT 1 WHERE EXISTS (SELECT 1 FROM verification_runs vr
	    WHERE vr.status = 'running'
	      AND ((vr.mode = 'complete' AND vr.attempt_id IN (SELECT id FROM execution_attempts WHERE lease_expires_at <= ?))
	        OR (vr.mode IN ('complete', 'proof', 'regression') AND vr.heartbeat_every_ms > 0
	              AND vr.heartbeat_at + 2 * vr.heartbeat_every_ms <= ?)
	        OR (vr.mode IN ('proof', 'regression')
	              AND vr.attempt_id IN (SELECT id FROM execution_attempts WHERE ended_at IS NOT NULL OR lease_expires_at <= ?))
	        OR (vr.mode = 'group' AND vr.job_id IN (SELECT id FROM verification_jobs WHERE status = 'running' AND lease_expires_at <= ?))))
	  OR EXISTS (SELECT 1 FROM verification_jobs WHERE status = 'running' AND lease_expires_at <= ?)
	  OR EXISTS (SELECT 1 FROM execution_attempts ea
	       WHERE ea.ended_at IS NULL AND ea.lease_expires_at <= ?
	         AND EXISTS (SELECT 1 FROM verification_runs r WHERE r.attempt_id = ea.id AND r.status = 'error'
	               AND (r.summary LIKE ? OR r.summary LIKE ?)))`
	var one int
	err := t.tx.QueryRowContext(t.ctx, anyStale, ms(now), ms(now), ms(now), ms(now), ms(now), ms(now), InterruptedPrefix+"%", AbandonedPrefix+"%").Scan(&one)
	if isNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, wrapInternal(err, "check for stale runs")
	}
	return true, nil
}

// RunningRunOwners lists the owner processes recorded by running final
// runs, the same selection the reconcile path probes: SQL cannot decide
// whether such an owner is gone, so a read-only caller probes them before
// deciding the write path has nothing to do.
func (t *Tx) RunningRunOwners() ([]process.Owner, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT owner_pid, owner_host, owner_start FROM verification_runs
		WHERE status = 'running' AND mode IN ('complete', 'proof', 'regression') AND owner_pid > 0`)
	if err != nil {
		return nil, wrapInternal(err, "list run owners")
	}
	defer discard.CloseReadOnly(rows)
	var owners []process.Owner
	for rows.Next() {
		var o process.Owner
		if err := rows.Scan(&o.PID, &o.Host, &o.Start); err != nil {
			return nil, wrapInternal(err, "scan run owner")
		}
		owners = append(owners, o)
	}
	return owners, wrapInternal(rows.Err(), "list run owners")
}
