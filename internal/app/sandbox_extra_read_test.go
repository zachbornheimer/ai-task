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
	keychains := filepath.Join(home, "Library", "Keychains")
	if err := os.MkdirAll(keychains, 0o700); err != nil {
		t.Fatal(err)
	}
	granted := filepath.Join(keychains, "login.keychain-db")
	sibling := filepath.Join(keychains, "other.keychain-db")
	if err := os.WriteFile(granted, []byte("granted-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sibling, []byte("sibling-secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	sb := sandboxPolicy(proof.SandboxConfig{
		Mode:      process.SandboxStrict,
		ExtraRead: []string{"~/Library/Keychains/login.keychain-db", "~/Library/Keychains"},
	})(t.TempDir(), nil)
	sb.Home = home
	sb.Unreadable = []string{keychains}
	sb.ReadableFiles = []string{granted, keychains}

	profile := sb.Profile()
	if !strings.Contains(profile, `(allow file-read* (literal "`+granted+`"))`) {
		t.Fatalf("named file was not granted:\n%s", profile)
	}
	if strings.Contains(profile, `(allow file-read* (literal "`+keychains+`"))`) ||
		strings.Contains(profile, `(allow file-read* (subpath "`+keychains+`"))`) ||
		strings.Contains(profile, `(allow file-read* (literal "`+sibling+`"))`) {
		t.Fatalf("denied path was opened beyond the named file:\n%s", profile)
	}
	if !strings.Contains(profile, `(allow file-read-metadata (literal "`+keychains+`"))`) {
		t.Fatalf("parent metadata was not granted:\n%s", profile)
	}
	if !strings.Contains(profile, `(deny file-read* (subpath "`+keychains+`"))`) {
		t.Fatalf("keychains deny missing:\n%s", profile)
	}

	if process.Inherited() || !sb.Active() {
		t.Skip("enforcement needs a fresh Seatbelt sandbox")
	}
	work := t.TempDir()
	env := append(os.Environ(), "HOME="+home)
	read := func(path string) process.Result {
		return process.Run(t.Context(), process.Spec{
			Argv: []string{"cat", path}, Dir: work, Env: env, Sandbox: sb,
		})
	}
	got := read(granted)
	if got.ExitCode != 0 || !strings.Contains(got.Stdout, "granted-secret") {
		t.Fatalf("granted file was not readable: %+v", got)
	}
	other := read(sibling)
	if other.ExitCode == 0 || strings.Contains(other.Stdout, "sibling-secret") {
		t.Fatalf("sibling stayed readable: %+v", other)
	}
}
