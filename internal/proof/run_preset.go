package proof

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/zachbornheimer/ai-task/internal/fault"
)

// maxRunArgLen caps one argument of a raw command, which keeps a check
// reviewable; longer ones smuggle code. Anything longer belongs in a script file.
const maxRunArgLen = 1000

const shellSyntax = "|;>$"

// DirOption is the run option that sets the directory the command runs in.
const DirOption = "dir"

const tooLongRemedy = "use dir=PATH to run in another directory instead of spelling the path, or put the command in a script file"

// ResolveDir is the directory a check runs in: base when dir is empty, dir
// itself when absolute, ~/... under the home directory, else dir under base.
func ResolveDir(base, dir string) string {
	switch {
	case dir == "":
		return base
	case dir == "~" || strings.HasPrefix(dir, "~/"):
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, dir[1:])
		}
	case filepath.IsAbs(dir):
		return dir
	}
	return filepath.Join(base, dir)
}

var (
	encodedPayload = regexp.MustCompile(`base64|exec\(|eval `)
	_              = Preset(runPreset{})
)

// runPreset runs a raw command: argv from the subject, or sh -c when the
// subject uses shell syntax.
type runPreset struct{}

func (runPreset) Name() string      { return "run" }
func (runPreset) Subject() string   { return "COMMAND" }
func (runPreset) Options() []string { return []string{"expect", DirOption} }
func (runPreset) DefaultSize() Size { return SizeSmall }

func (runPreset) Argv(spec ProofSpec, _ Env) ([]string, error) {
	if strings.TrimSpace(spec.Subject) == "" {
		return nil, fault.New(fault.CodeInvalidInput, "run needs a command")
	}
	if encodedPayload.MatchString(spec.Subject) {
		return nil, fault.New(fault.CodeInvalidInput, "run %q embeds encoded or evaluated code (base64, exec(, eval)", spec.Subject)
	}
	if strings.ContainsAny(spec.Subject, shellSyntax) || strings.Contains(spec.Subject, "&&") {
		return checked([]string{"sh", "-c", spec.Subject}, spec.Subject)
	}
	toks, err := splitWords(spec.Subject)
	if err != nil {
		return nil, fault.Wrap(err, fault.CodeInvalidInput, "run %q", spec.Subject)
	}
	argv := make([]string, len(toks))
	for i, t := range toks {
		argv[i] = t.text
	}
	return checked(argv, spec.Subject)
}

func checked(argv []string, subject string) ([]string, error) {
	for _, a := range argv {
		if len(a) > maxRunArgLen {
			return nil, fault.New(fault.CodeInvalidInput, "run %.40q...: argument is %d chars, limit %d (%d over); %s", subject, len(a), maxRunArgLen, len(a)-maxRunArgLen, tooLongRemedy)
		}
	}
	return argv, nil
}
