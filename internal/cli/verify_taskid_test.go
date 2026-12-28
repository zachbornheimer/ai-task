package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/testgit"
)

// cliRunner runs the CLI from cwd against db.
func cliRunner(db, cwd string) func(args ...string) (int, string, string) {
	return func(args ...string) (int, string, string) {
		var out, errb bytes.Buffer
		code := Main(Env{Args: args, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Cwd: cwd, Getenv: func(k string) string {
			if k == "ATASK_DB" {
				return db
			}
			return ""
		}})
		return code, out.String(), errb.String()
	}
}

func addTask(t *testing.T, run func(args ...string) (int, string, string), title string) string {
	t.Helper()
	code, out, errOut := run("--json", "add", title, "--proof", "run: test -d .", "--regression", "run: test -d .")
	var added struct {
		Result struct {
			Task struct {
				ID string `json:"id"`
			} `json:"task"`
		} `json:"result"`
	}
	if code != ExitOK || json.Unmarshal([]byte(out), &added) != nil || added.Result.Task.ID == "" {
		t.Fatalf("add %s: %d %s %s", title, code, out, errOut)
	}
	return added.Result.Task.ID
}

// `verify complete ID` resolves the claim the caller already holds for that
// task. The id grants nothing: without a claim of its own the caller is told
// to claim, with the exact command.
func TestVerifyCompleteByTaskID(t *testing.T) {
	db := filepath.Join(t.TempDir(), "at.db")
	run := cliRunner(db, t.TempDir())
	elsewhere := cliRunner(db, t.TempDir())
	first := addTask(t, run, "first")
	second := addTask(t, run, "second")

	refused := func(r func(args ...string) (int, string, string), id string, wants ...string) {
		t.Helper()
		code, out, errOut := r("verify", "complete", id)
		if code == ExitOK {
			t.Fatalf("verify complete %s must be refused:\n%s", id, out)
		}
		for _, want := range append(wants, "`atask claim "+id+"`") {
			if !strings.Contains(out+errOut, want) {
				t.Fatalf("verify complete %s must say %q: %d\n%s%s", id, want, code, out, errOut)
			}
		}
	}
	refused(run, first, "not claimed")

	for _, id := range []string{first, second} {
		if code, out, errOut := run("claim", id); code != ExitOK {
			t.Fatalf("claim %s: %d %s %s", id, code, out, errOut)
		}
	}
	// Another directory holds no token: the id alone must not complete it.
	refused(elsewhere, first, "claimed by attempt 1")

	// Two claims share the directory, so only the id tells them apart.
	for _, id := range []string{second, first} {
		code, out, errOut := run("--json", "verify", "complete", id)
		if code != ExitOK || !strings.Contains(out, `"task_id":"`+id+`"`) || !strings.Contains(out, `"completed":true`) {
			t.Fatalf("verify complete %s: %d %s %s", id, code, out, errOut)
		}
	}
	code, out, errOut := elsewhere("verify", "complete", first)
	if code == ExitOK || !strings.Contains(out+errOut, "already complete") {
		t.Fatalf("completed task: %d %s %s", code, out, errOut)
	}
}

// The unknown-project error names the project an omitted --project would
// select from the caller's directory.
func TestUnknownProjectNamesCurrentProject(t *testing.T) {
	db := filepath.Join(t.TempDir(), "at.db")
	repo := filepath.Join(t.TempDir(), "widgets")
	testgit.Run(t, filepath.Dir(repo), "init", "-q", "-b", "main", repo)
	testgit.Run(t, repo, "commit", "-q", "--allow-empty", "-m", "root")

	check := func(cwd, want string) {
		t.Helper()
		code, out, errOut := cliRunner(db, cwd)("--project", "tmp", "list")
		if code == ExitOK || !strings.Contains(out+errOut, want) {
			t.Fatalf("unknown project from %s must say %q: %d\n%s%s", cwd, want, code, out, errOut)
		}
	}
	// Unregistered repository: named, but the failed command registers nothing.
	check(repo, `current project: "widgets"`)
	if code, out, errOut := cliRunner(db, repo)("projects"); code != ExitOK || strings.Contains(out, "widgets") {
		t.Fatalf("an error must not register the repository: %d %s %s", code, out, errOut)
	}
	if code, out, errOut := cliRunner(db, repo)("list"); code != ExitOK {
		t.Fatalf("list: %d %s %s", code, out, errOut)
	}
	check(repo, `current project: "widgets"`)
	check(t.TempDir(), `current project: "general"`)
}
