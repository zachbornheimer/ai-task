package app

import (
	"time"

	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// board is the read model a listing assembles in one transaction: the
// records and projects the listing itself already loaded, plus those
// records' check history and requirements loaded set-based. A view built
// on a board resolves its per-row relations from memory and falls back to
// a query for any row the listing did not load.
//
// The board is what keeps a listing flat. Without it a listing pays one
// round trip per relation of every row, which is invisible on a local
// SQLite file and, on a remote store, minutes for a board of any size:
// each round trip costs tens of milliseconds over the network, so a
// thousand-row board pays thousands of them. See the remote-listing
// regression test for the bound this must hold.
//
// Relations are loaded only for the rows the listing shows, and only the
// relations those rows' views read: a completed row pays for neither check
// history (unless it has an attempt) nor requirements (unless it is
// blocked), and a summary loads no relation at all except a group's own
// children and runs.
type board struct {
	tx *sqlite.Tx
	// records are the rows the listing itself loaded; a related task in
	// them resolves without a query.
	records map[task.ID]sqlite.Record
	// projects is the listing's project cache; nil means none was loaded.
	projects map[project.ID]project.Project
	// checkChanges and reqs are the set-based loads of the shown rows'
	// check history and requirements.
	checkChanges map[task.ID][]task.CheckChange
	reqs         map[task.ID][]task.ID
}

// emptyBoard resolves every relation with a query: the single-task paths,
// which list nothing and so preload nothing.
func emptyBoard(tx *sqlite.Tx) *board {
	return &board{tx: tx}
}

// newBoard caches the records and projects a listing already loaded, so a
// view resolves a related row from memory instead of a query. The relations
// a view reads are loaded afterwards by preloadTasks and preloadGroups, for
// the rows the listing shows only.
func newBoard(tx *sqlite.Tx, records []sqlite.Record, projects map[project.ID]project.Project) *board {
	b := &board{tx: tx, projects: projects, records: make(map[task.ID]sqlite.Record, len(records))}
	for i := range records {
		b.records[records[i].Task.ID] = records[i]
	}
	return b
}

// preloadTasks loads the relations the shown rows' views read: check
// history for the rows with an attempt, requirement ids for the blocked
// rows, and the narrow records of those prerequisites and of any shown
// row's parent group the listing did not itself load (an archived task
// under a live group, for example) so the view resolves them from memory.
// Rows that are not shown pay nothing.
func (b *board) preloadTasks(shown []listed) error {
	var attempted, blocked, related []task.ID
	seen := map[task.ID]bool{}
	addRelated := func(id task.ID) {
		if id == "" || seen[id] {
			return
		}
		if _, ok := b.records[id]; ok {
			return
		}
		seen[id] = true
		related = append(related, id)
	}
	for i := range shown {
		m := &shown[i]
		if m.rec.Attempt != nil {
			attempted = append(attempted, m.rec.Task.ID)
		}
		if m.status == task.StatusBlocked {
			blocked = append(blocked, m.rec.Task.ID)
		}
		addRelated(m.rec.Task.ParentID)
	}
	changes, err := b.tx.CheckChangesFor(attempted)
	if err != nil {
		return err
	}
	b.checkChanges = changes
	reqs, err := b.tx.RequirementIDsFor(blocked)
	if err != nil {
		return err
	}
	b.reqs = reqs
	for _, id := range blocked {
		for _, req := range reqs[id] {
			addRelated(req)
		}
	}
	records, err := b.tx.StatusRecordsByIDs(related)
	if err != nil {
		return err
	}
	for i := range records {
		b.records[records[i].Task.ID] = records[i].Record()
	}
	return nil
}

// preloadGroups loads the children and runs of the listed groups set-based,
// the only relation a group view and its own verification read.
func (b *board) preloadGroups(groups []sqlite.Record) error {
	var ids, checkIDs []task.ID
	for i := range groups {
		g := &groups[i]
		ids = append(ids, g.Task.ID)
		if verification.HasRequired(g.Task.Verification.TaskChecks) {
			checkIDs = append(checkIDs, g.Task.ID)
		}
	}
	if err := b.tx.PreloadChildren(ids); err != nil {
		return err
	}
	return b.tx.PreloadRuns(checkIDs)
}

// summaryBoard builds the board a summary reads: its records and projects
// plus the children and runs of its incomplete groups with checks, the only
// relations summarize asks for. Check history and task requirements are not
// loaded: a summary derives status, it renders no view. A board with no
// incomplete group carrying checks loads no relation at all.
func summaryBoard(tx *sqlite.Tx, records []sqlite.Record, projects map[project.ID]project.Project) (*board, error) {
	b := newBoard(tx, records, projects)
	var groups, runIDs []task.ID
	for i := range records {
		r := &records[i]
		if r.Task.Kind != task.KindGroup {
			continue
		}
		groups = append(groups, r.Task.ID)
		if r.CompletedAt == nil && verification.HasRequired(r.Task.Verification.TaskChecks) {
			runIDs = append(runIDs, r.Task.ID)
		}
	}
	if len(runIDs) == 0 {
		return b, nil
	}
	if err := tx.PreloadChildren(groups); err != nil {
		return nil, err
	}
	if err := tx.PreloadRuns(runIDs); err != nil {
		return nil, err
	}
	return b, nil
}

// record resolves one related task: the listing's own row when it loaded
// it, a query when it did not (an archived parent, for example, is not
// part of a live listing).
func (b *board) record(id task.ID) (sqlite.Record, error) {
	if r, ok := b.records[id]; ok {
		return r, nil
	}
	return b.tx.GetRecord(id)
}

// project resolves one project of a listed task: the listing's cache when
// it holds it, a query when it does not. A queried project is remembered,
// so a listing that names several foreign tasks pays each home once.
func (b *board) project(id project.ID) (project.Project, error) {
	if p, ok := b.projects[id]; ok {
		return p, nil
	}
	p, err := b.tx.GetProject(id)
	if err == nil {
		if b.projects == nil {
			b.projects = map[project.ID]project.Project{}
		}
		b.projects[id] = p
	}
	return p, err
}

// changes resolves one task's recorded check changes: the set-based load
// when the listing loaded the task, the per-task query when it did not.
// since filters in memory exactly as the query filters in SQL: a stored
// change lands at or after since's millisecond floor.
func (b *board) changes(id task.ID, since time.Time) ([]task.CheckChange, error) {
	if cs, ok := b.checkChanges[id]; ok {
		out := make([]task.CheckChange, 0, len(cs))
		for _, c := range cs {
			if c.ChangedAt.UnixMilli() >= since.UnixMilli() {
				out = append(out, c)
			}
		}
		return out, nil
	}
	return b.tx.CheckChanges(id, since)
}

// requirementIDs resolves one task's requirement IDs: the set-based load
// when the listing loaded the task, the per-task query when it did not.
func (b *board) requirementIDs(id task.ID) ([]task.ID, error) {
	if ids, ok := b.reqs[id]; ok {
		return ids, nil
	}
	return b.tx.RequirementIDs(id)
}
