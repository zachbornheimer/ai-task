package sqlite

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zachbornheimer/ai-task/internal/must"
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/task"
)

// scopedLoadStores opens one local SQLite store and, when
// ATASK_TEST_POSTGRES_URL names a server, an isolated PostgreSQL store on a
// schema of its own. Every scoped-load case runs on each engine, so a
// dialect-only defect cannot hide behind a green SQLite run.
func scopedLoadStores(t *testing.T) map[string]*Store {
	t.Helper()
	ctx := context.Background()
	sq, err := Open(ctx, filepath.Join(t.TempDir(), "at.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { must.OK(t, sq.Close()) })
	stores := map[string]*Store{"sqlite": sq}
	if os.Getenv(remoteURLEnv) != "" {
		stores["postgres"] = openIsolatedRemote(t)
	}
	return stores
}

// scopedLoadProject inserts a project row with the given attempt limit, bypassing
// the engine's own configuration rules so a fixture can name any limit.
func scopedLoadProject(t *testing.T, s *Store, id string, maxAttempts int, at time.Time) {
	t.Helper()
	must.OK(t, s.Write(context.Background(), func(tx *Tx) error {
		_, err := tx.tx.ExecContext(context.Background(), `INSERT INTO projects (id, name, root_path, max_attempts, created_at, updated_at) VALUES (?, ?, NULL, ?, ?, ?)`,
			id, id, maxAttempts, ms(at), ms(at))
		return err
	}))
}

// scopedLoadTask inserts one task row directly, with its stored policy text.
func scopedLoadTask(t *testing.T, s *Store, id, pid, kind, policy string, failures int, at time.Time) {
	t.Helper()
	must.OK(t, s.Write(context.Background(), func(tx *Tx) error {
		if _, err := tx.tx.ExecContext(context.Background(), `INSERT INTO tasks (id, project_id, kind, key, description, outcome, policy_json, policy_digest, failures, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, 'digest', ?, ?, ?)`,
			id, pid, kind, id, id, id, policy, failures, ms(at), ms(at)); err != nil {
			return err
		}
		_, err := tx.tx.ExecContext(context.Background(), `INSERT INTO task_projects (task_id, project_id, position) VALUES (?, ?, 0)`, id, pid)
		return err
	}))
}

func scopedLoadClock() time.Time { return time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC) }

const scopedLoadRequiredPolicy = `{"task_checks":[{"id":"u","command":["true"],"required":true}]}`

// TestScopedLoadClaimRunsOnPostgres: automatic claim's SQL pre-filter checks
// the policy JSON for a proof key. PostgreSQL's jsonb key-existence operator
// is ?, which the placeholder rewriter turns into a bind parameter; on
// PostgreSQL the claim query must still execute and select the ready task.
func TestScopedLoadClaimRunsOnPostgres(t *testing.T) {
	for name, s := range scopedLoadStores(t) {
		t.Run(name, func(t *testing.T) {
			now := scopedLoadClock()
			scopedLoadProject(t, s, "proj-scoped", project.DefaultMaxAttempts, now)
			scopedLoadTask(t, s, "at-claim1", "proj-scoped", "task", scopedLoadRequiredPolicy, 0, now)
			var got Record
			var ok bool
			must.OK(t, s.Read(context.Background(), func(tx *Tx) (err error) {
				got, ok, err = tx.ClaimCandidate("proj-scoped", now, project.DefaultMaxAttempts)
				return err
			}))
			if !ok || got.Task.ID != task.ID("at-claim1") {
				t.Fatalf("claim candidate = %q, %v; want at-claim1", got.Task.ID, ok)
			}
		})
	}
}

// TestScopedLoadStatusQueryRunsOnPostgres: the narrow status query carries
// policy facts that SQLite reports as 0/1 integers but PostgreSQL computes
// as booleans. Scanning them must work on both engines and agree with the
// status derived from the full record.
func TestScopedLoadStatusQueryRunsOnPostgres(t *testing.T) {
	for name, s := range scopedLoadStores(t) {
		t.Run(name, func(t *testing.T) {
			now := scopedLoadClock()
			scopedLoadProject(t, s, "proj-scoped", project.DefaultMaxAttempts, now)
			scopedLoadTask(t, s, "at-status1", "proj-scoped", "task", scopedLoadRequiredPolicy, 0, now)
			var statuses []StatusRecord
			var full Record
			must.OK(t, s.Read(context.Background(), func(tx *Tx) (err error) {
				if statuses, err = tx.ListStatusRecords("proj-scoped", ScopeLive, now, project.DefaultMaxAttempts); err != nil {
					return err
				}
				full, err = tx.GetRecord("at-status1")
				return err
			}))
			if len(statuses) != 1 {
				t.Fatalf("status rows = %d, want 1", len(statuses))
			}
			got := statuses[0].Record().Status(now, project.DefaultMaxAttempts)
			if want := full.Status(now, project.DefaultMaxAttempts); got != want || want != task.StatusReady {
				t.Fatalf("status = %s, full record says %s, want ready", got, want)
			}
		})
	}
}
