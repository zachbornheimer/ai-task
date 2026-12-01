package app_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/execution"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/workspace"
)

// slowSwitch is the fixture's worktree creator with a build that takes longer
// than the claim window: at the moment the worktree is about to exist it lets
// the test advance the clock and run the sweep a second atask command runs.
type slowSwitch struct {
	inner workspace.Switcher
	build func()
	once  sync.Once
}

func (s *slowSwitch) Ensure(ctx context.Context, repo, branch, base string, create bool) (string, error) {
	s.once.Do(s.build)
	return s.inner.Ensure(ctx, repo, branch, base, create)
}

// A claim records its attempt, then builds the worktree, then stores its token.
// The attempt is alive while it builds, so the claim has to prove it: otherwise
// the claim window lapses under a build still running, any other command's
// reconcile ends the attempt, and the claim has no attempt left to store its
// worktree on. Every retry then quarantines what was built and builds it again.
func TestClaimSurvivesABuildLongerThanTheClaimWindow(t *testing.T) {
	const renewEvery = 20 * time.Millisecond
	// A lease renewal is only proof of life if the interval fits the window
	// several times over; that is what keeps the attempt alive below.
	slow := &slowSwitch{}
	f := newGitFixtureTweaked(t, func(fx *fixture) {
		fx.heartbeat = renewEvery
		fx.sw = slow
	})
	slow.inner = addSwitcher{t: t, repo: f.repo, root: filepath.Join(filepath.Dir(f.repo), "ws")}
	var id task.ID
	slow.build = func() {
		f.c.Advance(execution.ClaimWindow + time.Minute)
		// Intervals the renewal needs to land after the jump, then a
		// concurrent command sweeping what would otherwise look lapsed.
		time.Sleep(10 * renewEvery)
		if err := app.Reconcile(f.e); err != nil {
			t.Errorf("reconcile during the build: %v", err)
		}
		if got := f.status(string(id)); got != task.StatusClaimed {
			t.Errorf("during the build the task is %s, want %s", got, task.StatusClaimed)
		}
	}
	id = f.add("slow-build")

	sess := f.claim(string(id))
	if want := f.c.Now().Add(execution.DefaultLease); !sess.LeaseUntil.Equal(want) {
		t.Errorf("the claim holds the task until %s, want the whole lease to %s", sess.LeaseUntil, want)
	}
	if sess.Workspace == "" {
		t.Fatal("the claim stored no worktree")
	}
	// The token works only while the attempt holds authority: a session that
	// was ended under the build would fail the very first command.
	if _, err := f.e.Log(f.ctx, sess.Token, execution.LogEntry{Note: "built after the window"}); err != nil {
		t.Fatalf("the claim's token after a build longer than the window: %v", err)
	}
	if got := f.status(string(id)); got != task.StatusClaimed {
		t.Fatalf("after the claim the task is %s, want %s", got, task.StatusClaimed)
	}
}
