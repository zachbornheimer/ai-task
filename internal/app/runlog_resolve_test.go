package app_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// TestRunLogDirResolvesThroughStore: the read surface for one run resolves
// its log directory through the database (run row -> task -> home
// project), never from a guessed path, and reports the same directory the
// verify result that produced the run named.
func TestRunLogDirResolvesThroughStore(t *testing.T) {
	t.Setenv("ATASK_DB_URL", "")
	t.Setenv("ATASK_DB", "")
	f := newGitFixture(t)
	id := f.addWith("resolves", "test -d .")
	s := f.claim(string(id))
	f.commit(s.Workspace, string(id)+".txt", "work for "+string(id))
	res, err := f.e.Verify(f.ctx, s.Token, verification.ModeComplete)
	if err != nil || !res.Completed {
		t.Fatalf("complete %s: %+v %v", id, res, err)
	}

	rl, err := f.e.RunLog(f.ctx, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if rl.RunID != res.RunID || rl.TaskID != id {
		t.Fatalf("run log identifies run %d of %s, want run %d of %s", rl.RunID, rl.TaskID, res.RunID, id)
	}
	if rl.Project != f.proj.Name {
		t.Fatalf("run log names project %q, want %q", rl.Project, f.proj.Name)
	}
	if rl.Mode != verification.ModeComplete || rl.Status != "passed" {
		t.Fatalf("run log reports %s %s, want complete passed", rl.Mode, rl.Status)
	}
	if rl.LogDir != res.LogDir {
		t.Fatalf("log directory %q is not the directory the result reported (%q)", rl.LogDir, res.LogDir)
	}
	if fi, err := os.Stat(rl.LogDir); err != nil || !fi.IsDir() {
		t.Fatalf("resolved directory missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rl.LogDir, "result.json")); err != nil {
		t.Fatalf("result.json: %v", err)
	}
	if !slices.Contains(rl.Files, "result.json") {
		t.Fatalf("files %v do not name result.json", rl.Files)
	}

	// An unknown run id is a fault, not an empty success.
	_, err = f.e.RunLog(f.ctx, res.RunID+1_000_000)
	wantCode(t, err, fault.CodeNotFound)
}
