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

// scopedLoadAddMember adds a second project membership to a task, after its
// home.
func scopedLoadAddMember(t *testing.T, s *Store, taskID, pid string) {
	t.Helper()
	must.OK(t, s.Write(context.Background(), func(tx *Tx) error {
		_, err := tx.tx.ExecContext(context.Background(), `INSERT INTO task_projects (task_id, project_id, position) SELECT ?, ?, COALESCE(MAX(position), -1) + 1 FROM task_projects WHERE task_id = ?`, taskID, pid, taskID)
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

// TestScopedLoadReadyHonorsHomeAttemptLimit: the claimable pre-filter must
// apply each task's home project attempt limit, not the listing project's:
// a board-wide listing, a member-project listing and automatic claim all
// include a task with 3 failures whose home allows 5 attempts, even when
// the listing or default limit is 3.
func TestScopedLoadReadyHonorsHomeAttemptLimit(t *testing.T) {
	for name, s := range scopedLoadStores(t) {
		t.Run(name, func(t *testing.T) {
			now := scopedLoadClock()
			scopedLoadProject(t, s, "proj-five", 5, now)
			scopedLoadProject(t, s, "proj-three", 3, now)
			scopedLoadTask(t, s, "at-five", "proj-five", "task", scopedLoadRequiredPolicy, 3, now)
			scopedLoadTask(t, s, "at-three", "proj-three", "task", scopedLoadRequiredPolicy, 3, now)
			scopedLoadAddMember(t, s, "at-five", "proj-three")
			idsOf := func(rs []Record) map[task.ID]bool {
				out := map[task.ID]bool{}
				for i := range rs {
					out[rs[i].Task.ID] = true
				}
				return out
			}
			must.OK(t, s.Read(context.Background(), func(tx *Tx) error {
				board, err := tx.ListRecords("", ScopeClaimable, now, project.DefaultMaxAttempts)
				if err != nil {
					return err
				}
				if ids := idsOf(board); !ids["at-five"] || ids["at-three"] {
					t.Errorf("board-wide claimable = %v; want only at-five (home limit 5)", ids)
				}
				member, err := tx.ListRecords("proj-three", ScopeClaimable, now, 3)
				if err != nil {
					return err
				}
				if ids := idsOf(member); !ids["at-five"] || ids["at-three"] {
					t.Errorf("member-project claimable = %v; want only at-five (home limit 5)", ids)
				}
				cand, ok, err := tx.ClaimCandidate("", now, 3)
				if err != nil {
					return err
				}
				if !ok || cand.Task.ID != "at-five" {
					t.Errorf("automatic claim candidate = %q, %v; want at-five", cand.Task.ID, ok)
				}
				return nil
			}))
		})
	}
}

// TestScopedLoadNULPolicyRunsOnPostgres: a policy string containing a NUL
// character is stored in JSON as the escape \u0000. PostgreSQL's jsonb type
// rejects that escape (SQLSTATE 22P05), while the json type keeps it, so
// reads of an already-stored policy must not cast it to jsonb. Go parses
// the stored JSON normally; status, claim and group reads must agree with it.
func TestScopedLoadNULPolicyRunsOnPostgres(t *testing.T) {
	for name, s := range scopedLoadStores(t) {
		t.Run(name, func(t *testing.T) {
			now := scopedLoadClock()
			scopedLoadProject(t, s, "proj-nul", project.DefaultMaxAttempts, now)
			scopedLoadTask(t, s, "at-nul", "proj-nul", "task", `{"task_checks":[{"id":"u","command":["a\u0000b"],"required":true}]}`, 0, now)
			got := scopedLoadCheckStatuses(t, s, "proj-nul", now)
			if got["at-nul"] != task.StatusReady {
				t.Errorf("NUL policy task status = %s, want ready", got["at-nul"])
			}
			must.OK(t, s.Read(context.Background(), func(tx *Tx) error {
				cands, err := tx.ListRecords("proj-nul", ScopeClaimable, now, project.DefaultMaxAttempts)
				if err != nil {
					return err
				}
				if len(cands) != 1 || cands[0].Task.ID != "at-nul" {
					t.Errorf("claimable = %v, want at-nul", cands)
				}
				return nil
			}))
		})
	}
}

// scopedLoadCheckStatuses compares every narrow status row with the status
// derived from the full record
// SQL policy flags must agree with verification.Policy on every row.
func scopedLoadCheckStatuses(t *testing.T, s *Store, pid string, now time.Time) map[task.ID]task.Status {
	t.Helper()
	got := map[task.ID]task.Status{}
	must.OK(t, s.Read(context.Background(), func(tx *Tx) error {
		statuses, err := tx.ListStatusRecords(project.ID(pid), ScopeLive, now, project.DefaultMaxAttempts)
		if err != nil {
			return err
		}
		full, err := tx.ListRecords(project.ID(pid), ScopeAll, now, project.DefaultMaxAttempts)
		if err != nil {
			return err
		}
		want := map[task.ID]task.Status{}
		for i := range full {
			want[full[i].Task.ID] = full[i].Status(now, project.DefaultMaxAttempts)
		}
		for i := range statuses {
			sr := statuses[i]
			id := sr.Task.ID
			st := sr.Record().Status(now, project.DefaultMaxAttempts)
			if want[id] != st {
				t.Errorf("%s: narrow status %s, Go-derived status %s", id, st, want[id])
			}
			got[id] = st
		}
		if len(got) != len(want) {
			t.Errorf("narrow status returned %d rows, full records %d", len(got), len(want))
		}
		return nil
	}))
	return got
}

// TestScopedLoadBlankPolicyMatchesGo: the schema's default policy is the
// empty string, which verification.Parse reads as no policy at all. SQL
// policy functions must not see ” as malformed JSON on either engine; the
// narrow status agrees with Go, and blank-policy groups are not claimable
// candidates.
func TestScopedLoadBlankPolicyMatchesGo(t *testing.T) {
	for name, s := range scopedLoadStores(t) {
		t.Run(name, func(t *testing.T) {
			now := scopedLoadClock()
			scopedLoadProject(t, s, "proj-blank", project.DefaultMaxAttempts, now)
			scopedLoadTask(t, s, "at-blank-task", "proj-blank", "task", "", 0, now)
			scopedLoadTask(t, s, "at-blank-group", "proj-blank", "group", "", 0, now)
			scopedLoadTask(t, s, "at-blank-ready", "proj-blank", "task", scopedLoadRequiredPolicy, 0, now)
			got := scopedLoadCheckStatuses(t, s, "proj-blank", now)
			if got["at-blank-task"] != task.StatusDraft {
				t.Errorf("blank-policy task status = %s, want draft", got["at-blank-task"])
			}
			if got["at-blank-group"] != task.StatusGroup {
				t.Errorf("blank-policy group status = %s, want group", got["at-blank-group"])
			}
			if got["at-blank-ready"] != task.StatusReady {
				t.Errorf("ready task status = %s, want ready", got["at-blank-ready"])
			}
			must.OK(t, s.Read(context.Background(), func(tx *Tx) error {
				groups, err := tx.GroupCandidates("proj-blank")
				if err != nil {
					return err
				}
				if len(groups) != 0 {
					t.Errorf("blank-policy group listed as a verification candidate: %v", groups)
				}
				cands, err := tx.ListRecords("proj-blank", ScopeClaimable, now, project.DefaultMaxAttempts)
				if err != nil {
					return err
				}
				if len(cands) != 1 || cands[0].Task.ID != "at-blank-ready" {
					t.Errorf("claimable = %v, want only at-blank-ready", cands)
				}
				return nil
			}))
		})
	}
}

// TestScopedLoadRequiredFieldAndNullProofMatchesGo: CheckSpec treats an
// absent required field as required (only an explicit false is optional),
// and a JSON null proof is a nil pointer, the same as an absent proof key.
// The SQL policy predicates must agree with verification.Policy for those
// legacy shapes on both engines.
func TestScopedLoadRequiredFieldAndNullProofMatchesGo(t *testing.T) {
	for name, s := range scopedLoadStores(t) {
		t.Run(name, func(t *testing.T) {
			now := scopedLoadClock()
			scopedLoadProject(t, s, "proj-legacy", project.DefaultMaxAttempts, now)
			scopedLoadTask(t, s, "at-absent-required", "proj-legacy", "task", `{"task_checks":[{"id":"u","command":["true"]}]}`, 0, now)
			scopedLoadTask(t, s, "at-optional", "proj-legacy", "task", `{"task_checks":[{"id":"u","command":["true"],"required":false}]}`, 0, now)
			scopedLoadTask(t, s, "at-null-proof", "proj-legacy", "task", `{"task_checks":[{"id":"u","command":["true"],"required":true}],"proof":null}`, 0, now)
			got := scopedLoadCheckStatuses(t, s, "proj-legacy", now)
			if got["at-absent-required"] != task.StatusReady {
				t.Errorf("absent required field status = %s, want ready", got["at-absent-required"])
			}
			if got["at-optional"] != task.StatusDraft {
				t.Errorf("explicitly optional check status = %s, want draft", got["at-optional"])
			}
			if got["at-null-proof"] != task.StatusReady {
				t.Errorf("null proof status = %s, want ready", got["at-null-proof"])
			}
			must.OK(t, s.Read(context.Background(), func(tx *Tx) error {
				cands, err := tx.ListRecords("proj-legacy", ScopeClaimable, now, project.DefaultMaxAttempts)
				if err != nil {
					return err
				}
				in := map[task.ID]bool{}
				for i := range cands {
					in[cands[i].Task.ID] = true
				}
				if !in["at-absent-required"] || !in["at-null-proof"] || in["at-optional"] {
					t.Errorf("claimable = %v; want absent-required and null-proof, not explicitly optional", in)
				}
				return nil
			}))
		})
	}
}
