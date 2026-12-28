package app_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/process"
)

// newRepo creates a repository with one commit at parent/name. TestMain
// isolates Git from the user's configuration.
func newRepo(t *testing.T, parent, name string) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init", "-q", "-b", "main")
	runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "root")
	return dir
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := process.Command(t.Context(), dir, "git", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func canonical(t *testing.T, dir string) string {
	t.Helper()
	out, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func projectCount(ctx context.Context, t *testing.T, e *app.Engine) int {
	t.Helper()
	ps, err := e.Projects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return len(ps)
}

func TestResolveProjectRegistersUnregisteredRepo(t *testing.T) {
	e, ctx := openBoard(t)
	repo := newRepo(t, t.TempDir(), "tcg-perfprobe")
	linked := filepath.Join(t.TempDir(), "perf-branch")
	runGit(t, repo, "worktree", "add", "-q", "-b", "perf-branch", linked)

	// From a linked worktree: the main repository is what gets registered.
	p, err := e.ResolveProject(ctx, "", linked)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "tcg-perfprobe" || p.RootPath != canonical(t, repo) {
		t.Fatalf("want the main repository registered, got %+v", p)
	}
	for _, selector := range []string{"", "TCG PerfProbe"} {
		again, err := e.ResolveProject(ctx, selector, repo)
		if err != nil || again.ID != p.ID {
			t.Fatalf("selector %q: %v %+v", selector, err, again)
		}
	}
	if n := projectCount(ctx, t, e); n != 1 {
		t.Fatalf("got %d projects, want 1", n)
	}
}

func TestResolveProjectRegistersRepoNamedBySelector(t *testing.T) {
	e, ctx := openBoard(t)
	repo := newRepo(t, t.TempDir(), "tcg-perfprobe")

	// A typo from inside the repository is rejected and registers nothing.
	_, err := e.ResolveProject(ctx, "tcg-perfprob", repo)
	if err == nil || !strings.Contains(err.Error(), "unknown project") {
		t.Fatalf("typo: %v", err)
	}
	if n := projectCount(ctx, t, e); n != 0 {
		t.Fatalf("typo registered %d projects", n)
	}
	p, err := e.ResolveProject(ctx, "tcg-perfprobe", repo)
	if err != nil || p.RootPath != canonical(t, repo) {
		t.Fatalf("basename selector: %v %+v", err, p)
	}
}

func TestResolveProjectFindsNamedRepoBesideRegisteredRoots(t *testing.T) {
	e, ctx := openBoard(t)
	code, other := t.TempDir(), t.TempDir()
	if _, err := e.InitProject(ctx, "", newRepo(t, code, "ai-task")); err != nil {
		t.Fatal(err)
	}
	repo := newRepo(t, code, "tcg-perfprobe")
	game := t.TempDir() // not a repository

	_, err := e.ResolveProject(ctx, "tcg-perfprob", game)
	if err == nil {
		t.Fatal("typo must be rejected")
	}
	for _, want := range []string{"atask init", "atask project add"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("rejection must name %q: %v", want, err)
		}
	}
	p, err := e.ResolveProject(ctx, "tcg-perfprobe", game)
	if err != nil || p.RootPath != canonical(t, repo) {
		t.Fatalf("sibling: %v %+v", err, p)
	}

	// Two repositories of one name are not guessed between.
	if _, err := e.InitProject(ctx, "", newRepo(t, other, "anchor")); err != nil {
		t.Fatal(err)
	}
	one, two := newRepo(t, code, "twin"), newRepo(t, other, "twin")
	_, err = e.ResolveProject(ctx, "twin", game)
	if err == nil || !strings.Contains(err.Error(), canonical(t, one)) || !strings.Contains(err.Error(), canonical(t, two)) {
		t.Fatalf("ambiguous: %v", err)
	}
}

func TestResolveProjectDoesNotRegisterOverATakenNameOrHome(t *testing.T) {
	e, ctx := openBoard(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	runGit(t, home, "init", "-q")
	if _, err := e.AddProject(ctx, "AI Tooling"); err != nil {
		t.Fatal(err)
	}
	empty := t.TempDir()
	runGit(t, empty, "init", "-q") // no commit: registering would write one
	for _, dir := range []string{home, empty, newRepo(t, t.TempDir(), "ai-tooling"), newRepo(t, t.TempDir(), "General")} {
		p, err := e.ResolveProject(ctx, "", dir)
		if err != nil || !p.IsGeneral() {
			t.Fatalf("%s: want general, got %v %+v", dir, err, p)
		}
	}
}
