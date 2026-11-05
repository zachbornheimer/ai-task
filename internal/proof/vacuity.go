package proof

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/zachbornheimer/ai-task/internal/fault"
)

// noOpCommands are commands that cannot fail, so they prove nothing.
var noOpCommands = map[string]bool{"true": true, ":": true, "echo": true}

var (
	exitZero  = regexp.MustCompile(`^exit(\s+0)?$`)
	runFilter = regexp.MustCompile(`(^|\s)-{1,2}(test\.)?run([=\s]|$)`)
	goTestCmd = regexp.MustCompile(`(^|\s)go\s+test(\s|$)`)
)

// Vacuity returns INVALID_INPUT, naming the rule, when spec cannot prove
// anything: a no-op, an unbounded small go_test, an encoded payload, or a
// run subject over maxRunArgLen. It owns the rule for add, update, and add -f.
func Vacuity(spec ProofSpec) error {
	switch spec.Preset {
	case "run":
		return runVacuity(spec)
	case "go_test":
		if spec.Size == SizeSmall && spec.Options["name"] == "" {
			return unboundedGoTest(spec.Subject)
		}
	}
	return nil
}

func runVacuity(spec ProofSpec) error {
	subject := strings.TrimSpace(spec.Subject)
	switch {
	case encodedPayload.MatchString(subject):
		return fault.New(fault.CodeInvalidInput, "encoded payload: run %.40q embeds encoded or evaluated code (base64, exec(, eval)", subject)
	case len(subject) > maxRunArgLen:
		return fault.New(fault.CodeInvalidInput, "too long: run %.40q... is %d chars, limit %d", subject, len(subject), maxRunArgLen)
	case isNoOp(subject):
		return fault.New(fault.CodeInvalidInput, "no-op: run %q cannot fail, so it proves nothing; run a command that checks this outcome", subject)
	case spec.Size == SizeSmall && goTestCmd.MatchString(subject) && !runFilter.MatchString(subject):
		return unboundedGoTest(subject)
	}
	return nil
}

func isNoOp(subject string) bool {
	if exitZero.MatchString(subject) {
		return true
	}
	if strings.ContainsAny(subject, shellSyntax) || strings.Contains(subject, "&") {
		return false
	}
	first, _, _ := strings.Cut(subject, " ")
	return noOpCommands[filepath.Base(first)]
}

func unboundedGoTest(subject string) error {
	return fault.New(fault.CodeInvalidInput, "unbounded go_test: %q has no name= (-run) filter; a small proof must finish within %s. Narrow it so it proves only this outcome, or set size=medium|large", subject, SizeSmall.Budget())
}

// heavyRun matches a run subject whose command head executes a project's
// whole suite or whole build: those are the commands a cold snapshot turns
// into a cold full build, so the small size leaves them far too little time.
// It is anchored at the head of the subject on purpose — a command that
// merely mentions one of these tools (`grep -rn pytest .`) is not heavy.
var heavyRun = regexp.MustCompile(`^(go\s+(test|build|vet)\s+\./\.\.\.|cargo\s+(test|build|check)|make(\s|$)|(npm|yarn|pnpm)\s+(test|run\s+(test|build|ci)|build)|bundle\s+exec\s+rspec|rspec|pytest|mix\s+(test|compile)|sbt\s+test|gradle|\./gradlew|mvn|mvnw|dotnet\s+(test|build)|swift\s+(test|build)|xcodebuild|bazel\s+(test|build))`)

// HeavyCheckWarning returns a non-blocking warning for a check that runs a
// project's whole suite or build under the small size: the verifier builds it
// cold in a disposable snapshot, so the small budget (its 30s, not a warm
// machine's 55s) does not fit it and the run times out having paid for the
// whole build. It returns "" for a narrow check (a filtered `go test`) and
// for one whose size already says it is heavy. Vacuity owns what is refused;
// this only warns.
func HeavyCheckWarning(spec ProofSpec) string {
	if spec.Size != "" && spec.Size != SizeSmall {
		return ""
	}
	subject := strings.TrimSpace(spec.Subject)
	if subject == "" || !heavyRun.MatchString(subject) {
		return ""
	}
	// A filtered `go test ./...` is a narrow check, not the whole suite;
	// vacuity admits it, and a budget warning would be wrong.
	if strings.Contains(subject, "-run") {
		return ""
	}
	return fmt.Sprintf("heavy check: %.60q runs a whole suite or build with the default %s budget; the verifier builds it cold in a snapshot, so it will time out. Narrow it, or set size=medium|large on the proof or regression", subject, SizeSmall.Budget())
}
