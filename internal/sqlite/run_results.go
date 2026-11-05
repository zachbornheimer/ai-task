package sqlite

import (
	"database/sql"
	"encoding/json"
	"time"

	"github.com/zachbornheimer/ai-task/internal/discard"
	"github.com/zachbornheimer/ai-task/internal/proof"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

const runResultColumns = `check_type, preset, subject, options_json, started_at, elapsed_ms, budget_ms, timed_out, return_code, passed, output, sandboxed`

// InsertRunResult records the RunResult of the check that produced evidence
// evidenceID. Task and attempt come from the verification run.
func (t *Tx) InsertRunResult(runID, evidenceID int64, r proof.RunResult) error {
	opts, err := json.Marshal(r.Options)
	if err != nil {
		return wrapInternal(err, "encode run result options")
	}
	var code any
	if r.ReturnCode != nil {
		code = *r.ReturnCode
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO run_results
		(task_id, attempt_id, run_id, evidence_id, `+runResultColumns+`)
		SELECT task_id, attempt_id, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ? FROM verification_runs WHERE id = ?`,
		runID, evidenceID, r.CheckType, r.Preset, r.Subject, string(opts), ms(r.StartedAt), r.ElapsedMS, budgetColumn(r), r.TimedOut, code, r.Passed, r.Output, r.Sandboxed, runID)
	return wrapInternal(err, "insert run result")
}

// budgetColumn stores a run's budget; budget_ms is NOT NULL, so a run with
// no budget (eternal) is stored as 0, which no budgeted run ever has.
func budgetColumn(r proof.RunResult) int64 {
	if r.BudgetMS == nil {
		return 0
	}
	return *r.BudgetMS
}

func scanRunResult(sc interface{ Scan(...any) error }) (proof.RunResult, error) {
	var r proof.RunResult
	var opts string
	var started, budget int64
	var code sql.NullInt64
	if err := sc.Scan(&r.CheckType, &r.Preset, &r.Subject, &opts, &started, &r.ElapsedMS, &budget, &r.TimedOut, &code, &r.Passed, &r.Output, &r.Sandboxed); err != nil {
		return r, err
	}
	r.StartedAt = fromMS(started)
	if budget > 0 {
		r.BudgetMS = &budget
	}
	if err := json.Unmarshal([]byte(opts), &r.Options); err != nil || r.Options == nil {
		r.Options = map[string]string{}
	}
	if code.Valid {
		c := int(code.Int64)
		r.ReturnCode = &c
	}
	return r, nil
}

// RunResultsForTask lists every RunResult of a task, oldest first.
func (t *Tx) RunResultsForTask(id string) ([]proof.RunResult, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT `+runResultColumns+` FROM run_results WHERE task_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, wrapInternal(err, "list run results")
	}
	defer discard.CloseReadOnly(rows)
	out := []proof.RunResult{}
	for rows.Next() {
		r, err := scanRunResult(rows)
		if err != nil {
			return nil, wrapInternal(err, "scan run result")
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// attachRunResults sets Run on each evidence row that has a RunResult.
func (t *Tx) attachRunResults(runID int64, ev []verification.Evidence) error {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT evidence_id, `+runResultColumns+` FROM run_results WHERE run_id = ?`, runID)
	if err != nil {
		return wrapInternal(err, "list run results for run")
	}
	defer discard.CloseReadOnly(rows)
	byEvidence := map[int64]proof.RunResult{}
	for rows.Next() {
		var eid int64
		// evidence_id leads the row; scanRunResult takes the rest.
		r, err := scanRunResult(prefixed{rows, &eid})
		if err != nil {
			return wrapInternal(err, "scan run result for run")
		}
		byEvidence[eid] = r
	}
	for i := range ev {
		if r, ok := byEvidence[ev[i].ID]; ok {
			ev[i].Run = &r
		}
	}
	return rows.Err()
}

// prefixed scans one leading column before delegating the rest.
type prefixed struct {
	rows interface{ Scan(...any) error }
	head any
}

func (p prefixed) Scan(dest ...any) error { return p.rows.Scan(append([]any{p.head}, dest...)...) }

// FinishRunsOfOwner closes as errors, with the given summary, every running
// run the named process owns (owner_pid = pid, owner_host = host), and
// returns their ids, oldest first. It is the store half of a SIGTERM/SIGHUP
// trap: the verifying process closes its own runs before it dies, so no
// run is left `running` until a later command reaps it.
func (t *Tx) FinishRunsOfOwner(pid int, host, summary string, now time.Time) ([]int64, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT id FROM verification_runs WHERE status = 'running' AND owner_pid = ? AND owner_host = ? ORDER BY id`, pid, host)
	if err != nil {
		return nil, wrapInternal(err, "select runs of owner")
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			discard.CloseReadOnly(rows)
			return nil, wrapInternal(err, "scan run of owner")
		}
		ids = append(ids, id)
	}
	discard.CloseReadOnly(rows)
	if rows.Err() != nil {
		return nil, wrapInternal(rows.Err(), "select runs of owner")
	}
	// Each close is guarded: a run that concluded between the select and
	// here keeps its verdict, and only the runs this call closed are
	// reported.
	var ended []int64
	for _, id := range ids {
		closed, err := t.CloseRunIfRunning(id, RunError, summary, now)
		if err != nil {
			return nil, err
		}
		if closed {
			ended = append(ended, id)
		}
	}
	return ended, nil
}

// ReassertInterruptedRun re-asserts the reason an interrupted run was
// closed with, after the run's own error path has landed: a run stopped
// mid-snapshot records a collateral context error instead of the
// interruption. A run that concluded on its own (passed, failed) or that a
// deliberate closer already closed (canceled, interrupted, abandoned) is
// left exactly as it is: the closer's summary is final.
func (t *Tx) ReassertInterruptedRun(runID int64, summary string, now time.Time) error {
	const reassert = `UPDATE verification_runs SET status = 'error', summary = ?, finished_at = ?
		WHERE id = ? AND (status = 'running'
		  OR (status = 'error' AND summary <> ? AND summary NOT LIKE ? AND summary NOT LIKE ? AND summary NOT LIKE ?))`
	if _, err := t.tx.ExecContext(t.ctx, reassert, ms(now), ms(now), runID, summary,
		CanceledPrefix+"%", InterruptedPrefix+"%", AbandonedPrefix+"%"); err != nil {
		return wrapInternal(err, "reassert interrupted run")
	}
	return nil
}
