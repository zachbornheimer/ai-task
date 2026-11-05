package sqlite

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/zachbornheimer/ai-task/internal/dependency"
	"github.com/zachbornheimer/ai-task/internal/must"
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// seededBatchDB opens a store with three tasks (t1 requires t2 and t3, in
// that insertion order), two recorded check changes on t1, and none on the
// others, so a batched read has real rows, ordering, and gaps to reproduce.
func seededBatchDB(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "at.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { must.OK(t, s.Close()) })
	at := time.UnixMilli(1_000_000).UTC()
	add := func(id, title string) task.Task {
		return task.Task{
			ID: task.ID(id), ProjectID: "p1", Kind: task.KindTask, Description: title,
			Projects:     []project.ID{"p1"},
			Verification: verification.Policy{TaskChecks: []verification.CheckSpec{{ID: "u", Command: []string{"true"}, Required: true}}},
			CreatedAt:    at, UpdatedAt: at,
		}
	}
	err = s.Write(ctx, func(tx *Tx) error {
		if _, err := tx.tx.ExecContext(ctx, `INSERT INTO projects (id, name, created_at, updated_at) VALUES ('p1', 'p1', ?, ?)`, at.UnixMilli(), at.UnixMilli()); err != nil {
			return err
		}
		for _, tk := range []task.Task{add("t1", "one"), add("t2", "two"), add("t3", "three")} {
			if err := tx.InsertTask(tk); err != nil {
				return err
			}
		}
		for _, e := range []dependency.Edge{{Task: "t1", Requires: "t2"}, {Task: "t1", Requires: "t3"}} {
			if err := tx.InsertEdge(e, at); err != nil {
				return err
			}
		}
		for _, c := range []task.CheckChange{
			{ChangedAt: at, Field: task.CheckFieldProof, OldSpec: "old", NewSpec: "new", Actor: "planner", Cwd: "/w"},
			{ChangedAt: at.Add(time.Minute), Field: task.CheckFieldRegression, OldSpec: "o2", NewSpec: "n2", Actor: "planner", Cwd: "/w"},
		} {
			if err := tx.AppendCheckChange("t1", c); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestBatchedReadsMatchPerTaskQueries: the batched reads return exactly
// what the per-task queries return — same rows, same order, and an entry
// for every id asked for, empty or zero where nothing matched.
func TestBatchedReadsMatchPerTaskQueries(t *testing.T) {
	s := seededBatchDB(t)
	ctx := context.Background()
	asked := []task.ID{"t1", "t2", "t3", "missing"}

	var batchedRecords map[task.ID]Record
	var batchedReqs map[task.ID][]task.ID
	var batchedChanges map[task.ID][]task.CheckChange
	err := s.Read(ctx, func(tx *Tx) error {
		var err error
		if batchedRecords, err = tx.RecordsByID(asked); err != nil {
			return err
		}
		if batchedReqs, err = tx.RequirementIDsFor(asked); err != nil {
			return err
		}
		batchedChanges, err = tx.CheckChangesFor(asked)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	err = s.Read(ctx, func(tx *Tx) error {
		for _, id := range asked {
			rec, err := tx.GetRecord(id)
			want := task.Task{}
			if err == nil {
				want = rec.Task
			}
			if got := batchedRecords[id].Task; !reflect.DeepEqual(got, want) {
				t.Fatalf("RecordsByID(%s).Task = %+v, want %+v", id, got, want)
			}
			one, err := tx.RequirementIDs(id)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(batchedReqs[id], one) {
				t.Fatalf("RequirementIDsFor(%s) = %v, want %v", id, batchedReqs[id], one)
			}
			changes, err := tx.CheckChanges(id, time.Time{})
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(batchedChanges[id], changes) {
				t.Fatalf("CheckChangesFor(%s) = %+v, want %+v", id, batchedChanges[id], changes)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestBatchedReadsEmptyAsks: every id asked for has an entry, with no
// query issued for an empty ask.
func TestBatchedReadsEmptyAsks(t *testing.T) {
	s := seededBatchDB(t)
	ctx := context.Background()
	err := s.Read(ctx, func(tx *Tx) error {
		records, err := tx.RecordsByID(nil)
		if err != nil {
			return err
		}
		if len(records) != 0 {
			t.Fatalf("RecordsByID(nil) = %v, want empty", records)
		}
		reqs, err := tx.RequirementIDsFor(nil)
		if err != nil {
			return err
		}
		if len(reqs) != 0 {
			t.Fatalf("RequirementIDsFor(nil) = %v, want empty", reqs)
		}
		changes, err := tx.CheckChangesFor(nil)
		if err != nil {
			return err
		}
		if len(changes) != 0 {
			t.Fatalf("CheckChangesFor(nil) = %v, want empty", changes)
		}
		records, err = tx.RecordsByID([]task.ID{"missing"})
		if err != nil {
			return err
		}
		if len(records) != 1 || records["missing"].Task.ID != "" {
			t.Fatalf("RecordsByID of a missing id = %+v, want one zero entry", records)
		}
		reqs, err = tx.RequirementIDsFor([]task.ID{"missing"})
		if err != nil {
			return err
		}
		if len(reqs) != 1 || reqs["missing"] != nil {
			t.Fatalf("RequirementIDsFor of a missing id = %v, want one empty entry", reqs)
		}
		changes, err = tx.CheckChangesFor([]task.ID{"missing"})
		if err != nil {
			return err
		}
		if len(changes) != 1 || len(changes["missing"]) != 0 {
			t.Fatalf("CheckChangesFor of a missing id = %+v, want one empty entry", changes)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
