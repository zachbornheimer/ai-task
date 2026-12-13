package app

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zachbornheimer/ai-task/internal/execution"
	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/workspace"
)

// DefaultSessionRoot places rootless claim tokens beside the database, or
// in the local state directory when the database is remote.
func DefaultSessionRoot(dbPath string) string {
	if sqlite.IsPostgresURL(dbPath) {
		return filepath.Join(localStateRoot(), "sessions")
	}
	if dbPath == ":memory:" {
		return filepath.Join(os.TempDir(), "atask-sessions")
	}
	return filepath.Join(filepath.Dir(dbPath), "sessions")
}

func (e *Engine) sessions() workspace.SessionStore {
	return workspace.SessionStore{Dir: DefaultSessionRoot(e.store.Path())}
}

// live reports whether the stored token still owns a live claim.
func (e *Engine) live(ctx context.Context, tok execution.Token) bool {
	now := e.now()
	live := false
	_ = e.store.Read(ctx, func(tx *sqlite.Tx) error {
		auth, err := tx.AttemptByDigest(tok.Digest())
		if err != nil {
			return err
		}
		live = execution.Authorize(auth.Attempt, auth.CurrentSeq, now) == nil
		return nil
	})
	return live
}

// liveSessions lists the stored sessions of this engine's cwd whose claim is
// still live. Stale snapshots never unlink a successor's token file.
func (e *Engine) liveSessions(ctx context.Context) []workspace.StoredSession {
	var out []workspace.StoredSession
	for _, v := range e.sessions().ForCwd(e.cwd) {
		if e.live(ctx, execution.Token(v.Token)) && e.runtime.Allows(v.Runtime) {
			out = append(out, v)
		}
	}
	return out
}

// AmbientToken returns the token of the one live claim made from this
// engine's directory, else of the one live claim whose attempt workspace is
// this directory, else "".
//
// The second case is the spawned worker: the host claims the objective and
// starts the worker inside the workspace that attempt owns, but a worktree
// atask did not create holds no stored token, so the attempt's own workspace
// is the worker's claim identity. The runtime filter is unchanged, so a
// caller bound to a runtime selects only its own runtime's claim and an
// unbound caller selects only an unbound claim. Several candidates are
// ambiguous: the caller must pass the token.
func (e *Engine) AmbientToken(ctx context.Context) (execution.Token, error) {
	if e.cwd == "" {
		return "", nil
	}
	found := e.liveSessions(ctx)
	fromWorkspace := false
	if len(found) == 0 {
		var err error
		if found, err = e.workspaceSessions(ctx); err != nil {
			return "", err
		}
		fromWorkspace = len(found) > 0
	}
	switch len(found) {
	case 0:
		return "", nil
	case 1:
		return execution.Token(found[0].Token), nil
	}
	ids := make([]string, len(found))
	for i, v := range found {
		ids[i] = v.TaskID
	}
	sort.Strings(ids)
	if fromWorkspace {
		// These claims may have been made from elsewhere and own this
		// directory as their attempt workspace, so the sentence says what
		// is true of every candidate: each one owns the directory.
		return "", fault.New(fault.CodeInvalidInput, "several claims own this directory; pass the token (tasks: %s)", strings.Join(ids, ", "))
	}
	return "", fault.New(fault.CodeInvalidInput, "several claims were made from this directory; pass the token (tasks: %s)", strings.Join(ids, ", "))
}

// workspaceSessions returns the stored sessions this engine's runtime may act
// on whose live claim's attempt workspace is this engine's directory, whatever
// directory the claim itself was made from. A worktree claim records its
// claim directory in the session file and its workspace on the attempt, so a
// worker the host started in that workspace resolves the claim here. Canonical
// paths keep a symlinked or trailing-slash spelling of one directory from
// missing the attempt, and the scan stops at two: the caller only has to tell
// one candidate from several, and each further candidate costs a store read.
//
// A claim the runtime cannot resolve stops the scan instead of counting as a
// miss: an unresolved candidate tells one from several no better than a
// resolved one, and returning the single resolved candidate out of an
// ambiguous set would adopt the wrong claim.
func (e *Engine) workspaceSessions(ctx context.Context) ([]workspace.StoredSession, error) {
	stored, err := e.sessions().AllChecked()
	if err != nil {
		return nil, fault.Wrap(err, fault.CodeNotReady, "read the session store")
	}
	here := canonicalDir(e.cwd)
	var out []workspace.StoredSession
	for _, v := range stored {
		if len(out) > 1 {
			break
		}
		if !e.runtime.Allows(v.Runtime) {
			continue
		}
		tok := execution.Token(v.Token)
		if !e.live(ctx, tok) {
			continue
		}
		view, err := e.Whoami(ctx, tok)
		if err != nil {
			return nil, fault.Wrap(err, fault.CodeNotReady, "resolve the claim of task %s", v.TaskID)
		}
		if view.Attempt == nil || view.Attempt.Workspace == "" {
			continue
		}
		if canonicalDir(view.Attempt.Workspace) == here {
			out = append(out, v)
		}
	}
	return out, nil
}

// canonicalDir resolves dir's symlinks, keeping the caller's path when it
// does not resolve.
func canonicalDir(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return filepath.Clean(dir)
}

// liveClaimFromCwd returns the live claim of id made from this directory.
func (e *Engine) liveClaimFromCwd(ctx context.Context, id task.ID) (Session, bool) {
	v, ok := e.sessions().Find(e.cwd, string(id))
	if !ok || !e.runtime.Allows(v.Runtime) || !e.live(ctx, execution.Token(v.Token)) {
		return Session{}, false
	}
	tok := execution.Token(v.Token)
	view, err := e.Whoami(ctx, tok)
	if err != nil || view.Attempt == nil {
		return Session{}, false
	}
	s := Session{Task: view, Token: tok, AttemptSeq: view.Attempt.Seq, LeaseUntil: view.Attempt.LeaseExpiresAt, Resumed: view.Attempt.Seq > 1, Workspace: view.Attempt.Workspace}
	if view.Handoff != nil {
		s.Handoff = *view.Handoff
	}
	return s, true
}

// OrphanedRuntimeClaims lists the tasks claimed from this directory by an
// interactive runtime this engine is not bound to: the claims a caller whose
// runtime registration lapsed can no longer reach by ambient discovery. It
// grants nothing; it only names what `atask claim <id>` can take back, so
// finished and archived tasks are left out.
func (e *Engine) OrphanedRuntimeClaims(ctx context.Context) []string {
	var ids []string
	for _, v := range e.sessions().ForCwd(e.cwd) {
		if v.Runtime == nil || e.runtime.Allows(v.Runtime) {
			continue
		}
		// Session files outlive a finished claim, and `atask claim` cannot
		// take back a completed or archived task: name only recoverable ones.
		view, err := e.Whoami(ctx, execution.Token(v.Token))
		if err != nil || view.Status == task.StatusComplete || view.Status == task.StatusArchived {
			continue
		}
		ids = append(ids, v.TaskID)
	}
	sort.Strings(ids)
	return ids
}

// storeRootlessToken records the token of a rootless claim under the state
// directory, replacing any earlier claim's file for the same task (takeover).
func (e *Engine) storeRootlessToken(s Session) error {
	e.sessions().RemoveTask(string(s.Task.ID))
	return e.sessions().Save(workspace.StoredSession{Cwd: e.cwd, TaskID: string(s.Task.ID), Token: string(s.Token), Runtime: e.runtime})
}
