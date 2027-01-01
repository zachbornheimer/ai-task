package app_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/plan"
	"github.com/zachbornheimer/ai-task/internal/sqlite/stmtcount"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// seedScopedLoad creates completed and open tasks, gives every task one
// recorded check change and every completed task a prerequisite edge to the
// completed task before it. These are the relations a listing only needs for
// the rows it shows; a scoped read must not load them for the rest.
func (f *fixture) seedScopedLoad(completed, open int) (done, active []task.ID) {
	f.t.Helper()
	ops := make([]plan.Change, 0, completed+open)
	for i := range completed {
		key := fmt.Sprintf("done%03d", i)
		ops = append(ops, plan.AddTask{Key: key, Title: key, TaskChecks: []verification.CheckSpec{check("unit-"+key, "test -d .", true)}})
	}
	for i := range open {
		key := fmt.Sprintf("open%02d", i)
		ops = append(ops, plan.AddTask{Key: key, Title: key, TaskChecks: []verification.CheckSpec{check("unit-"+key, "test -d .", true)}})
	}
	res := f.apply(ops...)
	done = make([]task.ID, completed)
	for i := range completed {
		done[i] = res.Created[fmt.Sprintf("done%03d", i)]
	}
	active = make([]task.ID, open)
	for i := range open {
		active[i] = res.Created[fmt.Sprintf("open%02d", i)]
	}
	const base = int64(1_700_000_000_000)
	f.sql(`UPDATE tasks SET completed_at = ? + CAST(substr(key, 5) AS INTEGER) WHERE key LIKE 'done%'`, base)
	f.sql(`INSERT INTO task_dependencies (task_id, requires_id, created_at)
		SELECT id, prev_id, ? FROM (
			SELECT id, LAG(id) OVER (ORDER BY key) AS prev_id FROM tasks WHERE key LIKE 'done%'
		) WHERE prev_id IS NOT NULL`, base)
	f.sql(`INSERT INTO check_history (task_id, changed_at, field, old_spec, new_spec, actor, cwd)
		SELECT id, ?, 'proof', '', 'run: test -d .', 'planner', '/tmp' FROM tasks`, base)
	return done, active
}

// rowsWhere sums the rows returned by every counted statement whose SQL
// contains substr.
func rowsWhere(counter *stmtcount.Counter, substr string) int {
	total := 0
	for _, s := range counter.Details() {
		if strings.Contains(s.Query, substr) {
			total += s.Rows
		}
	}
	return total
}

// TestScopedLoadReadsOnlyNeededRows: a listing and a summary must fetch the
// rows and relations their output needs, not every live task:
//
//   - a state-filtered listing filters in SQL, so `list ready` reads the
//     ready rows only and `list complete` pages in SQL;
//   - the default listing pages its completed history in SQL;
//   - only rows that are shown pay for check history and requirements;
//   - a summary derives status from the narrow status columns and never
//     loads check history or requirements at all.
func TestScopedLoadReadsOnlyNeededRows(t *testing.T) {
	clearRemoteStore(t)
	const completed, open = 260, 3
	f := newFixture(t)
	f.seedScopedLoad(completed, open)
	total := completed + open

	t.Run("list ready reads only the ready rows", func(t *testing.T) {
		e, counter := f.openCounting("scoped-ready")
		counter.Reset()
		snap, err := e.List(f.ctx, app.ListQuery{Filter: app.FilterReady})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("list ready: %d statements, %d rows, %d bytes", counter.Statements(), counter.Rows(), counter.Bytes())
		if len(snap.Tasks) != open {
			t.Fatalf("listed %d ready tasks, want %d", len(snap.Tasks), open)
		}
		if rows := rowsWhere(counter, "t.constraints_json"); rows != open {
			t.Fatalf("the ready listing read %d full task records; want only the %d shown", rows, open)
		}
		if rows := rowsWhere(counter, "FROM check_history"); rows != 0 {
			t.Fatalf("the ready listing read %d check-history rows for rows with no attempt", rows)
		}
		if rows := rowsWhere(counter, "FROM task_dependencies WHERE"); rows != 0 {
			t.Fatalf("the ready listing read %d requirement rows for unblocked tasks", rows)
		}
	})

	t.Run("list complete pages in SQL", func(t *testing.T) {
		e, counter := f.openCounting("scoped-complete")
		counter.Reset()
		snap, err := e.List(f.ctx, app.ListQuery{Filter: app.FilterComplete})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("list complete: %d statements, %d rows, %d bytes", counter.Statements(), counter.Rows(), counter.Bytes())
		if len(snap.Tasks) != app.DefaultHistoryLimit || snap.Omitted != completed-app.DefaultHistoryLimit {
			t.Fatalf("listed %d, omitted %d; want %d and %d", len(snap.Tasks), snap.Omitted, app.DefaultHistoryLimit, completed-app.DefaultHistoryLimit)
		}
		if rows := rowsWhere(counter, "t.constraints_json"); rows != app.DefaultHistoryLimit {
			t.Fatalf("the complete listing read %d full task records; want only the %d shown", rows, app.DefaultHistoryLimit)
		}
		if rows := rowsWhere(counter, "FROM check_history"); rows != 0 {
			t.Fatalf("the complete listing read %d check-history rows for rows with no attempt", rows)
		}
		if rows := rowsWhere(counter, "FROM task_dependencies WHERE"); rows != 0 {
			t.Fatalf("the complete listing read %d requirement rows for unblocked tasks", rows)
		}
	})

	t.Run("default list bounds completed history in SQL", func(t *testing.T) {
		e, counter := f.openCounting("scoped-all")
		counter.Reset()
		snap, err := e.List(f.ctx, app.ListQuery{Filter: app.FilterAll})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("list all: %d statements, %d rows, %d bytes", counter.Statements(), counter.Rows(), counter.Bytes())
		want := open + app.DefaultHistoryLimit
		if len(snap.Tasks) != want || snap.Omitted != completed-app.DefaultHistoryLimit {
			t.Fatalf("listed %d, omitted %d; want %d and %d", len(snap.Tasks), snap.Omitted, want, completed-app.DefaultHistoryLimit)
		}
		if rows := rowsWhere(counter, "t.constraints_json"); rows != want {
			t.Fatalf("the default listing read %d full task records; want only the %d shown", rows, want)
		}
		if rows := rowsWhere(counter, "FROM check_history"); rows != 0 {
			t.Fatalf("the default listing read %d check-history rows for rows with no attempt", rows)
		}
	})

	t.Run("summary reads narrow status rows only", func(t *testing.T) {
		e, counter := f.openCounting("scoped-summary")
		counter.Reset()
		sum, err := e.Summary(f.ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("status: %d statements, %d rows, %d bytes", counter.Statements(), counter.Rows(), counter.Bytes())
		if sum.Total != total || sum.Open != open || sum.Claimable != open {
			t.Fatalf("summary = total %d, open %d, claimable %d; want %d, %d, %d", sum.Total, sum.Open, sum.Claimable, total, open, open)
		}
		if rows := rowsWhere(counter, "t.constraints_json"); rows != 0 {
			t.Fatalf("the summary read %d full task records; it needs only status facts", rows)
		}
		if rows := rowsWhere(counter, "FROM check_history"); rows != 0 {
			t.Fatalf("the summary read %d check-history rows it never shows", rows)
		}
		if rows := rowsWhere(counter, "FROM task_dependencies WHERE"); rows != 0 {
			t.Fatalf("the summary read %d requirement rows it never shows", rows)
		}
		if rows := counter.Rows(); rows > total+10 {
			t.Fatalf("the summary read %d rows for %d tasks; want the status row per task and little else", rows, total)
		}
	})
}
