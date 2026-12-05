package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestJSONClaimRenewDispatch(t *testing.T) {
	db := filepath.Join(t.TempDir(), "at.db")
	cwd := t.TempDir()
	getenv := func(k string) string {
		if k == "ATASK_DB" {
			return db
		}
		return ""
	}
	run := func(args ...string) (int, string, string) {
		t.Helper()
		var out, errb bytes.Buffer
		code := Main(Env{Args: args, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Cwd: cwd, Getenv: getenv})
		return code, out.String(), errb.String()
	}

	// A task titled "renew" must not be claimed when the verb is the
	// subcommand: global --json must not turn `claim renew` into a title lookup.
	if code, _, errOut := run("--json", "add", "renew", "--proof", "run: go version", "--regression", "run: go version"); code != ExitOK {
		t.Fatalf("add renew: %d %s", code, errOut)
	}
	code, out, errOut := addClaimed(t, run, "held-work", "--proof", "run: go version", "--regression", "run: go version")
	if code != ExitOK {
		t.Fatalf("add --claim: %d %s", code, errOut)
	}
	var claimed struct {
		Result struct {
			Session struct {
				Token string `json:"token"`
			} `json:"session"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &claimed); err != nil || claimed.Result.Session.Token == "" {
		t.Fatalf("claim json: %v %s", err, out)
	}

	for _, args := range [][]string{
		{"--json", "claim", "renew", claimed.Result.Session.Token},
		{"claim", "--json", "renew", claimed.Result.Session.Token},
		{"claim", "renew", "--json", claimed.Result.Session.Token},
	} {
		code, out, errOut = run(args...)
		if code != ExitOK {
			t.Fatalf("%v: exit %d %s %s", args, code, out, errOut)
		}
		if !isRenewEnvelope(out) {
			t.Fatalf("%v: want renew envelope with only lease_until, got %s", args, out)
		}
	}

	// Release the claim made from this directory: with no live claim left,
	// a tokenless renew has nothing to resolve.
	if code, out, errOut = run("claim", "release", claimed.Result.Session.Token); code != ExitOK {
		t.Fatalf("release: %d %s %s", code, out, errOut)
	}
	code, out, errOut = run("--json", "claim", "renew")
	if code == ExitOK {
		t.Fatalf("claim renew without a token must not claim the task named renew:\n%s", out)
	}
	if !strings.Contains(out, "session token required") {
		t.Fatalf("claim renew without a token: %d %s %s", code, out, errOut)
	}
}

func isRenewEnvelope(out string) bool {
	var env struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil || !env.OK {
		return false
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(env.Result, &keys); err != nil {
		return false
	}
	_, hasLease := keys["lease_until"]
	_, hasTask := keys["task"]
	return hasLease && !hasTask
}

func TestReleaseByTaskIDNamesSharedDirectoryClaims(t *testing.T) {
	db := filepath.Join(t.TempDir(), "at.db")
	cwd := t.TempDir()
	elsewhere := t.TempDir()
	getenv := func(k string) string {
		if k == "ATASK_DB" {
			return db
		}
		return ""
	}
	runIn := func(dir string, args ...string) (int, string, string) {
		t.Helper()
		var out, errb bytes.Buffer
		code := Main(Env{Args: args, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Cwd: dir, Getenv: getenv})
		return code, out.String(), errb.String()
	}
	run := func(args ...string) (int, string, string) { return runIn(cwd, args...) }

	var ids []string
	for _, title := range []string{"first scratch", "second scratch"} {
		code, out, errOut := run("--json", "add", title, "--proof", "run: go version", "--regression", "run: go version")
		if code != ExitOK {
			t.Fatalf("add %s: %d %s", title, code, errOut)
		}
		var added struct {
			Result struct {
				Task struct {
					ID string `json:"id"`
				} `json:"task"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(out), &added); err != nil || added.Result.Task.ID == "" {
			t.Fatalf("add %s: %v %s", title, err, out)
		}
		ids = append(ids, added.Result.Task.ID)
		if code, _, errOut = run("claim", added.Result.Task.ID); code != ExitOK {
			t.Fatalf("claim %s: %d %s", added.Result.Task.ID, code, errOut)
		}
	}

	// A third claim, made from another directory, must stay held when this
	// directory names its id.
	code, out, errOut := runIn(elsewhere, "--json", "add", "foreign scratch", "--proof", "run: go version", "--regression", "run: go version")
	if code != ExitOK {
		t.Fatalf("add foreign: %d %s", code, errOut)
	}
	var foreign struct {
		Result struct {
			Task struct {
				ID string `json:"id"`
			} `json:"task"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &foreign); err != nil || foreign.Result.Task.ID == "" {
		t.Fatalf("add foreign: %v %s", err, out)
	}
	if code, _, errOut = runIn(elsewhere, "claim", foreign.Result.Task.ID); code != ExitOK {
		t.Fatalf("claim foreign: %d %s", code, errOut)
	}

	code, _, errOut = run("claim", "release", "--note", "scratch")
	if code == ExitOK || !strings.Contains(errOut, "several claims were made from this directory") {
		t.Fatalf("tokenless release: %d %s", code, errOut)
	}
	for _, id := range ids {
		if !strings.Contains(errOut, id+"=sess-") {
			t.Fatalf("refusal must name a token for %s:\n%s", id, errOut)
		}
	}
	if strings.Contains(errOut, foreign.Result.Task.ID) {
		t.Fatalf("refusal names a claim from another directory:\n%s", errOut)
	}

	code, _, errOut = run("claim", "release", foreign.Result.Task.ID, "--note", "scratch")
	if code == ExitOK || !strings.Contains(errOut, "NOT_FOUND") {
		t.Fatalf("release of a claim made elsewhere: %d %s", code, errOut)
	}
	code, out, errOut = runIn(elsewhere, "--json", "show", foreign.Result.Task.ID)
	if code != ExitOK || !strings.Contains(out, "\"claimed\"") {
		t.Fatalf("foreign claim must still be held: %d %s %s", code, out, errOut)
	}

	// The id alone releases the claim made from this directory.
	code, out, errOut = run("claim", "release", ids[0], "--note", "scratch")
	if code != ExitOK || !strings.Contains(out, "Released "+ids[0]) {
		t.Fatalf("release %s: %d %s %s", ids[0], code, out, errOut)
	}
	code, out, errOut = run("claim", "release", "--note", "scratch")
	if code != ExitOK || !strings.Contains(out, "Released "+ids[1]) {
		t.Fatalf("one claim left, tokenless release of %s: %d %s %s", ids[1], code, out, errOut)
	}
}
