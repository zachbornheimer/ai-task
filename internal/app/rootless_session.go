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

// AmbiguousClaims reports several live rootless claims from one directory.
// Each names the task and the token that releases it, so the caller does
// not have to read the session files to tell them apart.
type AmbiguousClaims struct {
	Claims []ClaimToken
}

// ClaimToken is one live claim and the token that authorises it.
type ClaimToken struct {
	TaskID string
	Token  string
}

func (a AmbiguousClaims) Error() string { return a.asFault().Error() }

func (a AmbiguousClaims) Unwrap() error { return a.asFault() }

// asFault is the coded form: one "task=token" pair per live claim, so a
// caller holding only the ids can release without reading session files.
func (a AmbiguousClaims) asFault() *fault.Error {
	parts := make([]string, len(a.Claims))
	for i, c := range a.Claims {
		parts[i] = c.TaskID + "=" + c.Token
	}
	return fault.New(fault.CodeInvalidInput, "several claims were made from this directory; pass one token, or `atask claim release <task-id>` for one of them (%s)", strings.Join(parts, ", "))
}

// ambiguousClaims is the refusal for several live claims from this directory.
func ambiguousClaims(found []workspace.StoredSession) error {
	claims := make([]ClaimToken, len(found))
	for i, v := range found {
		claims[i] = ClaimToken{TaskID: v.TaskID, Token: v.Token}
	}
	sort.Slice(claims, func(i, j int) bool { return claims[i].TaskID < claims[j].TaskID })
	return AmbiguousClaims{Claims: claims}
}

// AmbientToken returns the token of the one live rootless claim made from
// this engine's directory, or "" when there is none. Several claims from
// one directory are ambiguous: the error names each task and its token.
func (e *Engine) AmbientToken(ctx context.Context) (execution.Token, error) {
	if e.cwd == "" {
		return "", nil
	}
	found := e.liveSessions(ctx)
	switch len(found) {
	case 0:
		return "", nil
	case 1:
		return execution.Token(found[0].Token), nil
	}
	return "", ambiguousClaims(found)
}

// LiveClaimFromCwd returns the live claim of id made from this directory.
// A claim made from another directory is absent, so naming the id does not
// release a claim this directory does not hold.
func (e *Engine) LiveClaimFromCwd(ctx context.Context, id task.ID) (Session, bool) {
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

// storeRootlessToken records the token of a rootless claim under the state
// directory, replacing any earlier claim's file for the same task (takeover).
func (e *Engine) storeRootlessToken(s Session) error {
	e.sessions().RemoveTask(string(s.Task.ID))
	return e.sessions().Save(workspace.StoredSession{Cwd: e.cwd, TaskID: string(s.Task.ID), Token: string(s.Token), Runtime: e.runtime})
}
