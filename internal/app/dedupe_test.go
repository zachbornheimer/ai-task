package app_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/discard"
	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/plan"
	"github.com/zachbornheimer/ai-task/internal/project"
)

// execBoard runs one statement on the board's SQLite file, the seam that
// plants the pre-repair state a dedupe repairs: duplicate rootless rows
// no write path can create any more.
func execBoard(t *testing.T, e *app.Engine, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", e.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer discard.CloseReadOnly(db)
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// queryBoardInt reads one integer fact from the board's SQLite file.
func queryBoardInt(t *testing.T, e *app.Engine, query string, args ...any) int {
	t.Helper()
	db, err := sql.Open("sqlite", e.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer discard.CloseReadOnly(db)
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// plantDuplicateProject inserts a rootless project row that duplicates
// name: the state two racing creators left behind before the storage
// layer enforced name uniqueness (a fresh id, an empty stored name key,
// no repository).
func plantDuplicateProject(t *testing.T, e *app.Engine, name string, created time.Time) project.ID {
	t.Helper()
	id := project.NewID()
	execBoard(t, e, `INSERT INTO projects (id, name, name_key, root_path, plan_rev, target_branch, workspace_root, max_attempts, retry_cooldown_ms, created_at, updated_at)
		VALUES (?, ?, '', NULL, 0, '', '', 3, 0, ?, ?)`,
		id, name, created.UnixMilli(), created.UnixMilli())
	return id
}

// plantTask inserts a task homed in pid, with its membership at position 0.
func plantTask(t *testing.T, e *app.Engine, pid project.ID, id, key string, created time.Time) {
	t.Helper()
	execBoard(t, e, `INSERT INTO tasks (id, project_id, description, outcome, policy_digest, key, kind, created_at, updated_at)
		VALUES (?, ?, ?, ?, 'digest', ?, 'task', ?, ?)`,
		id, pid, id, id+" outcome", key, created.UnixMilli(), created.UnixMilli())
	execBoard(t, e, `INSERT INTO task_projects (task_id, project_id, position) VALUES (?, ?, 0)`, id, pid)
}

// addRealTask files a task through the real planning path, so the keeper
// holds what production writes.
func addRealTask(t *testing.T, e *app.Engine, pid project.ID, key, title string) {
	t.Helper()
	res, err := e.Apply(context.Background(), plan.ChangeSet{ProjectID: pid, Operations: []plan.Change{plan.AddTask{
		Key:        key,
		Title:      title,
		Proof:      mustParseProof(t, "run: go version"),
		Regression: mustParseProof(t, "run: go version"),
	}}})
	if err != nil || res.Changed != 1 {
		t.Fatalf("add task %s: %v %+v", key, err, res)
	}
}

// TestDedupeProjectsMergesDuplicatesAndRepairsNames proves the repair a
// duplicate board needs: the keeper keeps the most tasks, every
// referencing row moves to it, the extras disappear, the stored name
// keys are backfilled so the uniqueness covers every row, and the name
// resolves again — the exact state `atask --project NAME` needs.
func TestDedupeProjectsMergesDuplicatesAndRepairsNames(t *testing.T) {
	e, ctx := openBoard(t)
	now := time.Now()

	keeper, err := e.AddProject(ctx, "AI Notes")
	if err != nil {
		t.Fatal(err)
	}
	// The keeper holds the most tasks, so it must win the election even
	// against an older duplicate.
	addRealTask(t, e, keeper.ID, "keeper-task", "write the notes")
	addRealTask(t, e, keeper.ID, "keeper-task-2", "file the summary")

	older := plantDuplicateProject(t, e, "ai-notes", now.Add(-time.Hour))
	plantTask(t, e, older, "at-dupone", "older-key", now)

	// References of every other project_id holder move with the merge.
	execBoard(t, e, `INSERT INTO plan_changes (project_id, idempotency_key, plan_rev, result_json, applied_at) VALUES (?, 'ic', 1, '{}', 1)`, older)
	execBoard(t, e, `INSERT INTO verification_jobs (project_id, cohort, status, members_json, created_at) VALUES (?, 'c', 'open', '[]', 1)`, older)
	execBoard(t, e, `INSERT INTO integration_records (project_id, target_branch, base_revision, source_revision, result_revision, created_at) VALUES (?, 'main', 'b', 's', 'r', 1)`, older)
	execBoard(t, e, `INSERT INTO integration_intents (project_id, task_id, run_id, submission_id, owner_digest, contract_rev, regression_digest, target_branch, base_revision, source_revision, candidate_revision, status, created_at)
		VALUES (?, 'at-dupone', 1, 1, 'o', 1, 'r', 'main', 'b', 's', 'c', 'intended', 1)`, older)

	dry, err := e.DedupeProjects(ctx, true)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if len(dry.Merged) != 1 || dry.Merged[0].Kept != keeper.ID {
		t.Fatalf("dry run must elect the most-tasked keeper %s: %+v", keeper.ID, dry)
	}
	if n := len(dry.Merged[0].Absorbed); n != 1 {
		t.Fatalf("dry run must absorb exactly the duplicate, got %d", n)
	}
	a := dry.Merged[0].Absorbed[0]
	if a.ID != older || a.Tasks != 1 || a.Memberships != 1 || a.PlanChanges != 1 || a.VerificationJobs != 1 || a.IntegrationRecords != 1 || a.IntegrationIntents != 1 {
		t.Fatalf("dry run must report every reference of %s: %+v", older, a)
	}
	// A dry run writes nothing: the duplicate and its rows are all still
	// there.
	if got := queryBoardInt(t, e, `SELECT count(*) FROM projects WHERE id = ?`, older); got != 1 {
		t.Fatalf("dry run deleted the duplicate project")
	}
	if got := queryBoardInt(t, e, `SELECT count(*) FROM tasks WHERE project_id = ?`, older); got != 1 {
		t.Fatalf("dry run moved the duplicate's tasks")
	}

	report, err := e.DedupeProjects(ctx, false)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(report.Merged) != 1 || report.Merged[0].Kept != keeper.ID || len(report.Merged[0].Absorbed) != 1 || report.Merged[0].Absorbed[0].ID != older {
		t.Fatalf("apply report: %+v", report)
	}

	// Every reference moved; the extra row is gone.
	for _, table := range []string{"tasks", "task_projects", "plan_changes", "verification_jobs", "integration_records", "integration_intents"} {
		if got := queryBoardInt(t, e, `SELECT count(*) FROM `+table+` WHERE project_id = ?`, older); got != 0 {
			t.Fatalf("%s still references the absorbed project %d time(s)", table, got)
		}
	}
	if got := queryBoardInt(t, e, `SELECT count(*) FROM projects WHERE id = ?`, older); got != 0 {
		t.Fatalf("absorbed project row survived the merge")
	}
	if got := queryBoardInt(t, e, `SELECT count(*) FROM tasks WHERE project_id = ? AND id = 'at-dupone'`, keeper.ID); got != 1 {
		t.Fatalf("the duplicate's task must live under the keeper now")
	}
	if got := queryBoardInt(t, e, `SELECT count(*) FROM task_projects WHERE project_id = ? AND task_id = 'at-dupone'`, keeper.ID); got != 1 {
		t.Fatalf("the duplicate's membership must live under the keeper now")
	}

	// The stored name keys of every rootless project are backfilled, so
	// the unique rootless-name index covers them.
	if got := queryBoardInt(t, e, `SELECT count(*) FROM projects WHERE root_path IS NULL AND name_key = ''`); got != 0 {
		t.Fatalf("rootless projects without a stored name key remain: %d", got)
	}

	// The name resolves again, to the keeper.
	resolved, err := e.ResolveProject(ctx, "AI Notes", t.TempDir())
	if err != nil || resolved.ID != keeper.ID {
		t.Fatalf("resolving the merged name: %v %+v", err, resolved)
	}

	// A second run is a no-op: idempotent repair.
	again, err := e.DedupeProjects(ctx, false)
	if err != nil || len(again.Merged) != 0 || again.BackfilledNameKeys != 0 {
		t.Fatalf("second dedupe must change nothing: %+v %v", again, err)
	}
}

// TestDedupeProjectsRefusesCollidingTaskKeys proves the pre-flight: a
// merge that would put two same-keyed tasks under one project is refused
// before any write, naming the key.
func TestDedupeProjectsRefusesCollidingTaskKeys(t *testing.T) {
	e, ctx := openBoard(t)
	now := time.Now()

	keeper, err := e.AddProject(ctx, "AI Notes")
	if err != nil {
		t.Fatal(err)
	}
	plantTask(t, e, keeper.ID, "at-keepone", "shared-key", now)

	dup := plantDuplicateProject(t, e, "ai-notes", now.Add(-time.Hour))
	plantTask(t, e, dup, "at-duptwo", "shared-key", now)

	_, err = e.DedupeProjects(ctx, false)
	if !fault.Is(err, fault.CodeInvalidInput) || !strings.Contains(err.Error(), "shared-key") {
		t.Fatalf("colliding task keys must be refused as INVALID_INPUT naming the key: %v", err)
	}
	// Refused before any write: both rows survive.
	if got := queryBoardInt(t, e, `SELECT count(*) FROM projects WHERE id = ?`, dup); got != 1 {
		t.Fatalf("a refused merge must not delete the duplicate")
	}
}

// TestDedupeProjectsTieBreakPrefersEarliest proves the stated election
// rule: equal task counts keep the earliest created project, so the merge
// is deterministic and reportable.
func TestDedupeProjectsTieBreakPrefersEarliest(t *testing.T) {
	e, ctx := openBoard(t)
	e0 := time.Now()

	first := plantDuplicateProject(t, e, "Tie Break", e0.Add(-2*time.Hour))
	plantTask(t, e, first, "at-first", "first-key", e0.Add(-2*time.Hour))
	second := plantDuplicateProject(t, e, "tie-break", e0.Add(-1*time.Hour))
	plantTask(t, e, second, "at-second", "second-key", e0.Add(-1*time.Hour))

	report, err := e.DedupeProjects(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Merged) != 1 || report.Merged[0].Kept != first || len(report.Merged[0].Absorbed) != 1 || report.Merged[0].Absorbed[0].ID != second {
		t.Fatalf("equal task counts must keep the earliest created %s: %+v", first, report)
	}
}

// TestDedupeProjectsKeepsRepositoryProjects proves the scope: two
// repository projects may share a display name — their root path
// distinguishes them — so a dedupe leaves them both in place.
func TestDedupeProjectsKeepsRepositoryProjects(t *testing.T) {
	e, ctx := openBoard(t)
	left, err := e.InitProject(ctx, "Dev Env", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	right, err := e.InitProject(ctx, "dev-env", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	report, err := e.DedupeProjects(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Merged) != 0 {
		t.Fatalf("repository projects sharing a name must not merge: %+v", report)
	}
	for _, id := range []project.ID{left.ID, right.ID} {
		if got := queryBoardInt(t, e, `SELECT count(*) FROM projects WHERE id = ?`, id); got != 1 {
			t.Fatalf("repository project %s must survive the dedupe", id)
		}
	}
}
