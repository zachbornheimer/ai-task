package app_test

import (
	"database/sql"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/discard"
	"github.com/zachbornheimer/ai-task/internal/task"
)

// The summary the run reaper writes when it closes the run of a verifier
// that died mid-run; it is the fact that lets reconciliation reap the
// attempt as well.
const deadVerifierSummary = "interrupted: the verifying attempt lease expired before the run finished"

// attemptState reads the newest attempt row of a task: whether it was
// ended, why, and its lease expiry.
func attemptState(t *testing.T, f *fixture, taskID string) (ended bool, reason string, leaseExpires int64) {
	t.Helper()
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer discard.CloseReadOnly(db)
	var endedAt sql.NullInt64
	var reasonNull sql.NullString
	if err := db.QueryRow(`SELECT ended_at, end_reason, lease_expires_at FROM execution_attempts WHERE task_id = ? ORDER BY seq DESC LIMIT 1`, taskID).Scan(&endedAt, &reasonNull, &leaseExpires); err != nil {
		t.Fatal(err)
	}
	return endedAt.Valid, reasonNull.String, leaseExpires
}

// expireAttemptSQL expires the newest attempt of a task directly, the
// state a crashed worker leaves behind once its lease lapses.
const expireAttemptSQL = `UPDATE execution_attempts SET lease_expires_at = ? WHERE id = (SELECT id FROM execution_attempts WHERE task_id = ? ORDER BY seq DESC LIMIT 1)`

// TestReconcileEndsExpiredAttempts: reconciliation ends the attempt of a
// verifier that died mid-run — its run was closed as interrupted and its
// lease expired, but the attempt row was never ended — while a plain
// expired claim (a worker that died before ever verifying) keeps its
// first-class `interrupted` state, and a live lease is never touched.
func TestReconcileEndsExpiredAttempts(t *testing.T) {
	t.Setenv("ATASK_DB_URL", "")
	t.Setenv("ATASK_DB", "")
	f := newGitFixture(t)

	// A wedged verifier: a complete run the reaper closed as interrupted,
	// an attempt whose lease has expired and that was never ended.
	wedged := f.add("wedged")
	f.claim(string(wedged))
	f.sql(expireAttemptSQL, 1, string(wedged))
	f.sql(`INSERT INTO verification_runs (task_id, attempt_id, mode, status, revision, policy_digest, created_at, started_at, finished_at, summary)
		VALUES (?, (SELECT id FROM execution_attempts WHERE task_id = ? ORDER BY seq DESC LIMIT 1), 'complete', 'error', 'dead', '', 1, 1, 1, ?)`,
		string(wedged), string(wedged), deadVerifierSummary)

	// The control: an expired, unended attempt with no dead run — a worker
	// that died before it ever verified. `interrupted` is that state's own
	// first-class, claimable status; reconciliation must not end it.
	control := f.add("control")
	f.claim(string(control))
	f.sql(expireAttemptSQL, 1, string(control))

	// A live lease must never be touched.
	live := f.claim(string(f.add("live")))

	// Any reconciling path ends the wedged verifier's attempt.
	f.claim(string(f.add("driver")))

	if ended, reason, _ := attemptState(t, f, string(wedged)); !ended {
		t.Fatal("the wedged verifier's attempt was not ended")
	} else if reason != "released" {
		t.Fatalf("the wedged verifier's attempt ended with reason %q, want the dead-attempt reason %q", reason, "released")
	}
	if ended, _, lease := attemptState(t, f, string(control)); ended {
		t.Fatal("the control's expired, unended attempt was ended; the plain interrupted state must survive reconciliation")
	} else if lease != 1 {
		t.Fatalf("control lease %d was modified", lease)
	}
	if st := f.status(string(control)); st != task.StatusInterrupted {
		t.Fatalf("the control task reads %s, want interrupted", st)
	}
	if ended, _, lease := attemptState(t, f, string(live.Task.ID)); ended {
		t.Fatal("an attempt with a live lease was ended")
	} else if lease != live.LeaseUntil.UnixMilli() {
		t.Fatalf("live lease expiry %d, want the claim's %d", lease, live.LeaseUntil.UnixMilli())
	}
}
