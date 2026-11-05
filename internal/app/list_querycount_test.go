package app_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/plan"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// TestListQueryCountIsConstant: a listing's statement count does not grow
// with the number of listed tasks. The per-row queries a listing row can
// cost (its parent record, its check history, a blocked task's requirement
// ids and those tasks' records) load in one query per fact for the whole
// listing instead.
func TestListQueryCountIsConstant(t *testing.T) {
	t.Setenv("ATASK_DB_URL", "")
	t.Setenv("ATASK_DB", "")
	f := newGitFixture(t)
	seedComplete(t, f, 40)
	count40, rows40 := listCompleteStatements(t, f)
	seedComplete(t, f, 200)
	count240, rows240 := listCompleteStatements(t, f)
	if rows40 != 40 || rows240 != 240 {
		t.Fatalf("FilterComplete listed %d rows for 40 tasks and %d for 240; the seeding or the filter is broken", rows40, rows240)
	}
	if count40 != count240 {
		t.Fatalf("List issued %d statements for 40 complete tasks and %d for 240; the count must not grow with the number of rows", count40, count240)
	}
	if count240 > 40 {
		t.Fatalf("List issued %d statements, want <= 40", count240)
	}
}

// TestListLimitCapsCompleteRows: a positive Limit caps the rows a listing
// returns and reports that it truncated; a negative Limit returns every
// row. The cap never changes the summary.
func TestListLimitCapsCompleteRows(t *testing.T) {
	t.Setenv("ATASK_DB_URL", "")
	t.Setenv("ATASK_DB", "")
	f := newGitFixture(t)
	var ids []task.ID
	for i := range 3 {
		ids = append(ids, f.add(fmt.Sprintf("cap%d", i)))
	}
	for _, id := range ids {
		f.complete(f.claim(string(id)))
	}

	snap, err := f.e.List(f.ctx, app.ListQuery{ProjectID: f.proj.ID, Filter: app.FilterComplete, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Tasks) != 2 {
		t.Fatalf("Limit 2 returned %d tasks, want 2", len(snap.Tasks))
	}
	if !snap.Truncated {
		t.Fatal("Limit 2 with 3 complete tasks must report Truncated")
	}

	full, err := f.e.List(f.ctx, app.ListQuery{ProjectID: f.proj.ID, Filter: app.FilterComplete, Limit: -1})
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Tasks) != 3 {
		t.Fatalf("Limit -1 returned %d tasks, want all 3", len(full.Tasks))
	}
	if full.Truncated {
		t.Fatal("Limit -1 must not report Truncated")
	}
	if snap.Summary.Total != full.Summary.Total {
		t.Fatalf("the cap must not change the summary: Total = %d capped, %d full", snap.Summary.Total, full.Summary.Total)
	}
}

// listCompleteStatements counts the SQL statements of one FilterComplete
// listing and how many rows it returned. The observer is installed only
// around the List call: seeding and the fixture's helpers run unobserved.
func listCompleteStatements(t *testing.T, f *fixture) (statements, rows int) {
	t.Helper()
	var n int
	sqlite.SetStatementObserver(func(string) { n++ })
	defer sqlite.SetStatementObserver(nil)
	snap, err := f.e.List(f.ctx, app.ListQuery{ProjectID: f.proj.ID, Filter: app.FilterComplete, Limit: -1})
	if err != nil {
		t.Fatal(err)
	}
	return n, len(snap.Tasks)
}

// seedComplete adds n tasks in batches of at most 200 operations and
// completes each batch with two set-based statements, so seeding does no
// per-task work. Every task still gets a finished attempt, because an
// attempt is what makes a listing row read its check history: the one
// per-row query this test exists to catch.
func seedComplete(t *testing.T, f *fixture, n int) {
	t.Helper()
	started := f.c.Now().Add(-2 * time.Hour)
	ended := f.c.Now().Add(-time.Hour)
	var ops []plan.Change
	flush := func() {
		if len(ops) == 0 {
			return
		}
		f.apply(ops...)
		ops = nil
		f.sql(`INSERT INTO execution_attempts (task_id, seq, token_digest, started_at, lease_expires_at, ended_at, end_reason)
			SELECT id, 1, 'seed-' || id, ?, ?, ?, 'finished' FROM tasks
			WHERE project_id = ? AND kind = 'task' AND current_attempt_seq = 0`,
			started.UnixMilli(), ended.Add(30*time.Minute).UnixMilli(), ended.UnixMilli(), f.proj.ID)
		f.sql(`UPDATE tasks SET current_attempt_seq = 1, completed_at = ?, updated_at = ?
			WHERE project_id = ? AND kind = 'task' AND completed_at IS NULL`,
			ended.UnixMilli(), ended.UnixMilli(), f.proj.ID)
	}
	for i := range n {
		ops = append(ops, plan.AddTask{
			Key:   fmt.Sprintf("seed%d-%d", n, i),
			Title: fmt.Sprintf("seed task %d", i),
			TaskChecks: []verification.CheckSpec{
				{ID: "u", Command: []string{"test", "-d", "."}, Required: true},
			},
		})
		if len(ops) == 200 {
			flush()
		}
	}
	flush()
}
