package app

import (
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// fault is the test seam for crash injection: a non-nil error at a point
// makes the operation stop exactly there, as a killed process would.
func (e *Engine) fault(point string) error {
	if e.faults == nil {
		return nil
	}
	return e.faults(point)
}

// completionSpec is what one completion pins: the contract, regression and
// submission the checks ran against.
type completionSpec struct {
	proj        project.Project
	taskID      task.ID
	attemptID   int64 // single-task
	runID       int64
	submission  int64
	owner       string // token digest (attempt or job owner)
	contractRev int
	regression  string // digest pinned at preparation
	policy      verification.Policy
	source      string // the task's submitted revision
}
