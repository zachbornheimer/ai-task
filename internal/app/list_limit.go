package app

import (
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
	"github.com/zachbornheimer/ai-task/internal/task"
)

const (
	// DefaultHistoryLimit is how many completed or archived tasks a listing
	// returns when the query sets no Limit: the history only grows, and an
	// unbounded page of it is minutes on a remote board.
	DefaultHistoryLimit = 200
	// NoLimit as ListQuery.Limit lifts the bound.
	NoLimit = -1
)

// listed is a record that passed a listing's filter, with the project its
// view is built against and its derived status.
type listed struct {
	rec    *sqlite.Record
	proj   project.Project
	status task.Status
}

// historyLimit is the bound a query applies, and Limit 0 means the default.
// Every filter that can return finished work is bounded; ready, blocked,
// draft and open list only unfinished work, which is never paged.
func historyLimit(f Filter, limit int) int {
	switch f {
	case FilterComplete, FilterArchived, FilterAll:
	default:
		return NoLimit
	}
	switch {
	case limit == 0:
		return DefaultHistoryLimit
	case limit < 0:
		return NoLimit
	}
	return limit
}
