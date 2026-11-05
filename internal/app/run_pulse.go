package app

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/zachbornheimer/ai-task/internal/execution"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
)

// liveRunHandle is one run this process is executing: how to stop its
// verifying context, and why it was stopped from outside its own checks
// (a signal trap, or InterruptLiveRuns).
type liveRunHandle struct {
	stop func(error)
	mu   sync.Mutex
	// cause is set before stop is called; read on run unwind.
	cause error
}

// interrupt stops the run's verifying context with the reason it was
// stopped. The cause is recorded first: the run's own error path can land
// between the cancel and the pulse goroutine's unwind, and the pulse
// re-asserts the reason over whatever collateral error it recorded.
func (h *liveRunHandle) interrupt(cause error) {
	h.mu.Lock()
	h.cause = cause
	h.mu.Unlock()
	h.stop(cause)
}

// interrupted is why the run was stopped from outside, if it was.
func (h *liveRunHandle) interrupted() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cause
}

// liveRuns tracks the runs this process is executing, keyed per engine: a
// signal trap or InterruptLiveRuns closes them as errors and cancels their
// verifying contexts, so no check process outlives its claim when the
// verifying process is told to stop. Entries are cleaned up as each run
// ends; nothing here outlives a run.
var liveRuns = struct {
	mu       sync.Mutex
	byEngine map[*Engine]map[int64]*liveRunHandle
}{byEngine: map[*Engine]map[int64]*liveRunHandle{}}

func registerLiveRun(e *Engine, runID int64, h *liveRunHandle) {
	liveRuns.mu.Lock()
	defer liveRuns.mu.Unlock()
	if liveRuns.byEngine[e] == nil {
		liveRuns.byEngine[e] = map[int64]*liveRunHandle{}
	}
	liveRuns.byEngine[e][runID] = h
}

func unregisterLiveRun(e *Engine, runID int64) {
	liveRuns.mu.Lock()
	defer liveRuns.mu.Unlock()
	delete(liveRuns.byEngine[e], runID)
	if len(liveRuns.byEngine[e]) == 0 {
		delete(liveRuns.byEngine, e)
	}
}

// cancelLiveRun stops one live run of this engine with the reason it was
// stopped, if the engine is still executing it.
func cancelLiveRun(e *Engine, runID int64, cause error) {
	liveRuns.mu.Lock()
	h, ok := liveRuns.byEngine[e][runID]
	liveRuns.mu.Unlock()
	if ok {
		h.interrupt(cause)
	}
}

// signalName is how a trapped signal is named in a run's summary.
func signalName(s os.Signal) string {
	switch s {
	case syscall.SIGTERM:
		return "SIGTERM"
	case syscall.SIGHUP:
		return "SIGHUP"
	default:
		return s.String()
	}
}

// heartbeatWithPulse is heartbeat plus a run pulse: while the run executes
// it stamps the run's heartbeat every renewal interval, so a run whose
// process died is recognizably stale (see Tx.ReconcileRuns). SIGTERM and
// SIGHUP are trapped for the run's lifetime: the signal closes the run as
// an error naming it and cancels the verifying context, so the CLI dies
// through its error path (exit non-zero) with no orphaned check process,
// and the trap never outlives the run.
func (e *Engine) heartbeatWithPulse(ctx context.Context, token execution.Token, lease time.Duration, runID int64) (context.Context, func() error) {
	runCtx, stopRun := context.WithCancelCause(ctx)
	opCtx, stopLease := e.heartbeat(runCtx, token, lease)
	pctx, cancelPulse := context.WithCancel(ctx)
	handle := &liveRunHandle{stop: stopRun}
	done := make(chan struct{})
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGHUP)
	registerLiveRun(e, runID, handle)
	go func() {
		defer close(done)
		defer signal.Stop(sig)
		defer unregisterLiveRun(e, runID)
		t := time.NewTicker(e.renewalInterval(lease))
		defer t.Stop()
		for {
			select {
			case <-pctx.Done():
				// The run has unwound (stop was called). If it was
				// interrupted, its own error path may have recorded the
				// collateral context error instead of the interruption
				// (a snapshot cut short); re-assert the reason. A run
				// that concluded on its own is left as it concluded.
				if cause := handle.interrupted(); cause != nil {
					_ = e.store.Write(context.Background(), func(tx *sqlite.Tx) error {
						return tx.ReassertInterruptedRun(runID, cause.Error(), e.now())
					})
				}
				return
			case s := <-sig:
				// Close the run before the checks die: even a hard exit
				// leaves the row saying why, and the cause makes the
				// run's own error path record the same reason. The close is
				// guarded so a run that already concluded (the finalization
				// committing just before the signal) keeps its verdict.
				handle.interrupt(runInterrupt{fmt.Sprintf("interrupted: the verifying process received %s", signalName(s))})
				summary := handle.interrupted().Error()
				_ = e.store.Write(context.Background(), func(tx *sqlite.Tx) error {
					_, err := tx.CloseRunIfRunning(runID, sqlite.RunError, summary, e.now())
					return err
				})
				// This run is closed; the process's other live runs (a group
				// run is not pulse-driven) must not be left `running` either.
				_, _ = e.InterruptLiveRuns(context.Background(), summary)
				return
			case <-t.C:
				// A failed stamp is retried on the next tick; a run
				// unseen for two intervals is what reaping acts on.
				_ = e.store.Write(pctx, func(tx *sqlite.Tx) error { return tx.TouchRun(runID, e.now()) })
			}
		}
	}()
	return opCtx, func() error {
		cancelPulse()
		<-done
		stopRun(context.Canceled)
		return stopLease()
	}
}
