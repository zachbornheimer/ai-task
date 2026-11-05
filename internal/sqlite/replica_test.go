package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/must"
)

// openReplicaPair opens a fresh primary store and a fresh local replica
// store under one temporary directory.
func openReplicaPair(t *testing.T) (primary, local *Store) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	var err error
	primary, err = Open(ctx, filepath.Join(dir, "primary.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { must.OK(t, primary.Close()) })
	local, err = Open(ctx, filepath.Join(dir, "replica.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	return primary, local
}

// taskDescription reads the seeded task's description through a store. Any
// store with the Read method serves; GetRecord is the shared read.
func taskDescription(t *testing.T, read func(context.Context, func(*Tx) error) error) string {
	t.Helper()
	var got Record
	must.OK(t, read(context.Background(), func(tx *Tx) error {
		var err error
		got, err = tx.GetRecord("at-src1")
		return err
	}))
	return got.Task.Description
}

// divergeLocal changes the replica's copy of the task so a later read can
// prove which store answered.
func divergeLocal(t *testing.T, local *Store, value string) {
	t.Helper()
	must.OK(t, local.Write(context.Background(), func(tx *Tx) error {
		_, err := tx.tx.ExecContext(context.Background(), `UPDATE tasks SET description = ? WHERE id = 'at-src1'`, value)
		return wrapInternal(err, "diverge replica")
	}))
}

// TestReplicaServesReadsFromLocal proves a hot read is answered by the local
// replica: the replica holds a value the primary does not.
func TestReplicaServesReadsFromLocal(t *testing.T) {
	ctx := context.Background()
	primary, local := openReplicaPair(t)
	seedSyncSource(ctx, t, primary)
	rep := NewReplica(primary, local)
	must.OK(t, rep.Prime(ctx))

	divergeLocal(t, local, "replica only")

	if got := taskDescription(t, rep.Read); got != "replica only" {
		t.Fatalf("replica read = %q; want the local value %q", got, "replica only")
	}
	if got := taskDescription(t, primary.Read); got != "source task one" {
		t.Fatalf("primary changed to %q; the replica read must not touch it", got)
	}
}

// TestReplicaWriteThroughOnSuccess proves a successful write is applied to
// both the authoritative primary and the local replica.
func TestReplicaWriteThroughOnSuccess(t *testing.T) {
	ctx := context.Background()
	primary, local := openReplicaPair(t)
	seedSyncSource(ctx, t, primary)
	rep := NewReplica(primary, local)
	must.OK(t, rep.Prime(ctx))

	must.OK(t, rep.Write(ctx, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `UPDATE tasks SET description = 'written through' WHERE id = 'at-src1'`)
		return wrapInternal(err, "write")
	}))

	for name, read := range map[string]func(context.Context, func(*Tx) error) error{
		"primary": primary.Read,
		"replica": local.Read,
	} {
		if got := taskDescription(t, read); got != "written through" {
			t.Fatalf("%s = %q after a write-through; want %q", name, got, "written through")
		}
	}
}

// TestReplicaAuthoritativeReadBypassesReplica proves an authoritative read
// always answers from the primary, never the local replica.
func TestReplicaAuthoritativeReadBypassesReplica(t *testing.T) {
	ctx := context.Background()
	primary, local := openReplicaPair(t)
	seedSyncSource(ctx, t, primary)
	rep := NewReplica(primary, local)
	must.OK(t, rep.Prime(ctx))

	divergeLocal(t, local, "replica only")

	if got := taskDescription(t, rep.ReadPrimary); got != "source task one" {
		t.Fatalf("authoritative read = %q; it must bypass the replica", got)
	}
}

// TestReplicaMarksStaleWhenWriteThroughFails proves a write whose
// write-through cannot run leaves the replica marked stale, and a later
// read falls back to the authoritative primary instead of serving a
// possibly stale copy.
func TestReplicaMarksStaleWhenWriteThroughFails(t *testing.T) {
	ctx := context.Background()
	primary, local := openReplicaPair(t)
	seedSyncSource(ctx, t, primary)
	rep := NewReplica(primary, local)
	must.OK(t, rep.Prime(ctx))

	// The replica becomes unusable; write-through then cannot run.
	must.OK(t, local.Close())

	if err := rep.Write(ctx, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `UPDATE tasks SET description = 'after replica loss' WHERE id = 'at-src1'`)
		return wrapInternal(err, "write")
	}); err != nil {
		t.Fatalf("the authoritative write must still succeed: %v", err)
	}
	if !rep.Stale() {
		t.Fatal("the replica must be marked stale after a failed write-through")
	}
	if got := taskDescription(t, rep.Read); got != "after replica loss" {
		t.Fatalf("read with a stale replica = %q; it must fall back to the primary", got)
	}
}

// TestReplicaRePrimesAfterDelete proves a write that deletes rows
// invalidates the replica (a delete cannot be applied by an upsert) and
// that the next read re-primes it from the primary.
func TestReplicaRePrimesAfterDelete(t *testing.T) {
	ctx := context.Background()
	primary, local := openReplicaPair(t)
	seedSyncSource(ctx, t, primary)
	rep := NewReplica(primary, local)
	must.OK(t, rep.Prime(ctx))

	must.OK(t, rep.Write(ctx, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `DELETE FROM acceptance_criteria WHERE task_id = 'at-src1'`)
		return wrapInternal(err, "delete")
	}))
	if !rep.Stale() {
		t.Fatal("a write that deletes rows must invalidate the replica")
	}
	var n int
	must.OK(t, rep.Read(ctx, func(tx *Tx) error {
		return wrapInternal(tx.tx.QueryRowContext(ctx, `SELECT count(*) FROM acceptance_criteria WHERE task_id = 'at-src1'`).Scan(&n), "count")
	}))
	if n != 0 {
		t.Fatalf("re-primed replica kept %d deleted acceptance rows", n)
	}
}
