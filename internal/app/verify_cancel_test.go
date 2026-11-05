package app_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/discard"
	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// TestVerifyCancelClosesLiveRun: `verify cancel` closes the caller's live
// `verify complete` run as an error with a canceled summary; the
// in-flight Verify then fails without recording anything (the canceled
// summary is final), and a second cancel is a clear refusal, not a
// silent success.
func TestVerifyCancelClosesLiveRun(t *testing.T) {
	t.Setenv("ATASK_DB_URL", "")
	t.Setenv("ATASK_DB", "")
	f := newGitFixture(t)
	e := f.realClockEngineWithLease(orphanTestLease, orphanPulseInterval)
	id := f.addWith("cancelme", "sleep 3")
	s, err := e.Claim(f.ctx, app.ClaimRequest{TaskID: &id})
	if err != nil {
		t.Fatal(err)
	}
	f.commit(s.Workspace, "c.txt", "c")

	vctx, cancel := context.WithCancel(f.ctx)
	verifyDone := make(chan struct{})
	var verifyErr error
	go func() {
		defer close(verifyDone)
		_, verifyErr = e.Verify(vctx, s.Token, verification.ModeComplete)
	}()
	t.Cleanup(func() { cancel(); <-verifyDone })

	deadline := time.Now().Add(verifyingWait)
	for time.Now().Before(deadline) {
		if v, err := e.Show(f.ctx, f.proj.ID, string(id), false); err == nil && v.Status == task.StatusVerifying {
			break
		}
		select {
		case <-verifyDone:
			t.Fatalf("verify ended before the task reached verifying: %v", verifyErr)
		case <-time.After(verifyingPoll):
		}
	}
	if f.status(string(id)) != task.StatusVerifying {
		t.Fatalf("task never reached verifying within %s", verifyingWait)
	}

	res, err := e.CancelVerify(f.ctx, s.Token)
	if err != nil {
		t.Fatal(err)
	}
	if res.TaskID != id || res.RunID == 0 {
		t.Fatalf("cancel result does not name the run and task: %+v", res)
	}
	if !strings.Contains(res.Message, "canceled") {
		t.Fatalf("cancel result message does not say the run was closed: %q", res.Message)
	}

	runState := func() (status, summary string) {
		t.Helper()
		db, err := sql.Open("sqlite", f.path)
		if err != nil {
			t.Fatal(err)
		}
		defer discard.CloseReadOnly(db)
		if err := db.QueryRow(`SELECT status, summary FROM verification_runs WHERE id = ?`, res.RunID).Scan(&status, &summary); err != nil {
			t.Fatal(err)
		}
		return status, summary
	}
	if status, summary := runState(); status != string(sqlite.RunError) || !strings.HasPrefix(summary, "canceled:") {
		t.Fatalf("run %d reads %s/%q, want error with the canceled summary", res.RunID, status, summary)
	}

	// The in-flight Verify fails: its run was closed under it, and the
	// closer's summary is final.
	<-verifyDone
	if verifyErr == nil {
		t.Fatal("the canceled run's Verify returned success")
	}
	wantCode(t, verifyErr, fault.CodeConflict)
	if status, summary := runState(); status != string(sqlite.RunError) || !strings.HasPrefix(summary, "canceled:") {
		t.Fatalf("the canceled run's record was overwritten after the run joined: %s/%q", status, summary)
	}

	// Nothing is running any more: a second cancel is a clear refusal.
	_, err = e.CancelVerify(f.ctx, s.Token)
	wantCode(t, err, fault.CodeInvalidInput)
}
