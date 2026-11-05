package app

import (
	"context"
	"sync"

	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
	"github.com/zachbornheimer/ai-task/internal/task"
)

// PruneResult lists what PruneWorkspaces removed.
type PruneResult struct {
	Removed []string `json:"removed"`
}

// PruneWorkspaces removes the worktrees of complete and archived tasks
// (live and quarantined) and the quarantined directories of every other
// task whose current attempt is not running under an unended lease. A
// task that is claimed or being verified keeps everything: a quarantined
// process may still be alive, and an explicit prune is the operator's
// decision to stop caring about it.
func (e *Engine) PruneWorkspaces(ctx context.Context, pid project.ID) (PruneResult, error) {
	var res PruneResult
	proj, err := e.Project(ctx, pid)
	if err != nil {
		return res, err
	}
	now := e.now()
	var records []sqlite.Record
	if err := e.store.Read(ctx, func(tx *sqlite.Tx) error {
		var err error
		records, err = tx.ListRecords(pid, sqlite.ScopeAll, now, proj.MaxAttempts)
		return err
	}); err != nil {
		return res, err
	}
	mgr := e.manager(proj)
	for i := range records {
		r := &records[i]
		if r.Task.Kind != task.KindTask {
			continue
		}
		st := r.Status(now, proj.MaxAttempts)
		keepLive := st != task.StatusComplete && st != task.StatusArchived
		if keepLive && st.Active() {
			continue
		}
		removed, err := mgr.Prune(ctx, string(r.Task.ID), keepLive)
		res.Removed = append(res.Removed, removed...)
		if err != nil {
			return res, err
		}
	}
	if res.Removed == nil {
		res.Removed = []string{}
	}
	return res, nil
}

// pruneTracker joins detached prune work when the engine closes. A
// completed task's quarantined directories are removed off the request's
// critical path (the caller already has its result), so the work runs in
// a goroutine the engine owns; it uses only the workspace manager, never
// the store, so it is safe to finish after the request returns. Close
// joins the work; an engine that is never closed simply never joins, and
// the goroutine finishes in the background of the still-running process.
type pruneTracker struct {
	mu     sync.Mutex
	wg     sync.WaitGroup
	closed bool
}

// detach hands fn to one background goroutine. Once wait has been called
// the engine is closing and no goroutine may be spawned past it, so fn
// runs inline instead.
func (p *pruneTracker) detach(fn func()) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		fn()
		return
	}
	p.wg.Add(1)
	p.mu.Unlock()
	go func() {
		defer p.wg.Done()
		fn()
	}()
}

// wait marks the tracker closed and joins every detached prune. The wait
// is unbounded but so is a prune: local directory removal bounded by the
// workspace manager's own work, so no timeout policy is invented here.
func (p *pruneTracker) wait() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.wg.Wait()
}
