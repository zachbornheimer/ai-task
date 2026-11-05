package app_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/discard"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// interruptCheckStarted reports whether the run has begun executing a
// check: openCheckLog creates the check's log file first thing.
func interruptCheckStarted(files []string) bool {
	for _, name := range files {
		if strings.HasSuffix(name, ".log") {
			return true
		}
	}
	return false
}

// startInterruptedVerify starts `verify complete` on a sleeping check in
// this process, the way startSleepingVerify does, waits until the sleeping
// check is executing, and returns the engine plus a join function that
// waits for Verify to end and reports its error.
func startInterruptedVerify(t *testing.T, f *fixture) (*app.Engine, func() error) {
	t.Helper()
	e := f.realClockEngineWithLease(orphanTestLease, orphanPulseInterval)
	id := f.addWith("interrupt", "sleep 30")
	s, err := e.Claim(f.ctx, app.ClaimRequest{TaskID: &id})
	if err != nil {
		t.Fatal(err)
	}
	f.commit(s.Workspace, "i.txt", "i")
	vctx, cancel := context.WithCancel(f.ctx)
	verifyDone := make(chan struct{})
	var verifyErr error
	go func() {
		defer close(verifyDone)
		_, verifyErr = e.Verify(vctx, s.Token, verification.ModeComplete)
	}()
	// Registered after f's TempDir cleanup, so it runs before it: the run
	// must be canceled and joined before its files are removed. join is
	// idempotent, so the test body can join first and the cleanup again.
	join := func() error {
		cancel()
		<-verifyDone
		return verifyErr
	}
	t.Cleanup(func() { _ = join() })
	// Verify blocks for the whole run, so the run's own row and check logs
	// are the only signals that the sleeping check is executing.
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer discard.CloseReadOnly(db)
	var runID int64
	deadline := time.Now().Add(verifyingWait)
	for time.Now().Before(deadline) {
		if runID == 0 {
			_ = db.QueryRow(`SELECT id FROM verification_runs WHERE status = 'running' ORDER BY id DESC LIMIT 1`).Scan(&runID)
		}
		if runID != 0 {
			if rl, err := e.RunLog(f.ctx, runID); err == nil && interruptCheckStarted(rl.Files) {
				return e, join
			}
		}
		select {
		case <-verifyDone:
			t.Fatalf("verify ended before its sleeping check was running: %v", verifyErr)
		case <-time.After(verifyingPoll):
		}
	}
	t.Fatalf("the run's sleeping check never started within %s", verifyingWait)
	return nil, join
}

// TestInterruptClosesLiveRunAsError: InterruptLiveRuns closes every running
// run this process owns as an error carrying the reason, cancels the
// verifying context (so no check process outlives the claim), and the
// in-flight Verify reports the interruption.
func TestInterruptClosesLiveRunAsError(t *testing.T) {
	t.Setenv("ATASK_DB_URL", "")
	t.Setenv("ATASK_DB", "")
	f := newGitFixture(t)
	e, join := startInterruptedVerify(t, f)

	const reason = "interrupted: test"
	closed, err := e.InterruptLiveRuns(f.ctx, reason)
	if err != nil {
		t.Fatal(err)
	}
	if closed != 1 {
		t.Fatalf("InterruptLiveRuns closed %d runs, want the 1 this process owns", closed)
	}
	verifyErr := join()
	if verifyErr == nil {
		t.Fatal("the interrupted verify completed instead of failing")
	}
	if !strings.Contains(verifyErr.Error(), reason) {
		t.Fatalf("verify error does not name the interrupt: %v", verifyErr)
	}

	// The close is final and guarded: a second sweep finds nothing to close
	// (rather than rewriting the run it just closed), and the summary the
	// first closer wrote survives.
	again, err := e.InterruptLiveRuns(f.ctx, "interrupted: a second reason that must not stick")
	if err != nil {
		t.Fatal(err)
	}
	if again != 0 {
		t.Fatalf("a second sweep reported %d runs closed, want 0: a closed run is not re-closed", again)
	}

	var status, summary string
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer discard.CloseReadOnly(db)
	if err := db.QueryRow(`SELECT status, summary FROM verification_runs ORDER BY id DESC LIMIT 1`).Scan(&status, &summary); err != nil {
		t.Fatal(err)
	}
	if status != "error" || summary != reason {
		t.Fatalf("run = %s %q, want error %q", status, summary, reason)
	}
}
