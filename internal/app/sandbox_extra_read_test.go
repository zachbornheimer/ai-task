package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/process"
	"github.com/zachbornheimer/ai-task/internal/proof"
)

func TestSandboxExtraRead(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ATASK_SANDBOX_HOME", home)
	keychains := filepath.Join(home, "Library", "Keychains")
	if err := os.MkdirAll(keychains, 0o700); err != nil {
		t.Fatal(err)
	}
	granted := filepath.Join(keychains, "login.keychain-db")
	sibling := filepath.Join(keychains, "other.keychain-db")
	if err := os.WriteFile(granted, []byte("granted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sibling, []byte("sibling"), 0o600); err != nil {
		t.Fatal(err)
	}

	sb := sandboxPolicy(proof.SandboxConfig{
		Mode:      process.SandboxStrict,
		ExtraRead: []string{"~/Library/Keychains/login.keychain-db"},
	})(t.TempDir(), nil)
	profile := sb.Profile()
	if !strings.Contains(profile, `(allow file-read* (literal "`+granted+`"))`) {
		t.Fatalf("named file was not granted:\n%s", profile)
	}
	if strings.Contains(profile, `(allow file-read* (subpath "`+keychains+`"))`) ||
		strings.Contains(profile, `(allow file-read* (literal "`+sibling+`"))`) ||
		strings.Contains(profile, `(allow file-read* (literal "`+keychains+`"))`) {
		t.Fatalf("denied path was opened beyond the named file:\n%s", profile)
	}
	if !strings.Contains(profile, `(deny file-read* (subpath "`+keychains+`"))`) {
		t.Fatalf("keychains deny missing:\n%s", profile)
	}
}
