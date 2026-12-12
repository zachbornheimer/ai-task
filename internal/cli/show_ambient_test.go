package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// A worker session the host started holds no ATASK_SESSION, so `show` answers
// the claim of the directory it runs in; from a directory with no claim it
// still refuses instead of adopting one.
func TestShowResolvesTheClaimOfItsDirectory(t *testing.T) {
	db, cwd, elsewhere := filepath.Join(t.TempDir(), "at.db"), t.TempDir(), t.TempDir()
	run := func(dir string, args ...string) (int, string, string) {
		var out, errout bytes.Buffer
		code := Main(Env{Args: args, Cwd: dir, Stdout: &out, Stderr: &errout, Stdin: strings.NewReader(""), Getenv: func(key string) string {
			if key == "ATASK_DB" {
				return db
			}
			return ""
		}})
		return code, out.String(), errout.String()
	}
	at := func(args ...string) (int, string, string) { return run(cwd, args...) }
	if code, out, errout := addClaimed(t, at, "ambient owner", "--proof", "run: go version", "--regression", "run: go version"); code != ExitOK {
		t.Fatalf("claim: %d %s %s", code, out, errout)
	}
	code, out, errout := at("--json", "show")
	if code != ExitOK {
		t.Fatalf("show in the claim's directory: %d %s %s", code, out, errout)
	}
	var shown struct {
		Result struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &shown); err != nil {
		t.Fatalf("show result: %v\n%s", err, out)
	}
	if shown.Result.ID == "" || shown.Result.Status != "claimed" {
		t.Fatalf("show answered %s, want the live claim with status claimed", out)
	}
	if code, out, _ := run(elsewhere, "--json", "show"); code == ExitOK {
		t.Fatalf("show outside the claim's directory adopted a claim: %s", out)
	}
}
