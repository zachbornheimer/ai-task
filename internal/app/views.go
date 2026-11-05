package app

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/zachbornheimer/ai-task/internal/execution"
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/proof"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// Rel is a related task as shown in views.
type Rel struct {
	ID     task.ID     `json:"id"`
	Key    string      `json:"key,omitempty"`
	Title  string      `json:"title"`
	Status task.Status `json:"status"`
}

// Progress is a group's derived member completion.
type Progress struct {
	Complete int `json:"complete"`
	Total    int `json:"total"`
	// Started counts executable members that have ever had an attempt
	// (complete ones included): a group is ◐ as soon as one has.
	Started int `json:"started"`
}

// AttemptView describes an execution attempt without its token.
type AttemptView struct {
	Seq            int                 `json:"seq"`
	StartedAt      time.Time           `json:"started_at"`
	LeaseExpiresAt time.Time           `json:"lease_expires_at"`
	LeaseActive    bool                `json:"lease_active"`
	EndedAt        *time.Time          `json:"ended_at,omitempty"`
	EndReason      execution.EndReason `json:"end_reason,omitempty"`
	Workspace      string              `json:"workspace,omitempty"`
	Branch         string              `json:"branch,omitempty"`
}

// SubmissionView describes a submission and its newest run.
type SubmissionView struct {
	ID           int64            `json:"id"`
	AttemptSeq   int              `json:"attempt"`
	Revision     string           `json:"revision,omitempty"`
	SubmittedAt  time.Time        `json:"submitted_at"`
	Verification sqlite.RunStatus `json:"verification"`
	RunID        int64            `json:"run_id,omitempty"`
	Summary      string           `json:"summary,omitempty"`
}

// RunView is a verification run with its evidence.
type RunView struct {
	ID           int64                   `json:"id"`
	Mode         verification.Mode       `json:"mode"`
	Status       sqlite.RunStatus        `json:"status"`
	AttemptSeq   int                     `json:"attempt,omitempty"`
	SubmissionID int64                   `json:"submission_id,omitempty"`
	JobID        int64                   `json:"job_id,omitempty"`
	Revision     string                  `json:"revision,omitempty"`
	PolicyDigest string                  `json:"policy_digest"`
	Environment  string                  `json:"environment,omitempty"`
	StartedAt    *time.Time              `json:"started_at,omitempty"`
	FinishedAt   *time.Time              `json:"finished_at,omitempty"`
	Summary      string                  `json:"summary,omitempty"`
	Evidence     []verification.Evidence `json:"evidence,omitempty"`
}

// VerificationSummary shows the latest run of each kind.
type VerificationSummary struct {
	Task       *RunView `json:"task,omitempty"`
	Regression *RunView `json:"regression,omitempty"`
	Complete   *RunView `json:"complete,omitempty"`
}

// History is the opt-in full record of a task.
type History struct {
	Logs        []execution.RecordedLog `json:"logs"`
	Attempts    []AttemptView           `json:"attempts"`
	Submissions []SubmissionView        `json:"submissions"`
	Runs        []RunView               `json:"runs"`
}

// TaskView is the read model for one task or group.
type TaskView struct {
	// Note explains an outcome the caller might not expect, e.g. a release of an
	// already-expired lease.
	Note        string                     `json:"note,omitempty"`
	ID          task.ID                    `json:"id"`
	Kind        task.Kind                  `json:"kind"`
	Key         string                     `json:"key,omitempty"`
	Project     string                     `json:"project,omitempty"`  // home
	Projects    []string                   `json:"projects,omitempty"` // ordered; first is the home
	Title       string                     `json:"title"`
	Outcome     string                     `json:"outcome,omitempty"`
	Constraints []string                   `json:"constraints,omitempty"`
	Acceptance  []task.AcceptanceCriterion `json:"acceptance,omitempty"`
	Checks      []verification.CheckSpec   `json:"task_checks,omitempty"`
	Proof       *proof.ProofSpec           `json:"proof,omitempty"`
	Regression  *proof.ProofSpec           `json:"regression,omitempty"`
	ContractRev int                        `json:"contract_rev"`
	Status      task.Status                `json:"status"`
	// Started reports whether any execution attempt ever existed: the
	// difference between ○ (never started) and ◐ (started, not complete).
	Started      bool                `json:"started"`
	Group        *Rel                `json:"group,omitempty"`
	Children     []Rel               `json:"children,omitempty"`
	Progress     *Progress           `json:"progress,omitempty"`
	Requires     []Rel               `json:"requires,omitempty"`
	Blocks       []Rel               `json:"blocks,omitempty"`
	Attempt      *AttemptView        `json:"attempt,omitempty"`
	Submission   *SubmissionView     `json:"submission,omitempty"`
	Verification VerificationSummary `json:"verification"`
	Handoff      *execution.Handoff  `json:"handoff,omitempty"`
	// GroupVerification is an epic's own verification state (groups with
	// checks only).
	GroupVerification *GroupVerification `json:"group_verification,omitempty"`
	Failures          int                `json:"failures,omitempty"`
	// RunResults is every recorded check run of the task, oldest first
	// (full depth only).
	RunResults []proof.RunResult `json:"run_results,omitempty"`
	// Actions are the task's on-complete actions and their latest runs
	// (full depth only).
	Actions []proof.ActionResult `json:"actions,omitempty"`
	// LastError is the most recent environment or authority problem that
	// stopped a verification without counting as a failure.
	LastError string `json:"last_error,omitempty"`
	// AttentionReason says why a needs_attention task needs a planner.
	AttentionReason   string     `json:"attention_reason,omitempty"`
	NextEligibleAt    *time.Time `json:"next_eligible_at,omitempty"`
	CompletedAt       *time.Time `json:"completed_at,omitempty"`
	CompletedRevision string     `json:"completed_revision,omitempty"`
	ArchivedAt        *time.Time `json:"archived_at,omitempty"`
	ArchiveReason     string     `json:"archive_reason,omitempty"`
	Creator           string     `json:"creator,omitempty"`
	CreatedCwd        string     `json:"created_cwd,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	History           *History   `json:"history,omitempty"`
	// CheckHistory is every recorded change to the checks of a task that
	// had been claimed when it changed.
	CheckHistory []task.CheckChange `json:"check_history,omitempty"`
}

// GroupView is a group with derived progress.
type GroupView struct {
	ID       task.ID  `json:"id"`
	Key      string   `json:"key,omitempty"`
	Title    string   `json:"title"`
	ParentID task.ID  `json:"parent_id,omitempty"`
	Progress Progress `json:"progress"`
	// Complete is derived: a nonempty member set that is fully complete,
	// and, for a group with checks, those checks passed.
	Complete bool `json:"complete"`
	// Checks and Verification describe an epic's own verification.
	Checks       []verification.CheckSpec `json:"checks,omitempty"`
	Verification *GroupVerification       `json:"verification,omitempty"`
	LastError    string                   `json:"last_error,omitempty"`
	// ArchivedAt is set for archived groups (listed by `list archived`).
	ArchivedAt *time.Time `json:"archived_at,omitempty"`
}

// Summary is the project-level view a driver needs.
type Summary struct {
	ProjectID project.ID          `json:"project_id"`
	PlanRev   uint64              `json:"plan_rev"`
	Total     int                 `json:"total"`
	Open      int                 `json:"open"`
	Counts    map[task.Status]int `json:"counts"`
	// Claimable counts tasks a Claim could take now.
	Claimable int `json:"claimable"`
	// Active counts work in flight that can still make progress: live
	// claims and running verification.
	Active int `json:"active"`
	// PendingEpics counts groups whose members are complete and whose own
	// checks are waiting for, or running under, a verifier.
	PendingEpics int `json:"pending_epics,omitempty"`
	// Cooling counts tasks in retry cooldown: not claimable now, claimable
	// later without anyone's intervention.
	Cooling int `json:"cooling,omitempty"`
	// NextEligibleAt is the earliest cooldown expiry, when Cooling > 0.
	NextEligibleAt *time.Time `json:"next_eligible_at,omitempty"`
	// Done: every executable task is complete (groups and archived tasks
	// do not count).
	Done bool `json:"done"`
	// Stalled: open tasks remain, nothing is claimable, nothing is active,
	// and nothing is cooling: no progress is possible without a planner.
	Stalled bool `json:"stalled"`
	// Reasons explains a stall for humans.
	Reasons []string `json:"reasons,omitempty"`
}

// PlanSnapshot is the whole current plan.
type PlanSnapshot struct {
	Revision uint64      `json:"plan_rev"`
	Tasks    []TaskView  `json:"tasks"`
	Groups   []GroupView `json:"groups"`
	Summary  Summary     `json:"summary"`
	// Truncated reports that a Limit dropped matching rows.
	Truncated bool `json:"truncated,omitempty"`
}

// Session is what Claim returns: the only place a token is ever emitted.
type Session struct {
	Task       TaskView        `json:"task"`
	Token      execution.Token `json:"token"`
	AttemptSeq int             `json:"attempt"`
	LeaseUntil time.Time       `json:"lease_until"`
	Workspace  string          `json:"workspace,omitempty"`
	Branch     string          `json:"branch,omitempty"`
	// TargetBranch is the branch verified work is promoted to and the one
	// to merge into the task branch when integration reports a conflict;
	// TargetRevision is its head when the claim was made.
	TargetBranch   string `json:"target_branch,omitempty"`
	TargetRevision string `json:"target_revision,omitempty"`
	// Regression lists the project's regression checks, which `verify
	// complete` runs after the task checks.
	Regression []verification.CheckSpec `json:"regression_checks"`
	// WorkspaceDirty reports uncommitted changes left by an earlier attempt
	// in the reused worktree.
	WorkspaceDirty bool `json:"workspace_dirty,omitempty"`
	// QuarantinedWorkspace is where the previous attempt's worktree was
	// moved because that attempt never ended cleanly; its uncommitted
	// edits (if WorkspaceDirty) are there, untouched.
	QuarantinedWorkspace string            `json:"quarantined_workspace,omitempty"`
	Resumed              bool              `json:"resumed"`
	Handoff              execution.Handoff `json:"handoff"`
}

// VerifyResult reports one verification invocation.
type VerifyResult struct {
	TaskID       task.ID                 `json:"task_id"`
	Mode         verification.Mode       `json:"mode"`
	RunID        int64                   `json:"run_id,omitempty"`
	Revision     string                  `json:"revision,omitempty"`
	Passed       bool                    `json:"passed"`
	Completed    bool                    `json:"completed"`
	SubmissionID int64                   `json:"submission_id,omitempty"`
	Status       task.Status             `json:"status"`
	Summary      string                  `json:"summary"`
	Evidence     []verification.Evidence `json:"evidence"`
	Message      string                  `json:"message,omitempty"`
	Replayed     bool                    `json:"replayed,omitempty"`
	// Warnings: checks that passed but used more than half their budget.
	Warnings []string `json:"warnings,omitempty"`
	// Base says how each required child entered the base the run judged
	// (group verification): already in the target by which rule, or merged.
	Base []string `json:"base,omitempty"`
	// Actions are the task's on-complete actions after this call ran any
	// that were pending or failed (complete only).
	Actions []proof.ActionResult `json:"actions,omitempty"`
	// LogDir is the run's directory: one <check>.log per executed check
	// with its complete output, and result.json with this result.
	LogDir string `json:"log_dir,omitempty"`
	// ChecksChangedAfterClaim is true when the task's checks changed since
	// the current attempt began; CheckChanges lists those changes
	// (complete only).
	ChecksChangedAfterClaim bool               `json:"checks_changed_after_claim"`
	CheckChanges            []task.CheckChange `json:"check_changes,omitempty"`
	// Phases is where this run's wall time went, one entry per stage (see
	// PhaseTiming). A slow completion names its slow stage here instead of
	// showing one opaque total.
	Phases []PhaseTiming `json:"phases,omitempty"`
}

// MarshalJSON adds run_results: the RunResult of every executed check, in
// evidence order. It is derived so every path that returns a result,
// including a failure carried in an error's Details, reports it.
func (r VerifyResult) MarshalJSON() ([]byte, error) {
	type plain VerifyResult
	return json.Marshal(struct {
		plain
		RunResults []proof.RunResult `json:"run_results"`
	}{plain(r), runResultsOf(r.Evidence)})
}

func rel(r sqlite.Record, st task.Status) Rel {
	return Rel{ID: r.Task.ID, Key: r.Task.Key, Title: r.Task.Description, Status: st}
}

func attemptView(a *execution.Attempt, now time.Time) *AttemptView {
	if a == nil {
		return nil
	}
	return &AttemptView{Seq: a.Seq, StartedAt: a.StartedAt, LeaseExpiresAt: a.LeaseExpiresAt, LeaseActive: a.LeaseActive(now), EndedAt: a.EndedAt, EndReason: a.EndReason, Workspace: a.WorkspacePath, Branch: a.WorkspaceBranch}
}

func submissionView(s *sqlite.Submission) *SubmissionView {
	if s == nil {
		return nil
	}
	v := &SubmissionView{ID: s.ID, AttemptSeq: s.AttemptSeq, Revision: s.Revision, SubmittedAt: s.SubmittedAt, Verification: s.RunStatus()}
	if r := s.Run; r != nil {
		v.RunID, v.Summary = r.ID, r.Summary
	}
	return v
}

func runView(r sqlite.Run, attemptSeq int, evidence []verification.Evidence) RunView {
	return RunView{ID: r.ID, Mode: r.Mode, Status: r.Status, AttemptSeq: attemptSeq, SubmissionID: r.SubmissionID, JobID: r.JobID, Revision: r.Revision, PolicyDigest: r.PolicyDigest, Environment: r.Environment, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, Summary: r.Summary, Evidence: evidence}
}

// viewDepth selects how much of a task to load.
type viewDepth int

const (
	// viewList: the row a listing needs: identity, status, group, and the
	// prerequisites of a blocked task. One or two extra queries per row.
	viewList viewDepth = iota
	// viewShow: everything a detail view shows, bounded handoff included.
	viewShow
	// viewFull: viewShow plus full history, runs and evidence.
	viewFull
)

// buildView assembles a TaskView inside a transaction.
func (e *Engine) buildView(tx *sqlite.Tx, r sqlite.Record, p project.Project, now time.Time, full bool, head targetHead) (TaskView, error) {
	depth := viewShow
	if full {
		depth = viewFull
	}
	return e.buildViewDepth(tx, r, p, now, depth, head, nil)
}

// viewBatch is the set-based preload of one listing: the neighbor
// records, requirement ids, and check changes every listed row may read,
// loaded with one query per fact for the whole listing instead of one or
// more queries per row. A nil batch (Show, claim, context) falls back to
// the per-row queries with identical results.
type viewBatch struct {
	records  map[task.ID]sqlite.Record
	requires map[task.ID][]task.ID
	changes  map[task.ID][]task.CheckChange
}

// recordFor loads one neighbor record: the listing's batch when it holds
// the id, the per-row query otherwise (same rows, same errors).
func recordFor(tx *sqlite.Tx, b *viewBatch, id task.ID) (sqlite.Record, error) {
	if b != nil {
		if r, ok := b.records[id]; ok && r.Task.ID != "" {
			return r, nil
		}
	}
	return tx.GetRecord(id)
}

// requirementIDsOf lists the ids a task requires: from the batch when it
// covers the task, per-row otherwise.
func requirementIDsOf(tx *sqlite.Tx, b *viewBatch, id task.ID) ([]task.ID, error) {
	if b != nil {
		if ids, ok := b.requires[id]; ok {
			return ids, nil
		}
	}
	return tx.RequirementIDs(id)
}

// checkChangesOf lists a task's recorded check changes: from the batch
// when it covers the task, per-row otherwise.
func checkChangesOf(tx *sqlite.Tx, b *viewBatch, id task.ID) ([]task.CheckChange, error) {
	if b != nil {
		if changes, ok := b.changes[id]; ok {
			return changes, nil
		}
	}
	return tx.CheckChanges(id, time.Time{})
}

// relFor loads the light relation row for a neighbor.
func relFor(tx *sqlite.Tx, b *viewBatch, id task.ID, p project.Project, now time.Time) (Rel, bool, error) {
	n, err := recordFor(tx, b, id)
	if err != nil {
		return Rel{}, false, err
	}
	if n.Task.Archived() {
		return Rel{}, false, nil
	}
	return rel(n, n.Status(now, p.MaxAttempts)), true, nil
}

func (e *Engine) buildViewDepth(tx *sqlite.Tx, r sqlite.Record, p project.Project, now time.Time, depth viewDepth, head targetHead, batch *viewBatch) (TaskView, error) {
	st := r.Status(now, p.MaxAttempts)
	t := r.Task
	names, err := projectNames(tx, t, p)
	if err != nil {
		return TaskView{}, err
	}
	v := TaskView{
		Projects: names,
		ID:       t.ID, Kind: t.Kind, Key: t.Key, Project: p.Name, Title: t.Description, Outcome: t.Outcome, Constraints: t.Constraints,
		Checks: t.Verification.TaskChecks, Proof: t.Verification.Proof, Regression: t.Verification.RegressionProof, ContractRev: t.ContractRev, Status: st, Started: r.Attempt != nil,
		Attempt: attemptView(r.Attempt, now), Submission: submissionView(r.Submission),
		Failures: r.Failures, LastError: r.LastError, CompletedAt: r.CompletedAt, CompletedRevision: r.CompletedRevision, ArchivedAt: t.ArchivedAt, ArchiveReason: t.ArchiveReason, Creator: t.Creator, CreatedCwd: t.CreatedCwd, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
	if st == task.StatusNeedsAttention {
		facts := r.Facts(now, p.MaxAttempts)
		switch {
		case facts.Exhausted:
			v.AttentionReason = fmt.Sprintf("attempts exhausted (%d failures); `atask update --reset-attempts` after fixing the cause", r.Failures)
		case facts.WorkspaceBlocked:
			v.AttentionReason = "workspace unusable: " + r.WorkspaceError + "; fix the worktree and `atask claim " + string(t.ID) + "`, or `atask update --reset-attempts`"
		}
	}
	if !r.NextEligibleAt.IsZero() && r.NextEligibleAt.After(now) {
		ne := r.NextEligibleAt
		v.NextEligibleAt = &ne
	}
	if t.ParentID != "" {
		if g, err := recordFor(tx, batch, t.ParentID); err == nil {
			gr := rel(g, task.StatusGroup)
			v.Group = &gr
		}
	}
	if r.Attempt != nil {
		changes, err := checkChangesOf(tx, batch, t.ID)
		if err != nil {
			return v, err
		}
		if len(changes) > 0 {
			v.CheckHistory = changes
		}
	}
	if depth == viewList {
		if t.Kind == task.KindTask && st == task.StatusBlocked {
			ids, err := requirementIDsOf(tx, batch, t.ID)
			if err != nil {
				return v, err
			}
			for _, id := range ids {
				rr, ok, err := relFor(tx, batch, id, p, now)
				if err != nil {
					return v, err
				}
				if ok {
					v.Requires = append(v.Requires, rr)
				}
			}
		}
		return v, nil
	}
	if err := tx.LoadAcceptance(&t); err != nil {
		return v, err
	}
	v.Acceptance = t.Acceptance
	if t.Kind == task.KindGroup {
		children, err := tx.Children(t.ID)
		if err != nil {
			return v, err
		}
		prog := &Progress{}
		for i := range children {
			c := &children[i]
			cs := c.Status(now, p.MaxAttempts)
			v.Children = append(v.Children, rel(*c, cs))
			if c.Task.Kind == task.KindTask {
				prog.Total++
				if cs == task.StatusComplete {
					prog.Complete++
				}
			} else {
				gp, err := e.groupProgress(tx, c.Task.ID, p, now)
				if err != nil {
					return v, err
				}
				prog.Total += gp.Total
				prog.Complete += gp.Complete
			}
		}
		v.Progress = prog
		if verification.HasRequired(t.Verification.TaskChecks) {
			gv, err := e.groupVerification(tx, r, p, now, head)
			if err != nil {
				return v, err
			}
			v.GroupVerification = &gv
		}
		return v, nil
	}
	reqs, err := tx.Requirements(t.ID)
	if err != nil {
		return v, err
	}
	for i := range reqs {
		d := &reqs[i]
		if d.Task.Archived() {
			continue
		}
		v.Requires = append(v.Requires, rel(*d, d.Status(now, p.MaxAttempts)))
	}
	deps, err := tx.Dependents(t.ID)
	if err != nil {
		return v, err
	}
	for i := range deps {
		d := &deps[i]
		if d.Task.Archived() {
			continue
		}
		v.Blocks = append(v.Blocks, rel(*d, d.Status(now, p.MaxAttempts)))
	}
	h, err := tx.Handoff(t.ID)
	if err != nil {
		return v, err
	}
	v.Handoff = &h
	runs, err := tx.RunsForTask(t.ID)
	if err != nil {
		return v, err
	}
	seqOf := map[int64]int{}
	attempts, err := tx.Attempts(t.ID)
	if err != nil {
		return v, err
	}
	for i := range attempts {
		a := &attempts[i]
		seqOf[a.ID] = a.Seq
	}
	for i := range runs {
		run := &runs[i]
		rv := runView(*run, seqOf[run.AttemptID], nil)
		switch run.Mode {
		case verification.ModeProof:
			v.Verification.Task = &rv
		case verification.ModeRegression:
			v.Verification.Regression = &rv
		default:
			v.Verification.Complete = &rv
		}
	}
	if depth == viewFull {
		hist := &History{Logs: []execution.RecordedLog{}, Attempts: []AttemptView{}, Submissions: []SubmissionView{}, Runs: []RunView{}}
		if hist.Logs, err = tx.Logs(t.ID, 10000, 0); err != nil {
			return v, err
		}
		for i := range attempts {
			hist.Attempts = append(hist.Attempts, *attemptView(&attempts[i], now))
		}
		subs, err := tx.Submissions(t.ID)
		if err != nil {
			return v, err
		}
		for i := range subs {
			hist.Submissions = append(hist.Submissions, *submissionView(&subs[i]))
		}
		for i := range runs {
			run := &runs[i]
			ev, err := tx.EvidenceForRun(run.ID)
			if err != nil {
				return v, err
			}
			hist.Runs = append(hist.Runs, runView(*run, seqOf[run.AttemptID], ev))
		}
		if hist.Logs == nil {
			hist.Logs = []execution.RecordedLog{}
		}
		v.History = hist
		if v.RunResults, err = tx.RunResultsForTask(string(t.ID)); err != nil {
			return v, err
		}
		if v.Actions, err = tx.Actions(t.ID); err != nil {
			return v, err
		}
	}
	return v, nil
}

// groupProgress derives a group's member completion recursively.
func (e *Engine) groupProgress(tx *sqlite.Tx, id task.ID, p project.Project, now time.Time) (Progress, error) {
	var prog Progress
	children, err := tx.Children(id)
	if err != nil {
		return prog, err
	}
	for i := range children {
		c := &children[i]
		if c.Task.Kind == task.KindGroup {
			gp, err := e.groupProgress(tx, c.Task.ID, p, now)
			if err != nil {
				return prog, err
			}
			prog.Total += gp.Total
			prog.Complete += gp.Complete
			prog.Started += gp.Started
			continue
		}
		prog.Total++
		if c.Attempt != nil {
			prog.Started++
		}
		if c.Status(now, p.MaxAttempts) == task.StatusComplete {
			prog.Complete++
		}
	}
	return prog, nil
}

// projectNames lists a task's project names in order, reusing the already
// loaded home.
func projectNames(tx *sqlite.Tx, t task.Task, home project.Project) ([]string, error) {
	names := make([]string, 0, len(t.Projects))
	for _, id := range t.Projects {
		if id == home.ID {
			names = append(names, home.Name)
			continue
		}
		p, err := tx.GetProject(id)
		if err != nil {
			return nil, err
		}
		names = append(names, p.Name)
	}
	return names, nil
}
