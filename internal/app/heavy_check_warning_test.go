package app_test

import (
	"strings"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/plan"
	"github.com/zachbornheimer/ai-task/internal/proof"
)

// heavyWarning returns the warnings the plan reported for one task that talk
// about the check budget (the atomicity hints are other warnings and are not
// what this test is about).
func heavyWarning(warnings map[string][]string, key string) string {
	for _, msg := range warnings[key] {
		if strings.Contains(msg, "size=medium|large") {
			return msg
		}
	}
	return ""
}

func runProof(subject string, size proof.Size) *proof.ProofSpec {
	return &proof.ProofSpec{Preset: "run", Subject: subject, Options: map[string]string{}, Size: size}
}

// TestHeavyCheckWithoutSizeWarns: a check that runs a whole suite or build
// cannot fit the small budget in the cold snapshot the verifier builds, so
// the planner is told at plan time, when the fix is one flag away — rather
// than after the run times out. A named size, or a narrow command, is silent.
func TestHeavyCheckWithoutSizeWarns(t *testing.T) {
	t.Setenv("ATASK_DB_URL", "")
	t.Setenv("ATASK_DB", "")
	f := newGitFixture(t)

	res, err := f.e.Apply(f.ctx, plan.ChangeSet{ProjectID: f.proj.ID, Operations: []plan.Change{
		plan.AddTask{Key: "heavy", Title: "heavy", Proof: runProof("go test ./pkg -run TestX", proof.SizeSmall), Regression: runProof("cargo test", proof.SizeSmall)},
	}})
	if err != nil {
		t.Fatalf("add heavy: %v", err)
	}
	if msg := heavyWarning(res.Warnings, "heavy"); msg == "" {
		t.Fatalf("no budget warning for a whole-suite regression; warnings = %v", res.Warnings)
	} else if !strings.Contains(msg, "cargo test") || !strings.Contains(msg, "heavy check") {
		t.Fatalf("warning names neither the check nor the cause: %q", msg)
	}

	res, err = f.e.Apply(f.ctx, plan.ChangeSet{ProjectID: f.proj.ID, Operations: []plan.Change{
		plan.AddTask{Key: "sized", Title: "sized", Proof: runProof("go test ./pkg -run TestX", proof.SizeSmall), Regression: runProof("cargo test", proof.SizeLarge)},
	}})
	if err != nil {
		t.Fatalf("add sized: %v", err)
	}
	if msg := heavyWarning(res.Warnings, "sized"); msg != "" {
		t.Fatalf("warned about a check whose size= already says it is heavy: %q", msg)
	}

	res, err = f.e.Apply(f.ctx, plan.ChangeSet{ProjectID: f.proj.ID, Operations: []plan.Change{
		plan.AddTask{Key: "narrow", Title: "narrow", Proof: runProof("go test ./pkg -run TestX", proof.SizeSmall), Regression: runProof("sh -c 'go test ./pkg -run TestX'", proof.SizeSmall)},
	}})
	if err != nil {
		t.Fatalf("add narrow: %v", err)
	}
	if msg := heavyWarning(res.Warnings, "narrow"); msg != "" {
		t.Fatalf("warned about a narrow check: %q", msg)
	}

	// The heuristic is anchored at the command head and respects a test
	// filter: a command that merely mentions a heavy tool, or a `go test`
	// narrowed with -run, is not the whole suite.
	res, err = f.e.Apply(f.ctx, plan.ChangeSet{ProjectID: f.proj.ID, Operations: []plan.Change{
		plan.AddTask{Key: "mentions", Title: "mentions", Proof: runProof("go test ./pkg -run TestX", proof.SizeSmall), Regression: runProof("grep -rn pytest .", proof.SizeSmall)},
	}})
	if err != nil {
		t.Fatalf("add mentions: %v", err)
	}
	if msg := heavyWarning(res.Warnings, "mentions"); msg != "" {
		t.Fatalf("warned about a check that only mentions a heavy tool: %q", msg)
	}

	res, err = f.e.Apply(f.ctx, plan.ChangeSet{ProjectID: f.proj.ID, Operations: []plan.Change{
		plan.AddTask{Key: "filtered", Title: "filtered", Proof: runProof("go test ./... -run TestX", proof.SizeSmall), Regression: runProof("go test ./pkg -count=1", proof.SizeSmall)},
	}})
	if err != nil {
		t.Fatalf("add filtered: %v", err)
	}
	if msg := heavyWarning(res.Warnings, "filtered"); msg != "" {
		t.Fatalf("warned about a filtered go test: %q", msg)
	}

	// The update path warns too: re-pointing a task's regression at a whole
	// suite has the same budget problem.
	res, err = f.e.Apply(f.ctx, plan.ChangeSet{ProjectID: f.proj.ID, Operations: []plan.Change{
		plan.UpdateTask{Target: plan.Ref("narrow"), Regression: runProof("mvn test", proof.SizeSmall)},
	}})
	if err != nil {
		t.Fatalf("update narrow: %v", err)
	}
	if len(res.Warnings) == 0 {
		t.Fatalf("update to a whole-suite regression warned nothing; warnings = %v", res.Warnings)
	}
}
