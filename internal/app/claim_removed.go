package app

import (
	"context"
	"fmt"
	"time"

	"github.com/zachbornheimer/ai-task/internal/execution"
	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/workspace"
)

// An attempt whose workspace was removed can do no more work, and the token
// stored with it may be gone too. Such a live claim is taken over by task id
// at once instead of holding the task for the rest of its lease.

func (e *Engine) provisions() workspace.ProvisionStore {
	return workspace.ProvisionStore{Dir: DefaultSessionRoot(e.store.Path()) + ".provisioned"}
}

// recordProvision is what later allows the takeover. Failing to record only
// leaves the claim protected until its lease expires, so it never fails a claim.
func (e *Engine) recordProvision(id task.ID, seq int, dir string) {
	_ = e.provisions().Record(string(id), seq, dir)
}

// removedAttempt is the id of the task's open attempt when this host set up its
// workspace and that workspace has since been removed, else 0. It runs Git, so
// it is called outside any transaction.
func (e *Engine) removedAttempt(ctx context.Context, id task.ID) int64 {
	var a *execution.Attempt
	var proj project.Project
	err := e.store.Read(ctx, func(tx *sqlite.Tx) error {
		r, err := tx.GetRecord(id)
		if err != nil {
			return err
		}
		a = r.Attempt
		proj, err = tx.GetProject(r.Task.ProjectID)
		return err
	})
	// An unreadable task is reported by the claim itself.
	if err != nil || a == nil || !a.LeaseActive(e.now()) || a.WorkspacePath == "" || !e.provisions().Has(string(id), a.Seq, a.WorkspacePath) {
		return 0
	}
	if proj.Rootless() {
		if !workspace.Missing(a.WorkspacePath) {
			return 0
		}
	} else if !e.manager(proj).Removed(ctx, workspace.TaskBranch(string(id)), a.WorkspacePath) {
		return 0
	}
	return a.ID
}

// supersedeRemoved ends r's attempt, found removed, and returns the task as it
// stands without it. The claim that follows still applies every other rule.
func supersedeRemoved(tx *sqlite.Tx, r sqlite.Record, now time.Time) (sqlite.Record, error) {
	a := r.Attempt
	if err := tx.EndAttempt(a.ID, execution.EndSuperseded, now); err != nil {
		return r, err
	}
	note := execution.LogEntry{Note: fmt.Sprintf("attempt %d was superseded: its workspace %s was removed", a.Seq, a.WorkspacePath)}
	if _, err := tx.InsertLog(r.Task.ID, a.ID, note, now); err != nil {
		return r, err
	}
	return tx.GetRecord(r.Task.ID)
}

// ClaimRemoved takes over the live claim of id only when its workspace was
// removed; the task id alone grants nothing otherwise.
func (e *Engine) ClaimRemoved(ctx context.Context, id task.ID) (Session, error) {
	if e.removedAttempt(ctx, id) == 0 {
		return Session{}, fault.New(fault.CodeConflict, "%s has no removed workspace to take over: run `atask verify complete` without an id from its workspace, or `atask claim %s` first if it is not claimed", id, id)
	}
	return e.Claim(ctx, ClaimRequest{TaskID: &id})
}
