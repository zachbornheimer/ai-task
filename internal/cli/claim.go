package cli

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/execution"
	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/verification"
	"github.com/zachbornheimer/ai-task/internal/workspace"
)

func init() {
	register("claim", "claim work: atask claim [REF] [--wait] | atask claim --group REF [--wait] | atask claim renew [token|-] | atask claim release [token|-] [--note ..] [--failed]", runClaim)
	register("log", "record progress under the current session: atask log --done .. --next .. --learned .. --note ..", runLog)
	register("verify", "run checks under the current session: atask verify proof|regression|complete|cancel", runVerify)
}

// token resolves a REQUIRED session token: a positional argument, "-" for
// one line of stdin, ATASK_SESSION, or the token the claim stored
// in the task worktree the command runs in (so an agent started there
// needs no token at all). A stale process sits in a quarantined worktree
// whose stored token is its own, expired, one. Human read commands never
// print tokens.
//
// When the working directory is a task worktree the token must belong to
// that task: a token for another task is refused before any write, so a
// mis-exported ATASK_SESSION cannot act on the wrong task.
func (c *ctxt) token(ctx context.Context, positional []string) (execution.Token, error) {
	raw := ""
	switch {
	case len(positional) > 1:
		return "", usage("expected at most one token argument")
	case len(positional) == 1 && positional[0] == "-":
		line, err := bufio.NewReader(c.env.Stdin).ReadString('\n')
		if err != nil && err != io.EOF {
			return "", fault.Wrap(err, fault.CodeInvalidSession, "read token from stdin")
		}
		raw = line
	case len(positional) == 1:
		if !looksLikeToken(positional[0]) {
			return "", strayArgument(positional[0])
		}
		raw = positional[0]
	}
	if strings.TrimSpace(raw) == "" {
		raw = c.env.Getenv("ATASK_SESSION")
	}
	if strings.TrimSpace(raw) == "" {
		raw = workspace.LoadToken(ctx, c.env.Cwd)
	}
	if strings.TrimSpace(raw) == "" {
		var err error
		if raw, err = c.directoryToken(ctx); err != nil {
			return "", err
		}
	}
	if strings.TrimSpace(raw) == "" {
		return "", usage("session token required: run inside the task worktree or the directory you claimed from, pass it as an argument, '-' to read stdin, or set ATASK_SESSION")
	}
	tok, err := execution.ParseToken(raw)
	if err != nil {
		return "", err
	}
	return tok, c.guardWorkspace(ctx, tok)
}

// directoryToken is the token of the live rootless claim made from the
// working directory ("" when there is none).
func (c *ctxt) directoryToken(ctx context.Context) (string, error) {
	e, err := c.engine(ctx)
	if err != nil {
		return "", err
	}
	if c.env.Getenv("ATASK_RUNTIME_ROOT") != "" && !c.runtimeBound {
		return "", staleRegistrationError(e.OrphanedRuntimeClaims(ctx))
	}
	tok, err := e.AmbientToken(ctx)
	return string(tok), err
}

// staleRegistrationError is the refusal for a caller whose host registration
// lapsed. It names the command that restores a token: re-claiming the task
// from this directory prints one (the claim is only taken over once its lease
// has lapsed, and the host stops renewing it with the registration).
func staleRegistrationError(orphaned []string) error {
	const base = "interactive runtime registration is missing or stale; ambient claim discovery refused"
	const then = "then pass the printed token: `atask log ... TOKEN`, or ATASK_SESSION=TOKEN"
	if len(orphaned) == 0 {
		return fault.New(fault.CodeInvalidSession, "%s; run `atask claim <task-id>` to get a token, %s", base, then)
	}
	cmds := make([]string, len(orphaned))
	for i, id := range orphaned {
		cmds[i] = "`atask claim " + id + "`"
	}
	return fault.New(fault.CodeInvalidSession, "%s; run %s to re-claim it (if it still reports the claim held, retry once its lease lapses), %s", base, strings.Join(cmds, " or "), then)
}

// guardWorkspace refuses a token that does not own the task whose worktree
// is the working directory (branch atask/<task-id>). Outside a task worktree
// it does nothing; a token that resolves to nothing is left for the
// command itself to report.
func (c *ctxt) guardWorkspace(ctx context.Context, tok execution.Token) error {
	branch := workspace.CurrentBranch(ctx, c.env.Cwd)
	here := strings.TrimPrefix(branch, "atask/")
	if here == branch || !task.IsID(here) {
		return nil
	}
	e, err := c.engine(ctx)
	if err != nil {
		return err
	}
	// A token that resolves to nothing is left for the command to report.
	if v, err := e.Whoami(ctx, tok); err == nil && string(v.ID) != here {
		return fault.New(fault.CodeInvalidSession, "session token belongs to %s but the working directory is the worktree of %s; run in %s's worktree or use its token", v.ID, here, v.ID)
	}
	return nil
}

// claimSubcommand finds "renew" or "release" among args, however flags
// are interleaved (`atask claim --json renew` dispatches like `atask claim
// renew --json`), and returns the remaining args.
func claimSubcommand(args []string) (string, []string) {
	valueFlags := map[string]bool{"--note": true, "--db": true, "--project": true, "--group": true}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "renew" || a == "release" {
			return a, append(append([]string{}, args[:i]...), args[i+1:]...)
		}
		if a == "--" {
			return "", args
		}
		if after, ok := strings.CutPrefix(a, "-"); ok {
			if valueFlags[after] || valueFlags[a] {
				if !strings.Contains(a, "=") {
					i++ // skip the flag's value
				}
			}
			continue
		}
		return "", args // the first positional is a task reference
	}
	return "", args
}

func runClaim(ctx context.Context, c *ctxt, args []string) error {
	// Subcommands renew/release take the token explicitly.
	if sub, rest := claimSubcommand(args); sub != "" {
		return c.claimSub(ctx, sub, rest)
	}
	wait := c.fs.Bool("wait", false, "block until work is claimable, the project (or group) is done, or it is stalled")
	group := c.fs.String("group", "", "claim the next ready task beneath this group (id or key); DONE, STALLED, and NOT_READY describe that group")
	if err := c.parse(args); err != nil {
		return err
	}
	if len(c.args) > 1 {
		return usage("claim accepts at most one task reference")
	}
	e, err := c.engine(ctx)
	if err != nil {
		return err
	}
	req := app.ClaimRequest{Wait: *wait}
	pid, perr := c.resolveProject(ctx)
	if *group != "" {
		if len(c.args) > 0 {
			return fault.New(fault.CodeInvalidInput, "--group claims the next task beneath a group; it does not take a task reference")
		}
		if task.IsID(*group) {
			req.GroupID = task.ID(*group)
		} else {
			if perr != nil {
				return perr
			}
			v, err := e.Show(ctx, pid, *group, false)
			if err != nil {
				return err
			}
			req.GroupID = v.ID
		}
		s, err := e.Claim(ctx, req)
		if err != nil {
			return err
		}
		return c.emitSession(s)
	}
	if len(c.args) == 1 {
		ref := c.args[0]
		if task.IsID(ref) {
			id := task.ID(ref)
			req.TaskID = &id
		} else {
			if perr != nil {
				return perr
			}
			v, err := e.Show(ctx, pid, ref, false)
			if err != nil {
				return err
			}
			req.TaskID = &v.ID
		}
		if perr == nil {
			req.ProjectID = pid
		}
	} else {
		if perr != nil {
			return perr
		}
		req.ProjectID = pid
	}
	s, err := e.Claim(ctx, req)
	if err != nil {
		return err
	}
	return c.emitSession(s)
}

// Runtime-bound rootless claims carry their token only in the private store.
func (c *ctxt) emitSession(s app.Session) error {
	if !c.runtimeBound || s.Branch != "" {
		return c.emit(s, func(w io.Writer) { renderSession(w, s) })
	}
	s.Token = ""
	out := struct {
		app.Session
		Token *string `json:"token,omitempty"`
	}{Session: s}
	return c.emit(out, func(w io.Writer) { renderSession(w, s) })
}

// renderSession is the human acknowledgement of a claim.
func renderSession(w io.Writer, s app.Session) {
	verb := "Claimed"
	if s.Resumed {
		verb = "Resumed"
	}
	say(w, "✓ %s %s · %s (attempt %d)\n", verb, s.Task.ID, s.Task.Title, s.AttemptSeq)
	say(w, "Lease:     until %s (renew with `atask claim renew`)\n", s.LeaseUntil.Format(time.RFC3339))
	if s.Workspace != "" {
		say(w, "Workspace: %s", s.Workspace)
		if s.Branch != "" {
			say(w, " (branch %s)", s.Branch)
		}
		sayln(w)
	}
	if s.TargetBranch != "" {
		say(w, "Target:    %s", s.TargetBranch)
		if s.TargetRevision != "" {
			say(w, " at %s", s.TargetRevision[:min(12, len(s.TargetRevision))])
		}
		sayln(w, " (verified work is promoted there; on BASE_CONFLICT merge it into your branch)")
	}
	if len(s.Regression) > 0 {
		say(w, "Regression: %d check(s) run by `verify complete` after the task checks:\n", len(s.Regression))
		for _, ch := range s.Regression {
			say(w, "  - %s: %s\n", ch.ID, app.CheckText(ch))
		}
	}
	if s.WorkspaceDirty {
		sayln(w, "Warning:   workspace has uncommitted changes from a previous attempt; review `git status` before editing")
	}
	if s.QuarantinedWorkspace != "" {
		say(w, "Previous:  attempt did not end cleanly; its worktree was quarantined at %s\n", s.QuarantinedWorkspace)
	}
	sayln(w)
	renderShow(w, s.Task, false, painter{})
	renderHandoff(w, s.Handoff)
	if s.Token != "" {
		say(w, "token=%s (also stored in the worktree; `atask` commands run there need no token)\n", s.Token)
	}
}

func (c *ctxt) claimSub(ctx context.Context, sub string, args []string) error {
	note := c.fs.String("note", "", "why the task is being released (logged)")
	failed := c.fs.Bool("failed", false, "record a failed attempt (retry bookkeeping)")
	runtime := c.fs.Bool("runtime", false, "renew every live rootless claim owned by the registered runtime")
	if err := c.parse(args); err != nil {
		return err
	}
	if *runtime {
		if sub != "renew" || len(c.args) != 0 || *failed || *note != "" {
			return usage("--runtime requires claim renew without a token or release flags")
		}
		e, err := c.engine(ctx)
		if err != nil {
			return err
		}
		count, err := e.RenewRuntime(ctx)
		if err != nil {
			return err
		}
		out := struct {
			Renewed int `json:"renewed"`
		}{count}
		return c.emit(out, func(w io.Writer) { say(w, "✓ Renewed %d runtime claims\n", count) })
	}
	tok, err := c.token(ctx, c.args)
	if err != nil {
		return err
	}
	e, err := c.engine(ctx)
	if err != nil {
		return err
	}
	switch sub {
	case "renew":
		exp, err := e.Renew(ctx, tok)
		if err != nil {
			return err
		}
		type out struct {
			LeaseUntil time.Time `json:"lease_until"`
		}
		return c.emit(out{exp}, func(w io.Writer) { say(w, "✓ Renewed · lease until %s\n", exp.Format(time.RFC3339)) })
	default:
		v, err := e.ReleaseTask(ctx, app.ReleaseRequest{Token: tok, Note: *note, Failed: *failed})
		if err != nil {
			return err
		}
		return c.emit(v, func(w io.Writer) {
			say(w, "✓ Released %s · %s\nState:    %s %s\n", v.ID, v.Title, v.Status.Glyph(), stateLabel(v.Status))
			if v.Note != "" {
				say(w, "Note:     %s\n", v.Note)
			}
		})
	}
}

func runLog(ctx context.Context, c *ctxt, args []string) error {
	entry := execution.LogEntry{}
	c.fs.StringVar(&entry.Done, "done", "", "progress made")
	c.fs.StringVar(&entry.Next, "next", "", "remaining work / next action")
	c.fs.StringVar(&entry.Learned, "learned", "", "reusable discovery")
	c.fs.StringVar(&entry.Note, "note", "", "warning, question, or context")
	if err := c.parse(args); err != nil {
		return err
	}
	tok, err := c.token(ctx, c.args)
	if err != nil {
		return err
	}
	e, err := c.engine(ctx)
	if err != nil {
		return err
	}
	rec, err := e.Log(ctx, tok, entry)
	if err != nil {
		return err
	}
	return c.emit(rec, func(w io.Writer) { say(w, "✓ Logged entry #%d\n", rec.Seq) })
}

func runVerify(ctx context.Context, c *ctxt, args []string) error {
	reverify := c.fs.Bool("reverify", false, "complete only: run proof and regression again against the revision that completed the task; the task stays complete")
	if err := c.parse(args); err != nil {
		return err
	}
	if len(c.args) > 0 {
		if err := removedVerifyMode(c.args[0]); err != nil {
			return err
		}
	}
	if len(c.args) < 1 {
		return usage("verify needs a mode: `atask verify proof`, `atask verify regression`, `atask verify complete`, or `atask verify complete GROUP`")
	}
	if c.args[0] == "cancel" {
		return c.verifyCancel(ctx, c.args[1:])
	}
	if c.args[0] == string(verification.ModeComplete) && len(c.args) == 2 {
		if handled, err := c.verifyGroup(ctx, c.args[1]); handled {
			return err
		}
	}
	mode, err := verification.ParseMode(c.args[0])
	if err != nil {
		return usage("%v", err)
	}
	var tok execution.Token
	if mode == verification.ModeComplete && !*reverify && len(c.args) == 2 && task.IsID(c.args[1]) {
		tok, err = c.takeOverRemoved(ctx, task.ID(c.args[1]))
	} else {
		tok, err = c.token(ctx, c.args[1:])
	}
	if err != nil {
		return err
	}
	e, err := c.engine(ctx)
	if err != nil {
		return err
	}
	var res app.VerifyResult
	switch {
	case *reverify && mode != verification.ModeComplete:
		return usage("--reverify applies to `verify complete` only")
	case *reverify:
		res, err = e.Reverify(ctx, tok)
	default:
		err = runUntilTerminated(ctx, func(ctx context.Context) (verr error) {
			res, verr = e.Verify(ctx, tok, mode)
			return verr
		}, func(ctx context.Context) { _, _ = e.AbandonVerify(ctx, tok) })
	}
	if err != nil {
		return err
	}
	return c.emit(res, func(w io.Writer) { renderVerify(w, res) })
}

// verifyCancel force-closes the verification runs still recorded running
// for the session, so a wedged `verify` stops holding the task.
func (c *ctxt) verifyCancel(ctx context.Context, rest []string) error {
	tok, err := c.token(ctx, rest)
	if err != nil {
		return err
	}
	e, err := c.engine(ctx)
	if err != nil {
		return err
	}
	res, err := e.CancelVerify(ctx, tok)
	if err != nil {
		return err
	}
	return c.emit(res, func(w io.Writer) { say(w, "%s\n", res.Message) })
}

// verifyGroup completes the group ref names: its proofs run on the merge of
// every child's completed revision. handled is false when ref is not a
// group, so the caller treats it as a session token.
func (c *ctxt) verifyGroup(ctx context.Context, ref string) (handled bool, err error) {
	pid, e, isGroup := c.findGroup(ctx, ref)
	if !isGroup {
		return false, nil
	}
	res, err := e.VerifyGroup(ctx, pid, ref)
	if err != nil {
		return true, err
	}
	return true, c.emit(res, func(w io.Writer) { renderVerify(w, res) })
}

func runContext(ctx context.Context, c *ctxt, args []string) error {
	hook := c.fs.Bool("hook", false, "print the current claim's minimal context")
	changed := c.fs.Bool("changed", false, "with --hook: print only when the context changed since the last emission for this session")
	if err := c.parse(args); err != nil {
		return err
	}
	if *changed && !*hook {
		return usage("--changed only works with --hook")
	}
	if *hook {
		if len(c.args) != 0 {
			return usage("context --hook takes no task id")
		}
		return runContextHook(ctx, c, *changed)
	}
	if len(c.args) == 0 {
		return c.emit(map[string]string{"prompt": AgentContract}, func(w io.Writer) {
			_, _ = io.WriteString(w, AgentContract)
		})
	}
	if len(c.args) != 1 {
		return usage("context takes no arguments, or one task id")
	}
	e, err := c.engine(ctx)
	if err != nil {
		return err
	}
	ref := c.args[0]
	var cx app.Context
	if task.IsID(ref) {
		cx, err = e.Context(ctx, "", ref, "", false)
	} else {
		id, rerr := c.resolveProject(ctx)
		if rerr != nil {
			return rerr
		}
		cx, err = e.Context(ctx, id, ref, "", false)
	}
	if err != nil {
		return err
	}
	return c.emit(cx, func(w io.Writer) {
		_, _ = io.WriteString(w, cx.Prompt)
	})
}

// runContextHook prints the current claim's context. With changed it stays
// silent unless the output differs from the last emission: the session's
// when the hook payload carries one, else the resolution context's (cwd).
func runContextHook(ctx context.Context, c *ctxt, changed bool) error {
	e, err := c.engine(ctx)
	if err != nil {
		return err
	}
	tok, err := c.token(ctx, nil)
	if err != nil {
		tok = ""
	}
	out, err := e.HookContext(ctx, tok)
	if err != nil {
		return err
	}
	if changed {
		if fresh, err := e.RecordHookEmission(hookEmissionKey(c.env.Cwd, c.env.Stdin), out); err != nil {
			return err
		} else if !fresh {
			return nil
		}
	}
	_, err = c.env.Stdout.Write(out)
	return err
}

// hookSessionID reads the Claude Code hook payload and returns its
// session_id ("" when stdin is missing or carries none).
func hookSessionID(in io.Reader) string {
	if in == nil {
		return ""
	}
	var payload struct {
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(io.LimitReader(in, hookPayloadLimit)).Decode(&payload); err != nil {
		return ""
	}
	return payload.SessionID
}

// hookEmissionKey identifies the emission RecordHookEmission stores under:
// the hook payload's session_id when present, else a hash of the
// resolution context (cwd), so session-less callers dedupe per context
// instead of printing on every prompt.
func hookEmissionKey(cwd string, in io.Reader) string {
	if sid := hookSessionID(in); sid != "" {
		return sid
	}
	sum := sha256.Sum256([]byte("cwd:" + cwd))
	return hex.EncodeToString(sum[:])
}

const hookPayloadLimit = 1 << 20

func init() {
	register("context", "operating contract, or worker handoff for a task id", runContext)
}

// takeOverRemoved is `verify complete ID`: the board's live claim of id whose
// workspace was removed is taken over, and its new token is used directly.
func (c *ctxt) takeOverRemoved(ctx context.Context, id task.ID) (execution.Token, error) {
	e, err := c.engine(ctx)
	if err != nil {
		return "", err
	}
	s, err := e.ClaimRemoved(ctx, id)
	if err != nil {
		return "", err
	}
	// Said before the checks run: if they fail, the claim continues there.
	say(c.env.Stderr, "%s: workspace was removed; taken over as attempt %d in %s\n", id, s.AttemptSeq, s.Workspace)
	return s.Token, nil
}

// findGroup resolves the project and engine when ref names a group. Any
// lookup failure means ref is not a group, so the caller tries it as a token.
func (c *ctxt) findGroup(ctx context.Context, ref string) (project.ID, *app.Engine, bool) {
	pid, err := c.resolveProject(ctx)
	if err != nil {
		return "", nil, false
	}
	e, err := c.engine(ctx)
	if err != nil {
		return "", nil, false
	}
	v, err := e.Show(ctx, pid, ref, false)
	return pid, e, err == nil && v.Kind == task.KindGroup
}

// looksLikeToken reports whether s has the shape of a session token, so a
// stray word is never mistaken for one.
func looksLikeToken(s string) bool {
	_, err := execution.ParseToken(s)
	return err == nil
}

// strayArgument explains an extra positional that is not a session token:
// usually an unquoted multi-word flag value or a task id.
func strayArgument(arg string) error {
	what := "an extra argument"
	if task.IsID(arg) {
		what = "a task id"
	}
	return usage("%q is %s, not a session token: quote flag values (--done \"two words\"); the token comes from the task worktree, ATASK_SESSION, or one positional TOKEN (or '-' for stdin); log and verify act on the claimed task and take no task id (except `verify complete ID` for a removed workspace)", arg, what)
}
