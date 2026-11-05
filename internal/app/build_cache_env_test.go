package app

import (
	"slices"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/process"
	"github.com/zachbornheimer/ai-task/internal/proof"
)

// TestSnapshotChecksSeeBuildCacheEnv: a check runs in a disposable snapshot,
// so a warm suite becomes a cold build there. The parent's build-cache
// variables must reach the check (and the sandbox must let it write the cache
// directory) or every Rust/Go check pays for a full cold build inside its
// budget. CARGO_TARGET_DIR stands for that class: it is the Rust equivalent
// of GOCACHE, which the allowlist already admits.
func TestSnapshotChecksSeeBuildCacheEnv(t *testing.T) {
	t.Setenv("ATASK_DB_URL", "")
	t.Setenv("ATASK_DB", "")
	target := t.TempDir()
	t.Setenv("CARGO_TARGET_DIR", target)

	dir := t.TempDir()
	env := checkEnv(dir)
	if v := envValues(env, "CARGO_TARGET_DIR"); len(v) != 1 || v[0] != target {
		t.Fatalf("check env carries CARGO_TARGET_DIR %v, want [%s]", v, target)
	}
	sb := sandboxPolicy(proof.SandboxConfig{Mode: process.SandboxStrict})(dir, env)
	if !slices.Contains(sb.Writable, target) {
		t.Fatalf("sandbox writable paths %v do not include the build cache %s", sb.Writable, target)
	}
}
