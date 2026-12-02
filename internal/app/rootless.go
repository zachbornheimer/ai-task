package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
)

// AddProject creates a rootless project (no repository, no target branch),
// stored exactly like general. A name that already exists returns that
// project unchanged. Like InitProject it is trusted configuration and is
// not part of the public at.Engine.
func (e *Engine) AddProject(ctx context.Context, name string) (project.Project, error) {
	name = strings.TrimSpace(name)
	return e.ensureProjectByName(ctx, name, func(now time.Time) (project.Project, error) {
		p := project.Project{ID: project.NewID(), Name: name, MaxAttempts: project.DefaultMaxAttempts, CreatedAt: now, UpdatedAt: now}
		return p, p.Validate()
	})
}

// ensureProjectByName returns the project a name resolves to, creating it
// with build when no such project exists yet. The create is idempotent
// under concurrency: the storage layer's unique rootless-name index
// rejects the second insert of the same name, and the loser re-reads and
// returns the winner's project — a name key can never name two projects
// again, so `atask --project NAME` stays resolvable. The pre-read keeps
// the common case one write instead of insert-then-retry.
func (e *Engine) ensureProjectByName(ctx context.Context, name string, build func(now time.Time) (project.Project, error)) (project.Project, error) {
	var p project.Project
	err := e.store.Write(ctx, func(tx *sqlite.Tx) error {
		if existing, ok, err := tx.GetProjectByName(name); err != nil {
			return err
		} else if ok {
			p = existing
			return nil
		}
		created, err := build(e.now())
		if err != nil {
			return err
		}
		p = created
		return tx.InsertProject(p)
	})
	if sqlite.IsUniqueViolation(err) {
		// Another creator won the race; its row is committed. The name
		// may still be ambiguous on a board carrying pre-repair
		// duplicates, in which case the re-read reports that and the
		// caller sees the ambiguity instead of a duplicate insert.
		var existing project.Project
		if rerr := e.store.Read(ctx, func(tx *sqlite.Tx) error {
			var ok bool
			var err error
			existing, ok, err = tx.GetProjectByName(name)
			if err != nil {
				return err
			}
			if !ok {
				return errNoProjectAfterConflict
			}
			return nil
		}); rerr == nil {
			return existing, nil
		}
	}
	return p, err
}

// errNoProjectAfterConflict marks the astronomically rare case where the
// insert conflicted on the project id, not the name: re-reading by name
// finds nothing and the original error is returned.
var errNoProjectAfterConflict = errors.New("project id already registered")
