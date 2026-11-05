package sqlite

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/zachbornheimer/ai-task/internal/discard"
	"github.com/zachbornheimer/ai-task/internal/execution"
	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/process"
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// InsertSubmission records an immutable submission for an attempt and
// points the task at it. The newest submission is the one that must be
// judged, so any completion fact for an older submission is withdrawn.
func (t *Tx) InsertSubmission(id task.ID, attemptID int64, revision string, now time.Time) (int64, error) {
	sid, err := t.insertID(`INSERT INTO submissions (task_id, attempt_id, revision, submitted_at) VALUES (?, ?, ?, ?)`,
		id, attemptID, revision, ms(now))
	if err != nil {
		return 0, wrapInternal(err, "insert submission")
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE tasks SET latest_submission_id = ?, completed_at = NULL, completed_submission_id = NULL, updated_at = ? WHERE id = ?`, sid, ms(now), id); err != nil {
		return 0, wrapInternal(err, "point task at submission")
	}
	return sid, nil
}

// NewRun describes a run to insert.
type NewRun struct {
	TaskID       task.ID
	AttemptID    int64
	SubmissionID int64
	JobID        int64
	Mode         verification.Mode
	Status       RunStatus
	Revision     string
	Policy       verification.Policy
	Environment  string
	Summary      string
	// HeartbeatEvery is how often the run's process stamps its heartbeat;
	// zero for runs that carry no heartbeat.
	HeartbeatEvery time.Duration
	// Owner is the process executing the run; the zero Owner (a run no
	// process executes) is never judged gone.
	Owner process.Owner
}

// Reasons a running run is closed without a result. Both openers mark a
// lost verifier (a dead process) as opposed to a failed check, and the
// attempt reaper in ReconcileRuns matches them: an abandoned or
// interrupted run never counts toward the attempt budget, and its
// attempt may be reaped once its lease expires.
const (
	AbandonedPrefix   = "abandoned:"
	InterruptedPrefix = "interrupted:"
)

const (
	abandonedOwnerGone    = AbandonedPrefix + " the verifying process (pid %d) is gone"
	abandonedNoHeartbeat  = AbandonedPrefix + " the verifying process stopped sending heartbeats"
	runInterruptedLease   = InterruptedPrefix + " the verifying attempt lease expired before the run finished"
	runInterruptedAttempt = InterruptedPrefix + " the attempt ended or its lease expired before the diagnostic run finished"
	runInterruptedEpic    = InterruptedPrefix + " the epic verifier died before the run finished; the epic will be verified again"
)

// InsertRun records a verification run.
func (t *Tx) InsertRun(r NewRun, now time.Time) (int64, error) {
	body, err := r.Policy.Canonical()
	if err != nil {
		return 0, wrapInternal(err, "encode run policy")
	}
	var started, finished, attempt, submission, job any
	switch {
	case r.Status.Final():
		started, finished = ms(now), ms(now)
	case r.Status == RunRunning:
		started = ms(now)
	}
	if r.AttemptID != 0 {
		attempt = r.AttemptID
	}
	if r.SubmissionID != 0 {
		submission = r.SubmissionID
	}
	if r.JobID != 0 {
		job = r.JobID
	}
	rid, err := t.insertID(`INSERT INTO verification_runs (task_id, attempt_id, submission_id, job_id, mode, status, revision, policy_json, policy_digest, environment, created_at, started_at, finished_at, summary, heartbeat_at, heartbeat_every_ms, owner_pid, owner_host, owner_start)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.TaskID, attempt, submission, job, r.Mode, r.Status, r.Revision, string(body), r.Policy.Digest(), r.Environment, ms(now), started, finished, r.Summary, heartbeatStamp(r, now), r.HeartbeatEvery.Milliseconds(), r.Owner.PID, r.Owner.Host, r.Owner.Start)
	if err != nil {
		return 0, wrapInternal(err, "insert verification run")
	}
	return rid, nil
}

// FinishRun records the final state of a run.
func (t *Tx) FinishRun(runID int64, status RunStatus, summary string, now time.Time) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE verification_runs SET status = ?, summary = ?, finished_at = ? WHERE id = ? AND (status = 'running' OR ? <> 'running')`, status, summary, ms(now), runID, status)
	return wrapInternal(err, "finish verification run")
}

// TouchRun stamps the heartbeat of a run that is still running.
func (t *Tx) TouchRun(runID int64, now time.Time) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE verification_runs SET heartbeat_at = ? WHERE id = ? AND status = 'running'`, ms(now), runID)
	return wrapInternal(err, "touch verification run")
}

func heartbeatStamp(r NewRun, now time.Time) int64 {
	if r.HeartbeatEvery <= 0 {
		return 0
	}
	return ms(now)
}

const runColumns = `id, task_id, attempt_id, submission_id, job_id, mode, status, revision, policy_json, policy_digest, environment, created_at, started_at, finished_at, summary`

func scanRun(sc interface{ Scan(...any) error }) (Run, error) {
	var rs runScan
	var taskID task.ID
	var submission nullInt
	err := sc.Scan(&rs.id, &taskID, &rs.attempt, &submission, &rs.job, &rs.mode, &rs.status, &rs.revision, &rs.policy, &rs.digest, &rs.env, &rs.created, &rs.started, &rs.finished, &rs.summary)
	if err != nil {
		return Run{}, err
	}
	r, err := rs.toRun(taskID, submission.Int64)
	if err != nil {
		return Run{}, err
	}
	return *r, nil
}

// GetRun loads one run.
func (t *Tx) GetRun(runID int64) (Run, error) {
	row := t.tx.QueryRowContext(t.ctx, `SELECT `+runColumns+` FROM verification_runs WHERE id = ?`, runID)
	r, err := scanRun(row)
	if isNoRows(err) {
		return Run{}, fault.New(fault.CodeNotFound, "verification run %d not found", runID)
	}
	return r, wrapInternal(err, "get run")
}

// LatestRunID returns the newest run of a submission (0 if none).
func (t *Tx) LatestRunID(submissionID int64) (int64, error) {
	var id int64
	err := t.tx.QueryRowContext(t.ctx, `SELECT id FROM verification_runs WHERE submission_id = ? ORDER BY id DESC LIMIT 1`, submissionID).Scan(&id)
	if isNoRows(err) {
		return 0, nil
	}
	return id, wrapInternal(err, "latest run")
}

// VerifyFence is the one guarded read of a final run: the token's
// attempt with its task's current generation (authority), the task's
// completion facts (contract revision, policy, archive state, unmet
// prerequisites, newest submission), and the submission's newest run
// with its status. The per-check fence and the finalization transaction
// both read it, so no completion path pays a round trip for a fact it
// already holds.
type VerifyFence struct {
	Attempt            execution.Attempt
	CurrentSeq         int
	ContractRev        int
	ArchivedAt         *time.Time
	Policy             verification.Policy
	LatestSubmissionID int64
	UnmetRequires      int
	LatestRunID        int64
	LatestRunStatus    RunStatus
}

// VerifyFence resolves the digest's attempt and its task's completion
// facts in one statement. An unknown digest is reported exactly as
// AttemptByDigest reports it.
func (t *Tx) VerifyFence(digest string, submissionID int64) (VerifyFence, error) {
	var f VerifyFence
	var started, expires, leaseMS int64
	var ended, archived, runID nullInt
	var policy string
	var reason, runStatus sql.NullString
	err := t.tx.QueryRowContext(t.ctx, `SELECT a.id, a.task_id, a.seq, a.started_at, a.lease_expires_at, a.ended_at, a.end_reason, a.workspace_path, a.workspace_branch, a.lease_ms, tk.current_attempt_seq,
		tk.contract_rev, tk.archived_at, tk.policy_json, tk.latest_submission_id,
		(SELECT count(*) FROM task_dependencies d JOIN tasks r ON r.id = d.requires_id WHERE d.task_id = tk.id AND r.completed_at IS NULL),
		vr.id, vr.status
		FROM execution_attempts a
		JOIN tasks tk ON tk.id = a.task_id
		LEFT JOIN verification_runs vr ON vr.id = (SELECT id FROM verification_runs WHERE submission_id = ? ORDER BY id DESC LIMIT 1)
		WHERE a.token_digest = ?`, submissionID, digest).
		Scan(&f.Attempt.ID, &f.Attempt.TaskID, &f.Attempt.Seq, &started, &expires, &ended, &reason, &f.Attempt.WorkspacePath, &f.Attempt.WorkspaceBranch, &leaseMS, &f.CurrentSeq,
			&f.ContractRev, &archived, &policy, &f.LatestSubmissionID, &f.UnmetRequires,
			&runID, &runStatus)
	if isNoRows(err) {
		return f, fault.New(fault.CodeInvalidSession, "unknown session token")
	}
	if err != nil {
		return f, wrapInternal(err, "verify fence")
	}
	f.Attempt.StartedAt = fromMS(started)
	f.Attempt.LeaseExpiresAt = fromMS(expires)
	f.Attempt.Lease = time.Duration(leaseMS) * time.Millisecond
	f.Attempt.EndedAt = nullMS(ended)
	f.Attempt.EndReason = execution.EndReason(reason.String)
	f.ArchivedAt = nullMS(archived)
	f.LatestRunID = runID.Int64
	f.LatestRunStatus = RunStatus(runStatus.String)
	if f.Policy, err = verification.Parse([]byte(policy)); err != nil {
		return f, wrapInternal(err, "decode task policy")
	}
	return f, nil
}

// RunningCompleteRun returns the attempt's newest `complete` run that is
// still running (0 when none is).
func (t *Tx) RunningCompleteRun(attemptID int64) (int64, error) {
	var id int64
	err := t.tx.QueryRowContext(t.ctx, `SELECT id FROM verification_runs WHERE attempt_id = ? AND mode = 'complete' AND status = 'running' ORDER BY id DESC LIMIT 1`, attemptID).Scan(&id)
	if isNoRows(err) {
		return 0, nil
	}
	return id, wrapInternal(err, "running complete run")
}

// CloseRunIfRunning closes a run that is still running, leaving a run that
// already finished untouched. It reports whether this call closed the run;
// the closer's status and summary are final.
func (t *Tx) CloseRunIfRunning(runID int64, status RunStatus, summary string, now time.Time) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE verification_runs SET status = ?, summary = ?, finished_at = ? WHERE id = ? AND status = 'running'`, status, summary, ms(now), runID)
	if err != nil {
		return false, wrapInternal(err, "close verification run")
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// Submissions lists every submission of a task, oldest first, each with its
// newest run.
func (t *Tx) Submissions(id task.ID) ([]Submission, error) {
	rows, err := t.tx.QueryContext(t.ctx, `
		SELECT s.id, s.attempt_id, a.seq, s.revision, s.submitted_at,
		       vr.id, vr.attempt_id, vr.job_id, vr.mode, vr.status, vr.revision, vr.policy_json, vr.policy_digest, vr.environment, vr.created_at, vr.started_at, vr.finished_at, vr.summary
		FROM submissions s JOIN execution_attempts a ON a.id = s.attempt_id
		LEFT JOIN verification_runs vr ON vr.id = (SELECT id FROM verification_runs WHERE submission_id = s.id ORDER BY id DESC LIMIT 1)
		WHERE s.task_id = ? ORDER BY s.id`, id)
	if err != nil {
		return nil, wrapInternal(err, "list submissions")
	}
	defer discard.CloseReadOnly(rows)
	var out []Submission
	for rows.Next() {
		var s Submission
		var at int64
		var rs runScan
		if err := rows.Scan(&s.ID, &s.AttemptID, &s.AttemptSeq, &s.Revision, &at, &rs.id, &rs.attempt, &rs.job, &rs.mode, &rs.status, &rs.revision, &rs.policy, &rs.digest, &rs.env, &rs.created, &rs.started, &rs.finished, &rs.summary); err != nil {
			return nil, wrapInternal(err, "scan submission")
		}
		s.TaskID = id
		s.SubmittedAt = fromMS(at)
		if s.Run, err = rs.toRun(id, s.ID); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// RunsForTask lists every run of a task (diagnostic and final), oldest
// first.
func (t *Tx) RunsForTask(id task.ID) ([]Run, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT `+runColumns+` FROM verification_runs WHERE task_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, wrapInternal(err, "list runs")
	}
	defer discard.CloseReadOnly(rows)
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, wrapInternal(err, "scan run")
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// InsertEvidence records one check result.
func (t *Tx) InsertEvidence(e verification.Evidence) (int64, error) {
	var reusedFrom any
	if e.ReusedFrom != 0 {
		reusedFrom = e.ReusedFrom
	}
	id, err := t.insertID(`INSERT INTO verification_results
		(run_id, check_id, check_version, check_digest, required, revision, policy_digest, started_at, finished_at, exit_code, outcome, reused, reused_from, message, stdout, stderr, log)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.RunID, e.CheckID, e.CheckVersion, e.CheckDigest, e.Required, e.Revision, e.PolicyDigest, ms(e.StartedAt), ms(e.FinishedAt), e.ExitCode, e.Outcome, e.Reused, reusedFrom, e.Message, e.Stdout, e.Stderr, e.Log)
	if err != nil {
		return 0, wrapInternal(err, "insert evidence")
	}
	if e.Run != nil {
		if err := t.InsertRunResult(e.RunID, id, *e.Run); err != nil {
			return 0, err
		}
	}
	return id, nil
}

const evidenceColumns = `id, run_id, check_id, check_version, check_digest, required, revision, policy_digest, started_at, finished_at, exit_code, outcome, reused, reused_from, message, stdout, stderr, log`

func scanEvidence(sc interface{ Scan(...any) error }) (verification.Evidence, error) {
	var e verification.Evidence
	var started, finished int64
	var reusedFrom nullInt
	err := sc.Scan(&e.ID, &e.RunID, &e.CheckID, &e.CheckVersion, &e.CheckDigest, &e.Required, &e.Revision, &e.PolicyDigest, &started, &finished, &e.ExitCode, &e.Outcome, &e.Reused, &reusedFrom, &e.Message, &e.Stdout, &e.Stderr, &e.Log)
	if err != nil {
		return e, err
	}
	e.StartedAt, e.FinishedAt = fromMS(started), fromMS(finished)
	e.ReusedFrom = reusedFrom.Int64
	return e, nil
}

// EvidenceForRun lists a run's evidence in execution order.
func (t *Tx) EvidenceForRun(runID int64) ([]verification.Evidence, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT `+evidenceColumns+` FROM verification_results WHERE run_id = ? ORDER BY id`, runID)
	if err != nil {
		return nil, wrapInternal(err, "list evidence")
	}
	defer discard.CloseReadOnly(rows)
	var out []verification.Evidence
	for rows.Next() {
		e, err := scanEvidence(rows)
		if err != nil {
			return nil, wrapInternal(err, "scan evidence")
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	discard.CloseReadOnly(rows)
	return out, t.attachRunResults(runID, out)
}

// ReconcileRuns closes final runs whose owning attempt's lease has expired
// (the verifying process is gone), closes group runs whose job lease
// expired, and ends the attempt of a verifier that died mid-run: one
// whose lease expired and whose run reconciliation concluded dead.
// Returns how many rows changed.
func (t *Tx) ReconcileRuns(now time.Time) (int64, error) {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE verification_runs SET status = 'error', finished_at = ?, summary = ?
		WHERE status = 'running' AND mode = 'complete' AND attempt_id IN (SELECT id FROM execution_attempts WHERE lease_expires_at <= ?)`, ms(now), runInterruptedLease, ms(now))
	if err != nil {
		return 0, wrapInternal(err, "reconcile final runs")
	}
	n, _ := res.RowsAffected()
	// A run whose owning process no longer exists is dead now, whatever its
	// heartbeat and attempt lease still say.
	nO, err := t.abandonRunsOfGoneOwners(now)
	if err != nil {
		return 0, err
	}
	n += nO
	// A run whose process stopped stamping its heartbeat for two intervals
	// is dead even while its attempt lease is still live (and even when its
	// owner cannot be probed).
	resH, err := t.tx.ExecContext(t.ctx, `UPDATE verification_runs SET status = 'error', finished_at = ?, summary = ?
		WHERE status = 'running' AND mode IN ('complete', 'proof', 'regression') AND heartbeat_every_ms > 0
		  AND heartbeat_at + 2 * heartbeat_every_ms <= ?`, ms(now), abandonedNoHeartbeat, ms(now))
	if err != nil {
		return 0, wrapInternal(err, "reap lost runs")
	}
	nH, _ := resH.RowsAffected()
	n += nH
	// Diagnostic runs whose attempt ended or expired while they were
	// recorded running: the process is gone; close them (no task failure).
	resD, err := t.tx.ExecContext(t.ctx, `UPDATE verification_runs SET status = 'error', finished_at = ?, summary = ?
		WHERE status = 'running' AND mode IN ('proof', 'regression') AND attempt_id IN (SELECT id FROM execution_attempts WHERE ended_at IS NOT NULL OR lease_expires_at <= ?)`, ms(now), runInterruptedAttempt, ms(now))
	if err != nil {
		return 0, wrapInternal(err, "reconcile diagnostic runs")
	}
	nD, _ := resD.RowsAffected()
	n += nD
	// An epic (group-mode) run whose verifier died is closed as an error, so
	// the epic reads as pending again and the next worker reruns it; it
	// must run before the jobs below are marked interrupted.
	res4, err := t.tx.ExecContext(t.ctx, `UPDATE verification_runs SET status = 'error', finished_at = ?, summary = ?
		WHERE status = 'running' AND mode = 'group' AND job_id IN (SELECT id FROM verification_jobs WHERE status = 'running' AND lease_expires_at <= ?)`, ms(now), runInterruptedEpic, ms(now))
	if err != nil {
		return 0, wrapInternal(err, "reconcile epic runs")
	}
	n4, _ := res4.RowsAffected()
	n += n4
	// 'interrupted' (not 'error'): a dead verifier is not a failed
	// promotion, so it does not count toward the job's retry backoff.
	res3, err := t.tx.ExecContext(t.ctx, `UPDATE verification_jobs SET status = 'interrupted', finished_at = ?, summary = 'verifier lease expired; job will be retried'
		WHERE status = 'running' AND lease_expires_at <= ?`, ms(now), ms(now))
	if err != nil {
		return 0, wrapInternal(err, "reconcile jobs")
	}
	n3, _ := res3.RowsAffected()
	// A verifier that died mid-run leaves two orphans: the run, closed above
	// as interrupted or abandoned, and its attempt, which nothing ends.
	// End that attempt too, with the same end reason ResetAttempts gives a
	// dead attempt (EndReleased — no reason exists for "the verifying
	// process died", and the worker is gone for good). A plain expired
	// claim keeps its first-class `interrupted` state: only an attempt
	// whose run reconciliation concluded dead is reaped, never one whose
	// lease is still live.
	resA, err := t.tx.ExecContext(t.ctx, `UPDATE execution_attempts SET ended_at = ?, end_reason = ?
		WHERE ended_at IS NULL AND lease_expires_at <= ?
		  AND EXISTS (SELECT 1 FROM verification_runs r WHERE r.attempt_id = execution_attempts.id AND r.status = 'error' AND (r.summary LIKE ? OR r.summary LIKE ?))`,
		ms(now), execution.EndReleased, ms(now), InterruptedPrefix+"%", AbandonedPrefix+"%")
	if err != nil {
		return 0, wrapInternal(err, "end attempts of dead verifiers")
	}
	nA, _ := resA.RowsAffected()
	return n + n3 + nA, nil
}

// abandonRunsOfGoneOwners closes running runs whose recorded owner process
// provably no longer exists. It returns how many it closed.
func (t *Tx) abandonRunsOfGoneOwners(now time.Time) (int64, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT id, owner_pid, owner_host, owner_start FROM verification_runs
		WHERE status = 'running' AND mode IN ('complete', 'proof', 'regression') AND owner_pid > 0`)
	if err != nil {
		return 0, wrapInternal(err, "list running runs")
	}
	defer discard.CloseReadOnly(rows)
	type owned struct {
		id    int64
		owner process.Owner
	}
	var gone []owned
	for rows.Next() {
		var o owned
		if err := rows.Scan(&o.id, &o.owner.PID, &o.owner.Host, &o.owner.Start); err != nil {
			return 0, wrapInternal(err, "scan running run")
		}
		if o.owner.Gone() {
			gone = append(gone, o)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, wrapInternal(err, "list running runs")
	}
	discard.CloseReadOnly(rows)
	var n int64
	for _, o := range gone {
		res, err := t.tx.ExecContext(t.ctx, `UPDATE verification_runs SET status = 'error', finished_at = ?, summary = ? WHERE id = ? AND status = 'running'`,
			ms(now), fmt.Sprintf(abandonedOwnerGone, o.owner.PID), o.id)
		if err != nil {
			return 0, wrapInternal(err, "abandon run of a gone owner")
		}
		c, _ := res.RowsAffected()
		n += c
	}
	return n, nil
}

// AbandonedRun is the newest run of an open task, closed because its
// verifying process was lost.
type AbandonedRun struct {
	RunID   int64
	TaskID  task.ID
	Summary string
}

// AbandonedRuns lists, oldest first, the open tasks of a project whose
// newest verification run was abandoned. A later run of the task supersedes
// the report.
func (t *Tx) AbandonedRuns(pid project.ID) ([]AbandonedRun, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT r.id, r.task_id, r.summary FROM verification_runs r JOIN tasks t ON t.id = r.task_id
		WHERE r.status = 'error' AND r.summary LIKE ? || '%'
		  AND r.id = (SELECT max(id) FROM verification_runs WHERE task_id = r.task_id)
		  AND t.completed_at IS NULL AND t.archived_at IS NULL
		  AND EXISTS (SELECT 1 FROM task_projects tp WHERE tp.task_id = t.id AND tp.project_id = ?)
		ORDER BY r.id`, AbandonedPrefix, pid)
	if err != nil {
		return nil, wrapInternal(err, "list abandoned runs")
	}
	defer discard.CloseReadOnly(rows)
	var out []AbandonedRun
	for rows.Next() {
		var a AbandonedRun
		if err := rows.Scan(&a.RunID, &a.TaskID, &a.Summary); err != nil {
			return nil, wrapInternal(err, "scan abandoned run")
		}
		out = append(out, a)
	}
	return out, wrapInternal(rows.Err(), "list abandoned runs")
}
