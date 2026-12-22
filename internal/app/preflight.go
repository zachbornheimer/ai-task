package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/process"
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/proof"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// preflightBudget caps the claim-time proof run. The check itself still
// keeps its own size budget when that is shorter.
const preflightBudget = 30 * time.Second

// preflightPrefix marks a workspace_error written by the claim preflight,
// so a later claim can tell it from a worktree that could not be prepared.
const preflightPrefix = "proof preflight: "

// sandboxDenial is the Seatbelt message for a read or write the profile
// refuses. It is the only failure the preflight treats as environmental:
// a proof that ran and failed its own assertion is the worker's job.
const sandboxDenial = "Operation not permitted"

// preflightClaim runs the proof preflight for the task req would claim,
// before claimOnce grants a lease. An explicit claim of one task checks
// that task; an automatic claim checks the oldest claimable candidate, so
// a refused task is marked and the next candidate is tried.
func (e *Engine) preflightClaim(ctx context.Context, req ClaimRequest) error {
	var blocked task.ID
	for {
		r, proj, dir, ok, err := e.preflightTarget(ctx, req, blocked)
		if err != nil || !ok {
			return err
		}
		if err := e.preflight(ctx, r, proj, dir); err != nil {
			if req.TaskID != nil {
				return err
			}
			blocked = r.Task.ID
			continue
		}
		return nil
	}
}

// preflightTarget is the task req would claim, skipping one the preflight
// just refused. dir is the claiming directory for a rootless project and the
// project root otherwise: the task worktree does not exist until the claim
// grants it.
func (e *Engine) preflightTarget(ctx context.Context, req ClaimRequest, skip task.ID) (sqlite.Record, project.Project, string, bool, error) {
	var r sqlite.Record
	var proj project.Project
	var found bool
	err := e.store.Read(ctx, func(tx *sqlite.Tx) error {
		var err error
		if req.TaskID != nil {
			if r, err = tx.GetRecord(*req.TaskID); err != nil {
				return err
			}
			if proj, err = tx.GetProject(r.Task.ProjectID); err != nil {
				return err
			}
			found = true
			return nil
		}
		maxAttempts := project.DefaultMaxAttempts
		if req.ProjectID != "" {
			if proj, err = tx.GetProject(req.ProjectID); err != nil {
				return err
			}
			maxAttempts = proj.MaxAttempts
		}
		now := e.now()
		var ok bool
		if req.GroupID != "" {
			r, ok, err = tx.GroupClaimCandidate(req.GroupID, now, maxAttempts)
		} else {
			r, ok, err = tx.ClaimCandidate(req.ProjectID, now, maxAttempts)
		}
		if err != nil || !ok {
			return err
		}
		if r.Task.ID == skip {
			// The refusal is recorded, so the candidate must already be gone.
			// Seeing it again means the write did not take; stop rather than loop.
			return fault.New(fault.CodeStalled, "%s: proof preflight refused the claim and the task is still the candidate", skip)
		}
		proj, err = tx.GetProject(r.Task.ProjectID)
		found = err == nil
		return err
	})
	if err != nil || !found {
		return r, proj, "", false, err
	}
	dir := proj.RootPath
	if proj.Rootless() {
		dir = e.cwd
	}
	return r, proj, dir, true, nil
}

// preflight runs the task's proof once under the sandbox policy the check
// will run under, before the claim grants a lease. A proof the sandbox
// denies (a credential or path the profile hides) refuses the claim, records
// a blocker note naming the first failing stderr line, and marks the task
// needs_attention. A proof that merely fails its assertion is the worker's
// job and is not preflighted again.
//
// The refusal is cached on the task. A later claim skips the run while the
// proof and the sandbox config are unchanged, and runs it again when either
// changes. Rootless projects and an unconfined sandbox skip the preflight:
// there is no confinement for the proof to fail under.
func (e *Engine) preflight(ctx context.Context, r sqlite.Record, proj project.Project, dir string) error {
	if !e.checksConfined(proj) || r.Task.Verification.Proof == nil {
		return nil
	}
	spec := *r.Task.Verification.Proof
	sig := preflightSignature(spec, e.sandbox)
	if line, ok := cachedPreflight(r.WorkspaceError, sig); ok {
		return preflightRefusal(r.Task.ID, line)
	}
	runCtx, cancel := context.WithTimeout(ctx, preflightBudget)
	defer cancel()
	res, proc := e.runPreflight(runCtx, spec, dir)
	if res.Passed || res.TimedOut || !sandboxDenied(res, proc) {
		return nil
	}
	line := firstLine(proc.Stderr)
	if line == "" {
		line = firstLine(res.Output)
	}
	note := preflightNote(sig, line)
	now := e.now()
	if err := e.store.Write(ctx, func(tx *sqlite.Tx) error {
		return tx.SetWorkspaceError(r.Task.ID, note, now)
	}); err != nil {
		return err
	}
	e.notify()
	return preflightRefusal(r.Task.ID, line)
}

// runPreflight executes spec in dir under the engine's sandbox policy and
// the same environment a verification check gets.
func (e *Engine) runPreflight(ctx context.Context, spec proof.ProofSpec, dir string) (proof.RunResult, process.Result) {
	runner := e.runner(false, proof.WithBudget(preflightBudget))
	gate, err := verification.ProofGate(spec)
	if err != nil {
		return proof.RunResult{Output: err.Error()}, process.Result{Err: err}
	}
	if gate.Eval != nil {
		rr := runner.Run(ctx, proof.CheckProof, spec, dir)
		code := 1
		if rr.Passed {
			code = 0
		}
		return rr, process.Result{Started: true, ExitCode: code, Stderr: rr.Output, FinishedAt: rr.StartedAt}
	}
	return runner.RunCommand(ctx, proof.CheckProof, spec, proof.Command{
		Argv: gate.Command, Dir: proof.ResolveDir(dir, gate.Dir), Env: checkEnv(dir), Cap: preflightBudget,
	})
}

// sandboxDenied reports that the check sandbox, not the proof's own
// assertion, stopped the run. A command that never started is the same
// class: the check could not run under the policy.
func sandboxDenied(res proof.RunResult, proc process.Result) bool {
	if !proc.Started {
		return proc.Err != nil
	}
	return strings.Contains(proc.Stderr, sandboxDenial) || strings.Contains(res.Output, sandboxDenial)
}

func preflightRefusal(id task.ID, line string) error {
	return fault.New(fault.CodeStalled, "%s: proof fails under the check sandbox (%s); the task needs attention and is skipped by claims until the proof or the sandbox config changes", id, line)
}

// attentionReason is what a needs_attention task shows: a preflight refusal
// names the failing stderr line, anything else is a worktree that could not
// be prepared.
func attentionReason(id task.ID, msg string) string {
	if rest, ok := strings.CutPrefix(msg, preflightPrefix); ok {
		_, line, found := strings.Cut(rest, " ")
		if !found {
			line = rest
		}
		return "proof fails under the check sandbox (" + line + "); change the proof or the sandbox config, then `atask update " + string(id) + " --reset-attempts`"
	}
	return "workspace unusable: " + msg + "; fix the worktree and `atask claim " + string(id) + "`, or `atask update " + string(id) + " --reset-attempts`"
}

func preflightNote(sig, line string) string {
	return preflightPrefix + sig + " " + line
}

// cachedPreflight reports the recorded failing line when msg is a preflight
// refusal for sig, so an unchanged proof is not run again.
func cachedPreflight(msg, sig string) (string, bool) {
	rest, ok := strings.CutPrefix(msg, preflightPrefix+sig+" ")
	return rest, ok && rest != ""
}

// preflightSignature names the proof and the sandbox config that confined
// it. Either changing invalidates a cached refusal.
func preflightSignature(spec proof.ProofSpec, cfg proof.SandboxConfig) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		spec.String(),
		string(cfg.Mode),
		strings.Join(cfg.ExtraWrite, "\n"),
		strings.Join(cfg.ExtraRead, "\n"),
	}, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// firstLine is the first non-empty line of s, trimmed.
func firstLine(s string) string {
	for line := range strings.SplitSeq(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return "proof failed"
}
