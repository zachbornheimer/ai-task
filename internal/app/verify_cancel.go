package app

import (
	"context"
	"fmt"

	"github.com/zachbornheimer/ai-task/internal/execution"
	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// CancelVerify closes the caller's live `verify complete` run: the escape
// hatch for a verification that wedged. The run is closed as an error
// carrying a canceled summary — fenced, so only a still-running run can be
// canceled — and the claim stays live: the attempt is not ended, so the
// worker can repair and verify again under the same session. The in-flight
// Verify fails on its next fence (see errRunClosed) without recording
// anything; the canceled run's status and summary are final.
func (e *Engine) CancelVerify(ctx context.Context, token execution.Token) (VerifyResult, error) {
	now := e.now()
	var res VerifyResult
	err := e.store.Write(ctx, func(tx *sqlite.Tx) error {
		a, err := e.authorize(tx, token, now)
		if err != nil {
			return err
		}
		res.TaskID = a.TaskID
		res.Mode = verification.ModeComplete
		runID, err := tx.RunningCompleteRun(a.ID)
		if err != nil {
			return err
		}
		if runID == 0 {
			return fault.New(fault.CodeInvalidInput, "%s has no `verify complete` run to cancel", a.TaskID)
		}
		res.RunID = runID
		actor := e.actor
		if actor == "" {
			actor = "the caller"
		}
		summary := sqlite.CanceledPrefix + " " + actor + " canceled this run"
		closed, err := tx.CloseRunIfRunning(runID, sqlite.RunError, summary, now)
		if err != nil {
			return err
		}
		if !closed {
			// The run finished between the read and this write; it was
			// not canceled and nothing changed.
			return fault.New(fault.CodeConflict, "%s: run %d finished before it could be canceled", a.TaskID, runID)
		}
		res.Summary = summary
		return nil
	})
	if err != nil {
		return VerifyResult{}, err
	}
	e.notify()
	res.Status = e.statusOf(ctx, res.TaskID)
	res.Message = fmt.Sprintf("verification run %d was canceled and closed; the claim stays live, verify again when ready", res.RunID)
	return res, nil
}
