package app_test

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// TestARunClosedBeforeTheRecordIsNotOverwritten pins the invariant that a
// run's closer (a cancel or the reaper) writes the run's final status and
// summary and no completion path overwrites them: measured here as "the task
// does not complete, the closer's summary survives, the attempt is neither
// ended nor charged". Two mechanisms carry it — the completion transaction's
// fence guard refuses a run that is not running, and the record itself is a
// guarded close — and this test exercises the state both watch for. The
// interleaving the guarded close exists for (a cancel committing between the
// fence read and the record on PostgreSQL, where the fence takes no row lock)
// is not expressible on SQLite's single writer, so the guarded close's own
// contract is covered by the second-sweep assertion in
// TestInterruptClosesLiveRunAsError.
func TestARunClosedBeforeTheRecordIsNotOverwritten(t *testing.T) {
	t.Setenv("ATASK_DB_URL", "")
	t.Setenv("ATASK_DB", "")
	f := newGitFixture(t)
	id := f.addWith("closed", "test -f a.txt")
	sess := f.claim(string(id))
	f.commit(sess.Workspace, "a.txt", "a")

	const canceled = "canceled: a test canceled this run"
	closed := 0
	app.SetFaultHook(f.e, func(point string) error {
		if point != "final:after-checks" {
			return nil
		}
		// Close the newest running run of this attempt the way
		// CancelVerify does, from outside any transaction.
		db, err := sql.Open("sqlite", f.path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		res, err := db.Exec(`UPDATE verification_runs SET status = 'error', finished_at = ?, summary = ?
			WHERE status = 'running' AND task_id = ?`, time.Now().UnixMilli(), canceled, string(id))
		if err != nil {
			t.Fatal(err)
		}
		n, _ := res.RowsAffected()
		closed += int(n)
		return nil
	})
	defer app.SetFaultHook(f.e, nil)

	_, err := f.e.Verify(f.ctx, sess.Token, verification.ModeComplete)
	if err == nil {
		t.Fatal("verification completed after its run was closed; the closer's status and summary must win")
	}
	if closed == 0 {
		t.Fatal("the test never closed a running run, so it proved nothing")
	}
	if code := fault.CodeOf(err); code != fault.CodeConflict {
		t.Fatalf("a run closed before the record must refuse with %s, got %s: %v", fault.CodeConflict, code, err)
	}

	status, summary := runRow(t, f, string(id))
	if status != "error" {
		t.Fatalf("run status %q, want the closer's error", status)
	}
	if summary != canceled {
		t.Fatalf("run summary %q was overwritten; want %q", summary, canceled)
	}
	if got := f.status(string(id)); got == task.StatusComplete {
		t.Fatal("the task completed even though its run was closed")
	}
	if ended, _, _ := attemptState(t, f, string(id)); ended {
		t.Fatal("the attempt was ended by a completion that recorded nothing")
	}
}

func runRow(t *testing.T, f *fixture, taskID string) (status, summary string) {
	t.Helper()
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var sum sql.NullString
	if err := db.QueryRow(`SELECT status, summary FROM verification_runs WHERE task_id = ? ORDER BY id DESC LIMIT 1`, taskID).Scan(&status, &sum); err != nil {
		t.Fatal(err)
	}
	return status, strings.TrimSpace(sum.String)
}
