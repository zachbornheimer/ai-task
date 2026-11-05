package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// TestRunShowVerb: `atask run show RUN_ID` requires the show shape, and an
// unknown run id is NOT_FOUND, not an empty success.
func TestRunShowVerb(t *testing.T) {
	db, cwd := filepath.Join(t.TempDir(), "at.db"), t.TempDir()
	runJSON := func(args ...string) (int, []byte) {
		t.Helper()
		var out, errb bytes.Buffer
		code := Main(Env{Args: append([]string{"--json"}, args...), Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Cwd: cwd, Getenv: func(k string) string {
			if k == "ATASK_DB" {
				return db
			}
			return ""
		}})
		return code, out.Bytes()
	}

	type envelope struct {
		OK    bool `json:"ok"`
		Error *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	mustEnvelope := func(args ...string) envelope {
		t.Helper()
		code, out := runJSON(args...)
		var env envelope
		if err := json.Unmarshal(out, &env); err != nil {
			t.Fatalf("%v: not an envelope: %v\n%s", args, err, out)
		}
		if code == ExitOK {
			t.Fatalf("%v: exit %d, want a failure\n%s", args, code, out)
		}
		if env.OK {
			t.Fatalf("%v: reported ok for a failed run\n%s", args, out)
		}
		return env
	}

	// The verb needs `show RUN_ID`.
	if env := mustEnvelope("run"); env.Error == nil || env.Error.Code == "" {
		t.Fatalf("atask run without show: no error code in envelope")
	}
	if env := mustEnvelope("run", "show"); env.Error == nil || env.Error.Code == "" {
		t.Fatalf("atask run show without an id: no error code in envelope")
	}
	if env := mustEnvelope("run", "show", "not-a-number"); env.Error == nil || env.Error.Code == "" {
		t.Fatalf("atask run show with a non-number: no error code in envelope")
	}

	// An unknown run id is NOT_FOUND.
	env := mustEnvelope("run", "show", "999")
	if env.Error == nil || env.Error.Code != "NOT_FOUND" {
		t.Fatalf("atask run show 999: error %v, want NOT_FOUND", env.Error)
	}

	// Plain text reports the same fault.
	var out, errb bytes.Buffer
	code := Main(Env{Args: []string{"run", "show", "999"}, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Cwd: cwd, Getenv: func(k string) string {
		if k == "ATASK_DB" {
			return db
		}
		return ""
	}})
	if code == ExitOK || !strings.Contains(out.String()+errb.String(), "NOT_FOUND") {
		t.Fatalf("atask run show 999 (plain): exit %d\n%s%s", code, out.String(), errb.String())
	}
}
