package app

import (
	"context"
	"time"

	"github.com/zachbornheimer/ai-task/internal/project"
)

const recommendProject = "no project attached; run `atask init` here or pass --project so claim can use a worktree"

// EnsureGeneral returns the default project (named general), creating it
// on first use. Filing work never requires an enrolled repo. Like every
// by-name creation it is idempotent under concurrency (see
// ensureProjectByName).
func (e *Engine) EnsureGeneral(ctx context.Context) (project.Project, error) {
	return e.ensureProjectByName(ctx, project.GeneralName, func(now time.Time) (project.Project, error) {
		p := project.Project{
			ID:          project.NewID(),
			Name:        project.GeneralName,
			MaxAttempts: project.DefaultMaxAttempts,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		return p, p.Validate()
	})
}
