package proof

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunDirOptionRunsCommandThere(t *testing.T) {
	base, other := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "marker.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec, err := Parse("run: test -f marker.txt dir=" + other)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Subject != "test -f marker.txt" || spec.Options[DirOption] != other {
		t.Fatalf("spec = %+v", spec)
	}
	if res := NewRunner().Run(context.Background(), CheckProof, spec, base); !res.Passed {
		t.Fatalf("command did not run in dir=: %+v", res)
	}
	spec.Options[DirOption] = ""
	if res := NewRunner().Run(context.Background(), CheckProof, spec, base); res.Passed {
		t.Fatalf("marker must not exist in base dir")
	}
}

func TestResolveDir(t *testing.T) {
	home, _ := os.UserHomeDir()
	for _, c := range []struct{ base, dir, want string }{
		{"/b", "", "/b"},
		{"/b", "/abs", "/abs"},
		{"/b", "sub", "/b/sub"},
		{"/b", "~/x", filepath.Join(home, "x")},
	} {
		if got := ResolveDir(c.base, c.dir); got != c.want {
			t.Errorf("ResolveDir(%q,%q) = %q, want %q", c.base, c.dir, got, c.want)
		}
	}
}

func TestTooLongErrorNamesOverageAndRemedy(t *testing.T) {
	err := Vacuity(ProofSpec{Preset: "run", Subject: "grep -q " + strings.Repeat("a", 1100), Size: SizeSmall})
	if err == nil || !strings.Contains(err.Error(), "108 over") || !strings.Contains(err.Error(), "dir=") || !strings.Contains(err.Error(), "script file") {
		t.Fatalf("err = %v", err)
	}
}
