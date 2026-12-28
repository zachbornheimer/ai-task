//go:build wip

// Unfinished draft for ZYS-15246: replaces runList in plan.go. It needs
// ListQuery.Projects, ListQuery.NoSummary and GroupView.Projects in
// internal/app. See the draft PR.

package cli

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/task"
)

// listCoverage says what a listing searched and how much of it is shown.
type listCoverage struct {
	Scope      string   `json:"scope"` // project, organization or all
	Projects   []string `json:"projects,omitempty"`
	Searched   int      `json:"searched_projects"`
	Registered int      `json:"registered_projects"`
	Shown      int      `json:"shown"`
	Matched    int      `json:"matched"`
	Truncated  bool     `json:"truncated"`
	Note       string   `json:"note,omitempty"`
}

type indexTask struct {
	ID       task.ID     `json:"id"`
	Kind     task.Kind   `json:"kind"`
	Key      string      `json:"key,omitempty"`
	Title    string      `json:"title"`
	Status   task.Status `json:"status"`
	Projects []string    `json:"projects,omitempty"` // first is the home
	Group    task.ID     `json:"group,omitempty"`
}

const widerScope = "--all-projects, --org NAME or --project NAME searches others"

// listScope chooses the projects a listing searches: the named one, an
// organization's, every one, or else the project of the working directory.
// It never widens on its own.
func listScope(ctx context.Context, c *ctxt, e *app.Engine, org string, all bool) (app.ListQuery, listCoverage, error) {
	var q app.ListQuery
	var cov listCoverage
	selector := strings.TrimSpace(c.g.project)
	if (org != "" && all) || (selector != "" && (org != "" || all)) {
		return q, cov, usage("choose one scope: --project NAME (or ATASK_PROJECT), --org NAME or --all-projects")
	}
	if selector == "" && org == "" && c.env.Getenv("ATASK_ALL_PROJECTS") == "1" {
		all = true
	}
	var scoped project.Project
	if org == "" && !all {
		dir := ""
		if selector == "" {
			dir = c.env.Cwd
		}
		var err error
		if scoped, err = e.ResolveProject(ctx, selector, dir); err != nil {
			return q, cov, err
		}
	}
	registered, err := e.Projects(ctx)
	if err != nil {
		return q, cov, err
	}
	cov.Registered = len(registered)
	switch {
	case all:
		cov.Scope, cov.Searched = "all", len(registered)
		return q, cov, nil
	case org != "":
		cov.Scope = "organization"
		for i := range registered {
			if inOrg(registered[i], org) {
				q.Projects = append(q.Projects, registered[i].ID)
				cov.Projects = append(cov.Projects, registered[i].Name)
			}
		}
		if len(q.Projects) == 0 {
			return q, cov, fault.New(fault.CodeInvalidInput, "no registered project belongs to organization %q; see `atask projects`, or search everything with --all-projects", org)
		}
	default:
		cov.Scope, q.ProjectID = "project", scoped.ID
		cov.Projects = []string{scoped.Name}
		if selector == "" && scoped.IsGeneral() {
			cov.Note = "this directory is in no registered project, so only general was searched"
		}
	}
	cov.Searched = len(cov.Projects)
	if cov.Searched < cov.Registered {
		if cov.Note != "" {
			cov.Note += "; "
		}
		cov.Note += widerScope
	}
	return q, cov, nil
}

// inOrg reports whether a registered project belongs to an organization:
// its name is ORG:NAME, or its repository sits in a directory named ORG.
func inOrg(p project.Project, org string) bool {
	key := project.NameKey(org)
	if key == "" {
		return false
	}
	if prefix, _, ok := strings.Cut(p.Name, ":"); ok && project.NameKey(prefix) == key {
		return true
	}
	return p.RootPath != "" && project.NameKey(filepath.Base(filepath.Dir(p.RootPath))) == key
}
