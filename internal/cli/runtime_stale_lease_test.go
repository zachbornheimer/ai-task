//go:build !windows

package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zachbornheimer/ai-task/internal/app"
)

// The recovery command the stale-registration error names must work as
// described: while the lapsed runtime's lease is still live the claim is
// reported held (never adopted), and once the lease has lapsed the same
// command hands back a token that `atask log` accepts.
func TestStaleRuntimeRecoveryCommandFollowsLease(t *testing.T) {
	db, cwd := filepath.Join(t.TempDir(), "at.db"), t.TempDir()
	root, registrationFile, registration := runtimeFixture(t)
	now := time.Now().UTC()
	cfg := app.Config{Now: func() time.Time { return now }, Lease: time.Minute}
	run := func(extra map[string]string, args ...string) (int, string, string) {
		var out, errout bytes.Buffer
		code := Main(Env{Args: args, Cwd: cwd, Stdout: &out, Stderr: &errout, Stdin: strings.NewReader(""), engineConfig: &cfg, Getenv: func(key string) string {
			if v, ok := extra[key]; ok {
				return v
			}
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
	runPlain := func(args ...string) (int, string, string) { return run(nil, args...) }
	code, out, errout := addClaimed(t, runPlain, "interactive owner", "--proof", "run: go version", "--regression", "run: go version")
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

	if err := os.Remove(registrationFile); err != nil {
		t.Fatal(err)
	}
	if code, out, errout := runPlain("--json", "claim", id); code == ExitOK {
		t.Fatalf("live lease must not be adopted by a lapsed runtime: %s %s", out, errout)
	}

	now = now.Add(2 * time.Minute)
	code, out, errout = runPlain("--json", "claim", id)
	if code != ExitOK {
		t.Fatalf("recovery command failed after the lease lapsed: %d %s %s", code, out, errout)
	}
	var claimed struct {
		Result struct {
			Token string `json:"token"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &claimed); err != nil || claimed.Result.Token == "" {
		t.Fatalf("recovery claim printed no token: %v\n%s", err, out)
	}
	if code, out, errout := run(map[string]string{"ATASK_SESSION": claimed.Result.Token}, "log", "--note", "recovered"); code != ExitOK {
		t.Fatalf("log with recovered token: %d %s %s", code, out, errout)
	}
}
