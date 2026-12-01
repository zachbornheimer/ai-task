package app_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/discard"
	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/must"
	"github.com/zachbornheimer/ai-task/internal/plan"
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/testgit"
	"github.com/zachbornheimer/ai-task/internal/verification"
	"github.com/zachbornheimer/ai-task/internal/workspace"
)

// clock is a settable clock shared by every engine in a test.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)} }
func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type fixture struct {
	t    *testing.T
	ctx  context.Context
	e    *app.Engine
	c    *clock
	path string
	proj project.Project
	repo string
	// proofBudget, when set, fixes every run's budget (app.Config.ProofBudget).
	proofBudget time.Duration
	// regression is stamped onto every task's own policy: a project holds
	// no checks, so a test that wants a regression gate gives it to tasks.
	regression []verification.CheckSpec
	// sw replaces the fixture's worktree creator when a test drives a build.
	sw workspace.Switcher
	// heartbeat shortens the lease renewal interval of long operations.
	heartbeat time.Duration
}

// newFixture is newGitFixture: every project is a Git project.
func newFixture(t *testing.T) *fixture { t.Helper(); return newGitFixture(t) }

// okChecks is the minimal task check set every task must carry.
func okChecks() []verification.CheckSpec {
	return []verification.CheckSpec{check("u", "test -d .", true)}
}

// newGitFixture creates a project whose root is a Git repository with one
// commit on main and a passing regression check.
func newGitFixture(t *testing.T) *fixture {
	t.Helper()
	return newGitFixtureTweaked(t, nil)
}

// newGitFixtureTweaked is newGitFixture that hands the fixture to tweak before
// its first engine opens, so a test can install a wrapped worktree creator or a
// shorter heartbeat interval.
func newGitFixtureTweaked(t *testing.T, tweak func(*fixture)) *fixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	f := &fixture{t: t, ctx: context.Background(), c: newClock(), path: filepath.Join(t.TempDir(), "at.db"), repo: filepath.Join(t.TempDir(), "repo")}
	if tweak != nil {
		tweak(f)
	}
	f.e = f.open()
	must.OK(t, os.MkdirAll(f.repo, 0o750))
	f.git(f.repo, "init", "-q", "-b", "main")
	f.git(f.repo, "config", "user.name", "t")
	f.git(f.repo, "config", "user.email", "t@t")
	f.commit(f.repo, "f.txt", "one")
	var err error
	f.proj, err = f.e.InitProject(f.ctx, "gitproj", f.repo)
	if err != nil {
		t.Fatal(err)
	}
	f.setRegression(check("regress", "test -d .", true))
	return f
}

// switcher is the worktree creator every engine in the fixture uses: the
// fixture's own stand-in, or a test's wrapper around it.
func (f *fixture) switcher() workspace.Switcher {
	if f.sw != nil {
		return f.sw
	}
	return addSwitcher{t: f.t, repo: f.repo, root: filepath.Join(filepath.Dir(f.repo), "ws")}
}

// open opens another engine on the same database, simulating a separate
// process (separate connection pool, same file).
func (f *fixture) open() *app.Engine {
	e, err := app.Open(f.ctx, app.Config{Path: f.path, Now: f.c.Now, PollInterval: 50 * time.Millisecond, ProofBudget: f.proofBudget, Switch: f.switcher(), HeartbeatInterval: f.heartbeat})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { must.OK(f.t, e.Close()) })
	return e
}

func (f *fixture) git(dir string, args ...string) string {
	f.t.Helper()
	return testgit.Run(f.t, dir, args...)
}

// commit writes a file and commits in dir, returning the new HEAD.
func (f *fixture) commit(dir, file, content string) string {
	f.t.Helper()
	must.OK(f.t, os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600))
	f.git(dir, "add", file)
	f.git(dir, "commit", "-q", "-m", content)
	return f.git(dir, "rev-parse", "HEAD")
}

func (f *fixture) setRegression(checks ...verification.CheckSpec) {
	f.t.Helper()
	f.regression = checks
	f.stampRegression()
}

func (f *fixture) sql(query string, args ...any) {
	f.t.Helper()
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	defer discard.CloseReadOnly(db)
	if _, err := db.Exec(query, args...); err != nil {
		f.t.Fatal(err)
	}
}

// setProofBudget reopens the engine with a fixed run budget.
func (f *fixture) setProofBudget(d time.Duration) {
	f.t.Helper()
	f.proofBudget = d
	f.e = f.open()
}

// stampRegression gives every task of the project the fixture's regression
// checks in its own policy.
func (f *fixture) stampRegression() {
	f.t.Helper()
	db, err := sql.Open("sqlite", f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	defer discard.CloseReadOnly(db)
	rows, err := db.Query(`SELECT id, policy_json FROM tasks WHERE project_id = ? AND kind = 'task'`, f.proj.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	bodies := map[string]string{}
	for rows.Next() {
		var id, body string
		if err := rows.Scan(&id, &body); err != nil {
			f.t.Fatal(err)
		}
		bodies[id] = body
	}
	discard.CloseReadOnly(rows)
	for id, body := range bodies {
		var pol verification.Policy
		if body != "" {
			if err := json.Unmarshal([]byte(body), &pol); err != nil {
				f.t.Fatal(err)
			}
		}
		if pol.RegressionProof == nil {
			pol.Regression = f.regression
		}
		out, err := json.Marshal(pol)
		if err != nil {
			f.t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE tasks SET policy_json = ? WHERE id = ?`, string(out), id); err != nil {
			f.t.Fatal(err)
		}
	}
}

func sh(script string) []string { return []string{"sh", "-c", script} }

func check(id, script string, required bool) verification.CheckSpec {
	return verification.CheckSpec{ID: id, Command: sh(script), Required: required, Timeout: 20 * time.Second}
}

// apply applies one or more changes and fails the test on error.
func (f *fixture) apply(ops ...plan.Change) plan.Result {
	f.t.Helper()
	res, err := f.e.Apply(f.ctx, plan.ChangeSet{ProjectID: f.proj.ID, Operations: ops})
	if err != nil {
		f.t.Fatal(err)
	}
	f.stampRegression()
	return res
}

// add creates a task with a trivially passing check and returns its ID.
func (f *fixture) add(key string, requires ...plan.Ref) task.ID {
	f.t.Helper()
	res := f.apply(plan.AddTask{Key: key, Title: key, Requires: requires, TaskChecks: []verification.CheckSpec{check("unit-"+key, "test -d .", true)}})
	return res.Created[key]
}

// addWith creates a task with the given check script.
func (f *fixture) addWith(key, script string) task.ID {
	f.t.Helper()
	res := f.apply(plan.AddTask{Key: key, Title: key, TaskChecks: []verification.CheckSpec{check("unit-"+key, script, true)}})
	return res.Created[key]
}

func (f *fixture) show(ref string) app.TaskView {
	f.t.Helper()
	v, err := f.e.Show(f.ctx, f.proj.ID, ref, false)
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}

func (f *fixture) status(ref string) task.Status { return f.show(ref).Status }

func (f *fixture) claim(ref string) app.Session {
	f.t.Helper()
	var id *task.ID
	if ref != "" {
		v := f.show(ref)
		id = &v.ID
	}
	f.stampRegression()
	s, err := f.e.Claim(f.ctx, app.ClaimRequest{ProjectID: f.proj.ID, TaskID: id})
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

// complete claims (if needed), commits a file in the workspace for Git
// projects, and runs verify complete; it fails the test unless the task
// completes.
func (f *fixture) complete(s app.Session) app.VerifyResult {
	f.t.Helper()
	if s.Branch != "" {
		f.commit(s.Workspace, string(s.Task.ID)+".txt", "work for "+string(s.Task.ID))
	}
	res, err := f.e.Verify(f.ctx, s.Token, verification.ModeComplete)
	if err != nil || !res.Completed {
		f.t.Fatalf("complete %s: %+v %v", s.Task.ID, res, err)
	}
	return res
}

func wantCode(t *testing.T, err error, code fault.Code) {
	t.Helper()
	if fault.CodeOf(err) != code {
		t.Fatalf("got error %v (code %q), want %q", err, fault.CodeOf(err), code)
	}
}

//go:fix inline

type addSwitcher struct {
	t    testing.TB
	repo string
	root string
}

func (a addSwitcher) Ensure(ctx context.Context, _, branch, base string, create bool) (string, error) {
	if err := os.MkdirAll(a.root, 0o750); err != nil {
		return "", err
	}
	root := a.root
	if resolved, err := filepath.EvalSymlinks(a.root); err == nil {
		root = resolved
	}
	path := filepath.Join(root, strings.ReplaceAll(branch, "/", "-"))
	if create {
		cmd := testgit.CommandContext(ctx, a.t, a.repo, "branch", branch, base)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("branch: %w\n%s", err, out)
		}
	}
	if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
		return path, nil
	}
	cmd := testgit.CommandContext(ctx, a.t, a.repo, "worktree", "add", path, branch)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("worktree add: %w\n%s", err, out)
	}
	return path, nil
}

// waitStatus polls until the task reports the wanted status.
func (f *fixture) waitStatus(ref string, want task.Status) {
	f.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if f.status(ref) == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatalf("%s never reached %s (now %s)", ref, want, f.status(ref))
}

// release releases the claim behind the request and fails the test on error.
func (f *fixture) release(req app.ReleaseRequest) {
	f.t.Helper()
	_, err := f.e.ReleaseTask(f.ctx, req)
	must.OK(f.t, err)
}
