package app_test

import (
	"testing"

	"github.com/zachbornheimer/ai-task/internal/app"
)

// TestReadProbeReapsAWedgedAttemptItCanSee: the read-only staleness probe
// must see every effect the reconcile write path can decide, or a read path
// skips the write and the same database reports different state depending on
// which command ran last. The newest effect is ending the attempt of a
// verifier whose run the reaper already closed as dead, so a read alone must
// reap it — while a plain expired claim, whose `interrupted` status is the
// report that a worker died before verifying, must survive the read.
func TestReadProbeReapsAWedgedAttemptItCanSee(t *testing.T) {
	t.Setenv("ATASK_DB_URL", "")
	t.Setenv("ATASK_DB", "")
	f := newGitFixture(t)

	// Every mutation happens before the wedged state exists: a claim would
	// reconcile unconditionally and hide whether the read path can see it.
	control := f.add("control")
	f.claim(string(control))
	f.sql(expireAttemptSQL, 1, string(control))

	wedged := f.add("wedged")
	f.claim(string(wedged))
	f.sql(expireAttemptSQL, 1, string(wedged))
	f.sql(`INSERT INTO verification_runs (task_id, attempt_id, mode, status, revision, policy_digest, created_at, started_at, finished_at, summary)
		VALUES (?, (SELECT id FROM execution_attempts WHERE task_id = ? ORDER BY seq DESC LIMIT 1), 'complete', 'error', 'dead', '', 1, 1, 1, ?)`,
		string(wedged), string(wedged), deadVerifierSummary)

	// A read path only: no claim, no verify, nothing that reconciles
	// unconditionally.
	if _, err := f.e.List(f.ctx, app.ListQuery{ProjectID: f.proj.ID}); err != nil {
		t.Fatalf("list: %v", err)
	}

	if ended, _, _ := attemptState(t, f, string(wedged)); !ended {
		t.Fatal("a read path skipped reaping the wedged verifier's attempt: the probe cannot see a rule the write path decides")
	}
	if ended, _, _ := attemptState(t, f, string(control)); ended {
		t.Fatal("a read path ended a plain expired claim; its interrupted status is the report that a worker died")
	}
}
