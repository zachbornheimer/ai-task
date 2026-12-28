//go:build wip

// Unfinished draft for ZYS-15246: replaces list_limit.go. See the draft PR.

package app

import (
	"slices"
	"time"

	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
	"github.com/zachbornheimer/ai-task/internal/task"
)

// DefaultListLimit is how many tasks, and how many groups, `atask list`
// shows unless the caller asks for more.
const DefaultListLimit = 50

// listed is a row that passed a listing's filter: a task, whose view is
// built after the bound against proj, or a group, with its view.
type listed struct {
	rec    *sqlite.Record
	proj   project.Project
	status task.Status
	group  *GroupView
}

func (r listed) finished() bool {
	if r.group != nil {
		return r.group.Complete || r.rec.Task.Archived()
	}
	return r.status == task.StatusComplete || r.status == task.StatusArchived
}

// stamp is when a row was archived, completed or else created.
func (r listed) stamp() time.Time {
	switch {
	case r.rec.Task.ArchivedAt != nil:
		return *r.rec.Task.ArchivedAt
	case r.rec.CompletedAt != nil:
		return *r.rec.CompletedAt
	}
	return r.rec.Task.CreatedAt
}

// bound keeps the limit rows most worth listing (unfinished before
// finished, newest first within each) in their original order, and reports
// how many it left out. A limit of 0 keeps everything.
func bound(rows []listed, limit int) (kept []listed, omitted int) {
	if limit <= 0 || len(rows) <= limit {
		return rows, 0
	}
	order := make([]int, len(rows))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		x, y := rows[a], rows[b]
		if xf, yf := x.finished(), y.finished(); xf != yf {
			if xf {
				return 1
			}
			return -1
		}
		return y.stamp().Compare(x.stamp())
	})
	order = order[:limit]
	slices.Sort(order)
	kept = make([]listed, limit)
	for i, j := range order {
		kept[i] = rows[j]
	}
	return kept, len(rows) - limit
}
