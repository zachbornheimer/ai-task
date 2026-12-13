//go:build !windows

package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A lapsed interactive registration must not leave the caller without a
// remedy: the refusal stays (ambient discovery fails closed) but names the
// command that restores a token for the claim made from this directory.
func TestStaleRuntimeRegistrationNamesRecoveryCommand(t *testing.T) {
	db, cwd := filepath.Join(t.TempDir(), "at.db"), t.TempDir()
	root, registrationFile, registration := runtimeFixture(t)
	run := func(args ...string) (int, string, string) {
		var out, errout bytes.Buffer
		code := Main(Env{Args: args, Cwd: cwd, Stdout: &out, Stderr: &errout, Stdin: strings.NewReader(""), Getenv: func(key string) string {
			switch key {
			case "ATASK_DB":
				return db
			case runtimeRootEnv:
				return root
			case runtimeSessionEnv:
				return registration.Session
			}
			return ""
		}})
		return code, out.String(), errout.String()
	}
	code, out, errout := addClaimed(t, run, "interactive owner", "--proof", "run: go version", "--regression", "run: go version")
	if code != ExitOK {
		t.Fatalf("claim: %d %s %s", code, out, errout)
	}
	var added struct {
		Result struct {
			Task struct {
				ID string `json:"id"`
			} `json:"task"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &added); err != nil || added.Result.Task.ID == "" {
		t.Fatalf("task id missing: %v %s", err, out)
	}
	id := added.Result.Task.ID
	if code, out, errout := run("log", "--note", "while registered"); code != ExitOK {
		t.Fatalf("registered log: %d %s %s", code, out, errout)
	}

	if err := os.Remove(registrationFile); err != nil {
		t.Fatal(err)
	}
	code, out, errout = run("--json", "log", "--note", "after lapse")
	if code == ExitOK {
		t.Fatalf("lapsed registration must not authorize ambient log: %s", out)
	}
	var failure struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	raw := out
	if raw == "" {
		raw = errout
	}
	if err := json.Unmarshal([]byte(raw), &failure); err != nil {
		t.Fatalf("error envelope: %v\n%s", err, raw)
	}
	if failure.Error.Code != "INVALID_SESSION" {
		t.Fatalf("code = %q, want INVALID_SESSION: %s", failure.Error.Code, raw)
	}
	if want := "`atask claim " + id + "`"; !strings.Contains(failure.Error.Message, want) {
		t.Fatalf("error does not name the recovery command %s: %s", want, failure.Error.Message)
	}
}
