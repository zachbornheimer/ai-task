package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/testgit"
)

type goneBoard struct {
	t        *testing.T
	db, repo string
}

func newGoneBoard(t *testing.T) goneBoard {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "widgets")
	testgit.Run(t, filepath.Dir(repo), "init", "-q", "-b", "main", repo)
	testgit.Run(t, repo, "commit", "-q", "--allow-empty", "-m", "root")
	return goneBoard{t: t, db: filepath.Join(t.TempDir(), "at.db"), repo: repo}
}

// run is the CLI from cwd with no session token in the environment.
func (b goneBoard) run(cwd string, args ...string) (int, string) {
	var out, errb bytes.Buffer
	code := Main(Env{Args: args, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Cwd: cwd, Getenv: func(k string) string {
		if k == "ATASK_DB" {
			return b.db
		}
		return ""
	}})
	return code, out.String() + errb.String()
}

// claimed adds a task and claims it from the repository, returning its id,
// workspace, and token.
func (b goneBoard) claimed(title string) (id, workspace, token string) {
	b.t.Helper()
	code, out := b.run(b.repo, "--json", "add", title, "--proof", "run: test -d .", "--regression", "run: test -d .")
	var added struct {
		Result struct {
			Task struct {
				ID string `json:"id"`
			} `json:"task"`
		} `json:"result"`
	}
	if code != ExitOK || json.Unmarshal([]byte(out), &added) != nil || added.Result.Task.ID == "" {
		b.t.Fatalf("add: %d %s", code, out)
	}
	id = added.Result.Task.ID
	code, out = b.run(b.repo, "--json", "claim", id)
	var claim struct {
		Result struct {
			Token     string `json:"token"`
			Workspace string `json:"workspace"`
		} `json:"result"`
	}
	if code != ExitOK || json.Unmarshal([]byte(out), &claim) != nil || claim.Result.Workspace == "" {
		b.t.Fatalf("claim: %d %s", code, out)
	}
	return id, claim.Result.Workspace, claim.Result.Token
}

func removeDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
}

// A worktree removed under a live lease is taken over by task id at once,
// whether Git still lists it (rm) or not (worktree remove).
func TestClaimTakesOverRemovedWorktree(t *testing.T) {
	for name, remove := range map[string]func(b goneBoard, ws string){
		"rm":              func(b goneBoard, ws string) { removeDir(b.t, ws) },
		"worktree remove": func(b goneBoard, ws string) { testgit.Run(b.t, b.repo, "worktree", "remove", "--force", ws) },
	} {
		t.Run(name, func(t *testing.T) {
			b := newGoneBoard(t)
			id, ws, old := b.claimed("takeover")
			remove(b, ws)
			code, out := b.run(b.repo, "claim", id)
			if code != ExitOK || !strings.Contains(out, "(attempt 2)") {
				t.Fatalf("claim of removed worktree: %d %s", code, out)
			}
			if code, out = b.run(b.repo, "claim", "renew", old); code == ExitOK {
				t.Fatalf("the superseded token must be powerless: %s", out)
			}
			// The new claim is live with its worktree, so it is held again.
			if code, out = b.run(b.repo, "claim", id); code == ExitOK || !strings.Contains(out, "claimed by attempt 2") {
				t.Fatalf("claim of present worktree: %d %s", code, out)
			}
		})
	}
}

func TestVerifyCompleteByTaskIDOfRemovedWorktree(t *testing.T) {
	b := newGoneBoard(t)
	id, ws, _ := b.claimed("verify")
	// While the worktree exists the id grants nothing.
	if code, out := b.run(b.repo, "verify", "complete", id); code == ExitOK || !strings.Contains(out, "`atask claim "+id+"`") {
		t.Fatalf("verify complete of a present worktree: %d %s", code, out)
	}
	if code, out := b.run(b.repo, "verify", "complete", "at-zzzzzz"); code == ExitOK || strings.Contains(out, "removed workspace") {
		t.Fatalf("verify complete of an unknown task: %d %s", code, out)
	}
	removeDir(t, ws)
	code, out := b.run(b.repo, "--json", "verify", "complete", id)
	if code != ExitOK || !strings.Contains(out, `"completed":true`) {
		t.Fatalf("verify complete of removed worktree: %d %s", code, out)
	}
}

// A missing path proves nothing about a worktree this host did not create (a
// shared board serves several hosts), and a moved worktree is not gone.
func TestClaimKeepsWorktreeNotProvenGone(t *testing.T) {
	t.Run("claimed elsewhere", func(t *testing.T) {
		b := newGoneBoard(t)
		id, ws, _ := b.claimed("remote")
		removeDir(t, ws)
		removeDir(t, filepath.Join(filepath.Dir(b.db), "sessions.provisioned"))
		if code, out := b.run(b.repo, "claim", id); code == ExitOK || !strings.Contains(out, "claimed by attempt 1") {
			t.Fatalf("claim: %d %s", code, out)
		}
	})
	t.Run("moved", func(t *testing.T) {
		b := newGoneBoard(t)
		id, ws, _ := b.claimed("moved")
		testgit.Run(t, b.repo, "worktree", "move", ws, ws+"-moved")
		if code, out := b.run(b.repo, "claim", id); code == ExitOK || !strings.Contains(out, "claimed by attempt 1") {
			t.Fatalf("claim: %d %s", code, out)
		}
	})
}

// A rootless attempt's workspace is the directory it was claimed from.
func TestClaimTakesOverRemovedRootlessDirectory(t *testing.T) {
	b := goneBoard{t: t, db: filepath.Join(t.TempDir(), "at.db"), repo: t.TempDir()}
	id, ws, _ := b.claimed("rootless")
	removeDir(t, ws)
	// Completing by id would run the checks in an unrelated directory.
	if code, out := b.run(t.TempDir(), "verify", "complete", id); code == ExitOK || !strings.Contains(out, "`atask claim "+id+"`") {
		t.Fatalf("verify complete: %d %s", code, out)
	}
	if code, out := b.run(t.TempDir(), "claim", id); code != ExitOK || !strings.Contains(out, "(attempt 2)") {
		t.Fatalf("claim: %d %s", code, out)
	}
}
