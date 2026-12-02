package app_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/project"
)

// concurrentBoardEnv names the PostgreSQL board the remote arm runs
// against; without it the arm skips. The defect this test guards is the
// read-then-insert race of two concurrent creators: a SQLite file
// serializes writers before they read (BEGIN IMMEDIATE), so only a real
// PostgreSQL board reproduces the duplicate rows the live board carries.
const concurrentBoardEnv = "ATASK_TEST_POSTGRES_URL"

// TestAddProjectConcurrent runs the concurrent scenario on a SQLite file:
// creators must converge on one project row whose name resolves.
func TestAddProjectConcurrent(t *testing.T) {
	runConcurrentAdds(t, filepath.Join(t.TempDir(), "at.db"))
}

// TestAddProjectConcurrentPostgres is the same scenario against a real
// PostgreSQL board, the engine the live board runs on and the only one
// where the read-then-insert race duplicates rows.
func TestAddProjectConcurrentPostgres(t *testing.T) {
	raw := os.Getenv(concurrentBoardEnv)
	if raw == "" {
		t.Skipf("set %s to a reachable PostgreSQL URL to run the concurrent-creation test against PostgreSQL", concurrentBoardEnv)
	}
	if !strings.HasPrefix(raw, "postgres://") && !strings.HasPrefix(raw, "postgresql://") {
		t.Fatalf("%s must be a postgres:// or postgresql:// URL", concurrentBoardEnv)
	}
	runConcurrentAdds(t, raw)
}

// runConcurrentAdds opens one engine per creator on the same database,
// releases them at one barrier, and asserts they converged on exactly one
// project row whose name still resolves — the state `atask --project NAME`
// depends on. A creator that loses the race returns the winner's project,
// never a duplicate row.
func runConcurrentAdds(t *testing.T, db string) {
	t.Helper()
	ctx := context.Background()
	const creators = 4
	// A fresh name per run: the race bites only when no row exists yet, so
	// reusing one name would test sequential idempotency instead.
	name := "Concurrent Project " + project.RandomBase32(8)

	// One engine first applies migrations, so concurrent Open calls on a
	// fresh board do not race the schema creation (a separate defect, not
	// the one under test).
	init, err := app.Open(ctx, app.Config{Path: db, Actor: "zach", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = init.Close() }()

	ids := make([]project.ID, creators)
	errs := make([]error, creators)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range creators {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			e, err := app.Open(ctx, app.Config{Path: db, Actor: "zach", Cwd: t.TempDir()})
			if err != nil {
				errs[i] = err
				return
			}
			defer func() { _ = e.Close() }()
			<-start
			p, err := e.AddProject(ctx, name)
			ids[i], errs[i] = p.ID, err
		}(i)
	}
	close(start)
	wg.Wait()

	for i := range creators {
		if errs[i] != nil {
			t.Errorf("creator %d failed: %v", i, errs[i])
		}
	}
	for i := range creators {
		if ids[i] != ids[0] {
			t.Errorf("creator %d returned %s, creator 0 returned %s: concurrent adds must agree on one project", i, ids[i], ids[0])
		}
	}

	// Exactly one row must exist for the name key, and the name must
	// resolve — the failure this test guards is the ambiguous-name
	// INVALID_INPUT the CLI reports once two rows share a key.
	e, err := app.Open(ctx, app.Config{Path: db, Actor: "zach", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	ps, err := e.Projects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	key := project.NameKey(name)
	n := 0
	for i := range ps {
		if project.NameKey(ps[i].Name) == key {
			n++
		}
	}
	if n != 1 {
		t.Errorf("name key %q has %d projects, want exactly 1", key, n)
	}
	resolved, err := e.ResolveProject(ctx, name, t.TempDir())
	if err != nil {
		t.Errorf("resolving by name after concurrent adds: %v", err)
	} else if resolved.ID != ids[0] {
		t.Errorf("resolved %s, want the id every creator returned: %s", resolved.ID, ids[0])
	}
}
