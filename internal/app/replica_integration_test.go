package app_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/must"
	"github.com/zachbornheimer/ai-task/internal/project"
)

// TestEngineReplicaServesHotReadsAndBypassesForAuthoritativeReads proves the
// engine wires the read replica: a hot read (List) is answered by the local
// replica, while an authoritative read (Context, which resolves the claim
// handoff) bypasses it for the primary.
func TestEngineReplicaServesHotReadsAndBypassesForAuthoritativeReads(t *testing.T) {
	f := newFixture(t)
	id := f.add("replica")
	replicaPath := filepath.Join(t.TempDir(), "replica.db")
	re, err := app.Open(f.ctx, app.Config{
		Path:         f.path,
		ReplicaPath:  replicaPath,
		Now:          f.c.Now,
		PollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { must.OK(t, re.Close()) })

	// The first hot read primes the replica and finds the task.
	if got := listTitle(t, re, f.proj.ID, string(id)); got != "replica" {
		t.Fatalf("primed replica List title = %q; want %q", got, "replica")
	}

	// Diverge the replica's copy only.
	db, err := sql.Open("sqlite", "file:"+replicaPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(f.ctx, `UPDATE tasks SET description = 'REPLICA-TITLE' WHERE id = ?`, string(id)); err != nil {
		t.Fatal(err)
	}

	if got := listTitle(t, re, f.proj.ID, string(id)); got != "REPLICA-TITLE" {
		t.Fatalf("hot read List title = %q; it must be served from the replica", got)
	}
	c, err := re.Context(f.ctx, f.proj.ID, string(id), "", false)
	if err != nil {
		t.Fatal(err)
	}
	if c.Task == nil || c.Task.Title != "replica" {
		t.Fatalf("authoritative Context title = %v; it must bypass the replica", c.Task)
	}
}

// listTitle lists a project through the engine and returns one task's title.
func listTitle(t *testing.T, e *app.Engine, pid project.ID, id string) string {
	t.Helper()
	snap, err := e.List(context.Background(), app.ListQuery{ProjectID: pid})
	if err != nil {
		t.Fatal(err)
	}
	for i := range snap.Tasks {
		if string(snap.Tasks[i].ID) == id {
			return snap.Tasks[i].Title
		}
	}
	t.Fatalf("task %s not in the listing", id)
	return ""
}
