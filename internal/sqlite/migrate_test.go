package sqlite

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/must"
	"github.com/zachbornheimer/ai-task/internal/project"
)

// TestBlankProjectBecomesGeneral: the pre-0018 default project (id ”) is
// renamed to 'general' with a real id, and its tasks move with it.
func TestBlankProjectBecomesGeneral(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "at.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO projects (id, name, created_at, updated_at) VALUES ('', '', 1, 1)`)
	exec(`INSERT INTO tasks (id, project_id, description, outcome, policy_digest, kind, created_at, updated_at) VALUES ('t1', '', 't1', 't1', 'd', 'task', 1, 1)`)
	exec(`DELETE FROM schema_migrations WHERE version = 18`)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { must.OK(t, s.Close()) }()
	var id, name, taskProject string
	if err := s.db.QueryRowContext(ctx, `SELECT id, name FROM projects`).Scan(&id, &name); err != nil {
		t.Fatalf("exactly one project expected: %v", err)
	}
	if name != "general" || id == "" {
		t.Fatalf("want general with real id, got id=%q name=%q", id, name)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT project_id FROM tasks WHERE id = 't1'`).Scan(&taskProject); err != nil || taskProject != id {
		t.Fatalf("task must follow the project: %q %v", taskProject, err)
	}
}

// TestMigrationLedgerRefusesNameMismatch: a ledger that records a different
// file name for an embedded migration number is refused, not skipped.
func TestMigrationLedgerRefusesNameMismatch(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "at.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	var version int64
	var embedded string
	if err := s.db.QueryRowContext(ctx, `SELECT version, name FROM schema_migrations ORDER BY version DESC LIMIT 1`).Scan(&version, &embedded); err != nil {
		t.Fatal(err)
	}
	const recorded = "0022_other.sql"
	if _, err := s.db.ExecContext(ctx, `UPDATE schema_migrations SET name = ? WHERE version = ?`, recorded, version); err != nil {
		t.Fatal(err)
	}
	must.OK(t, s.Close())
	_, err = Open(ctx, path)
	if err == nil {
		t.Fatal("Open succeeded despite a ledger name mismatch")
	}
	for _, want := range []string{recorded, embedded, path} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if !fault.Is(err, fault.CodeInvalidInput) {
		t.Errorf("code = %q, want INVALID_INPUT", fault.CodeOf(err))
	}
}

// TestTaskProjectsMigrationKeepsHome: a task stored before task_projects
// becomes position 0 of its own project, so no home changes.
func TestTaskProjectsMigrationKeepsHome(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "at.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO projects (id, name, created_at, updated_at) VALUES ('p1', 'one', 1, 1)`)
	exec(`INSERT INTO tasks (id, project_id, description, outcome, policy_digest, kind, created_at, updated_at) VALUES ('t1', 'p1', 't1', 't1', 'd', 'task', 1, 1)`)
	exec(`DROP TABLE task_projects`)
	exec(`DELETE FROM schema_migrations WHERE name LIKE '%task_projects%'`)
	must.OK(t, s.Close())
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { must.OK(t, s.Close()) }()
	var pid string
	var pos int
	if err := s.db.QueryRowContext(ctx, `SELECT project_id, position FROM task_projects WHERE task_id = 't1'`).Scan(&pid, &pos); err != nil || pid != "p1" || pos != 0 {
		t.Fatalf("want (p1, 0), got (%q, %d) %v", pid, pos, err)
	}
}

// TestRootlessNameKeyMigrationCoversOnlyKeyedRows: migration 0026 adds
// the stored name key and the unique rootless-name index, and a board
// that already carries duplicate rootless names still opens — their
// empty keys leave them outside the index until `project dedupe`
// repairs them, so migration never bricks a duplicated board.
func TestRootlessNameKeyMigrationCoversOnlyKeyedRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "at.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// The pre-migration state: two rootless projects sharing a name,
	// written before any name key existed.
	exec(`INSERT INTO projects (id, name, created_at, updated_at) VALUES ('p1', 'omp-native-x', 1, 1)`)
	exec(`INSERT INTO projects (id, name, created_at, updated_at) VALUES ('p2', 'omp-native-x', 2, 2)`)
	exec(`DROP INDEX projects_rootless_name_key`)
	exec(`ALTER TABLE projects DROP COLUMN name_key`)
	exec(`DELETE FROM schema_migrations WHERE version = 26`)
	must.OK(t, s.Close())

	s, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("a board with duplicate rootless names must still open: %v", err)
	}
	defer func() { must.OK(t, s.Close()) }()
	var key string
	if err := s.db.QueryRowContext(ctx, `SELECT name_key FROM projects WHERE id = 'p1'`).Scan(&key); err != nil || key != "" {
		t.Fatalf("pre-migration rows keep an empty key: %q %v", key, err)
	}
	// The index is in place and enforces the next write: two fresh
	// rootless projects whose names share a key cannot both be stored
	// ("One Two" and "one-two" fold to the same key), while the legacy
	// duplicates stay outside its coverage (empty key) until dedupe
	// repairs them.
	insert := func(id, name string) error {
		return s.Write(ctx, func(tx *Tx) error {
			return tx.InsertProject(project.Project{ID: project.ID(id), Name: name})
		})
	}
	if err := insert("proj-0000000000000aa1", "One Two"); err != nil {
		t.Fatalf("first keyed insert: %v", err)
	}
	if err := insert("proj-0000000000000aa2", "one-two"); !IsUniqueViolation(err) {
		t.Fatalf("a colliding name key must be refused: %v", err)
	}
}
