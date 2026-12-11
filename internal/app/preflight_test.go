package app_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/plan"
	"github.com/zachbornheimer/ai-task/internal/process"
	"github.com/zachbornheimer/ai-task/internal/proof"
	"github.com/zachbornheimer/ai-task/internal/task"
)

// confinedSandbox is a strict sandbox whose home is a temp directory, so the
// preflight runs under the same denial rules a check will, without touching
// the real home. Seatbelt is macOS only; elsewhere the policy is inactive and
// these tests skip.
func confinedSandbox(t *testing.T) *proof.SandboxConfig {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the check sandbox confines on macOS only")
	}
	if _, err := os.Stat("/usr/bin/sandbox-exec"); err != nil {
		t.Skip("sandbox-exec not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	return &proof.SandboxConfig{Mode: process.SandboxStrict}
}

func addProof(t *testing.T, f *fixture, key, spec string) task.ID {
	t.Helper()
	p, err := proof.Parse(spec)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := proof.Parse("run: test -d .")
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.e.Apply(f.ctx, plan.ChangeSet{ProjectID: f.proj.ID, Operations: []plan.Change{
		plan.AddTask{Key: key, Title: key, Proof: &p, Regression: &reg},
	}})
	if err != nil {
		t.Fatalf("add %s: %v", key, err)
	}
	return res.Created[key]
}

// TestClaimPreflightRefusesUnreadableProof: a proof that reads a path the
// check sandbox denies is not claimable. The refusal names the failing
// stderr line, and the task record says why.
func TestClaimPreflightRefusesUnreadableProof(t *testing.T) {
	f := newGitFixture(t)
	sb := confinedSandbox(t)
	f.e = f.openWith(app.Config{Sandbox: sb})
	home := os.Getenv("HOME")
	secret := filepath.Join(home, "Library", "Keychains", "login.keychain-db")
	if err := os.MkdirAll(filepath.Dir(secret), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("identity"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := addProof(t, f, "signed", "run: cat "+secret)

	_, err := f.e.Claim(f.ctx, app.ClaimRequest{ProjectID: f.proj.ID, TaskID: &id})
	wantCode(t, err, fault.CodeStalled)
	if !contains(err.Error(), "Operation not permitted") {
		t.Fatalf("refusal must name the failing stderr line, got %v", err)
	}
	v := f.show(string(id))
	if v.Status != task.StatusNeedsAttention {
		t.Fatalf("status %s, want needs_attention", v.Status)
	}
	if !contains(v.AttentionReason, "Operation not permitted") {
		t.Fatalf("task record must say why, got %q", v.AttentionReason)
	}

	// The same proof and sandbox are not run again: the cached refusal
	// answers the second claim without starting the command.
	_, err = f.e.Claim(f.ctx, app.ClaimRequest{ProjectID: f.proj.ID, TaskID: &id})
	wantCode(t, err, fault.CodeStalled)
	if !contains(err.Error(), "Operation not permitted") {
		t.Fatalf("cached refusal lost the line: %v", err)
	}
}

// TestClaimPreflightAllowsSatisfiableProof: a proof the sandbox can run is
// claimed normally.
func TestClaimPreflightAllowsSatisfiableProof(t *testing.T) {
	f := newGitFixture(t)
	f.e = f.openWith(app.Config{Sandbox: confinedSandbox(t)})
	id := addProof(t, f, "plain", "run: test -d .")
	s := f.claim(string(id))
	if s.Task.ID != id {
		t.Fatalf("claimed %s, want %s", s.Task.ID, id)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 ||
		(len(s) > 0 && (stringContains(s, sub))))
}

func stringContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
