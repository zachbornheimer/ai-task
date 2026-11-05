package app_test

import (
	"testing"

	"github.com/zachbornheimer/ai-task/internal/verification"
)

// TestVerifyResultReportsPhaseTimings: a successful `verify complete`
// reports where its wall time went, one PhaseTiming per stage in run
// order. Every stage appears (zero when it did not run), and a run that
// executed a check spent measurable time in the checks stage.
func TestVerifyResultReportsPhaseTimings(t *testing.T) {
	t.Setenv("ATASK_DB_URL", "")
	t.Setenv("ATASK_DB", "")
	f := newGitFixture(t)
	id := f.addWith("phased", "test -d .")
	s := f.claim(string(id))
	f.commit(s.Workspace, "p.txt", "p")

	res, err := f.e.Verify(f.ctx, s.Token, verification.ModeComplete)
	if err != nil || !res.Completed {
		t.Fatalf("verify complete: %+v %v", res, err)
	}

	want := []string{"snapshot", "checks", "cleanup", "record", "prune", "actions"}
	if len(res.Phases) != len(want) {
		t.Fatalf("result carries %d phase timings (%+v), want all %d phases", len(res.Phases), res.Phases, len(want))
	}
	var checks int64 = -1
	for i, p := range res.Phases {
		if p.Phase != want[i] {
			t.Fatalf("phase %d is %q, want %q (all: %+v)", i, p.Phase, want[i], res.Phases)
		}
		if p.TookMS < 0 {
			t.Fatalf("phase %s reports %d ms, want >= 0", p.Phase, p.TookMS)
		}
		if p.Phase == "checks" {
			checks = p.TookMS
		}
	}
	if checks <= 0 {
		t.Fatalf("the checks stage reports %d ms, want > 0 for a run that executed a check", checks)
	}
}
