package sqlite

import "strings"

// SQLite-only SQL fragments that name engine functions, with the
// PostgreSQL equivalent of each beside it. A query built from one of these
// stays byte-identical on SQLite; the PostgreSQL statement that must
// return the same facts uses the engine's own functions. This file owns
// every such fragment so no other file branches on the engine.

// recordSelectTemplate is recordSelect with a placeholder where the
// ordered-projects expression goes: it is the one column whose aggregate
// function differs by engine.
const recordSelectTemplate = `
SELECT t.id, t.project_id, t.kind, t.key, t.parent_id, t.description, t.outcome, t.constraints_json, t.policy_json,
       t.contract_rev, t.archived_at, t.archive_reason, t.failures, t.next_eligible_at,
       t.completed_at, t.created_at, t.updated_at,
       (SELECT count(*) FROM task_dependencies d JOIN tasks r ON r.id = d.requires_id
         WHERE d.task_id = t.id AND r.completed_at IS NULL) AS unmet,
       a.id, a.seq, a.started_at, a.lease_expires_at, a.ended_at, a.end_reason, a.workspace_path, a.workspace_branch, a.lease_ms,
       s.id, s.attempt_id, sa.seq, s.revision, s.submitted_at,
       vr.id, vr.attempt_id, vr.job_id, vr.mode, vr.status, vr.revision, vr.policy_json, vr.policy_digest, vr.environment, vr.created_at, vr.started_at, vr.finished_at, vr.summary,
       (SELECT revision FROM submissions WHERE id = t.completed_submission_id),
       t.completed_submission_id, t.last_failure_attempt_id, t.last_error, t.workspace_error,
       t.creator, t.created_cwd,
{PROJECTS}
FROM tasks t
LEFT JOIN execution_attempts a ON a.task_id = t.id AND a.seq = t.current_attempt_seq
LEFT JOIN submissions s ON s.id = t.latest_submission_id
LEFT JOIN execution_attempts sa ON sa.id = s.attempt_id
LEFT JOIN verification_runs vr ON vr.id = (
    SELECT id FROM verification_runs WHERE submission_id = s.id ORDER BY id DESC LIMIT 1)
`

// statusSelectTemplate is the narrow read of a task: identity, the policy
// facts status derivation reads, completion and archive stamps, and the
// attempt and submission facts. The contract text, outcome and evidence
// columns of recordSelect stay behind. Placeholders carry the two
// engine-specific JSON computations.
const statusSelectTemplate = `
SELECT t.id, t.project_id, t.kind, t.key, t.parent_id, t.description,
       t.archived_at, t.completed_at, t.failures, t.next_eligible_at,
       (SELECT count(*) FROM task_dependencies d JOIN tasks r ON r.id = d.requires_id
         WHERE d.task_id = t.id AND r.completed_at IS NULL) AS unmet,
       a.id, a.lease_expires_at, a.ended_at, a.end_reason,
       s.id, s.attempt_id, vr.id, vr.status,
       t.last_failure_attempt_id, t.last_error, t.workspace_error,
       (SELECT revision FROM submissions WHERE id = t.completed_submission_id),
       t.created_at,
       {HAS_REQUIRED}, {DRAFT}
FROM tasks t
LEFT JOIN execution_attempts a ON a.task_id = t.id AND a.seq = t.current_attempt_seq
LEFT JOIN submissions s ON s.id = t.latest_submission_id
LEFT JOIN verification_runs vr ON vr.id = (
    SELECT id FROM verification_runs WHERE submission_id = s.id ORDER BY id DESC LIMIT 1)
`

const (
	// projectsExpr joins a task's ordered project ids with unit separators.
	projectsExpr   = `(SELECT group_concat(project_id, char(31)) FROM (SELECT project_id FROM task_projects WHERE task_id = t.id ORDER BY position))`
	pgProjectsExpr = `(SELECT string_agg(project_id, chr(31)) FROM (SELECT project_id FROM task_projects WHERE task_id = t.id ORDER BY position) p)`
	// requiredTaskCheckExpr matches a policy carrying at least one required
	// task check. The stored policy is canonical JSON in a TEXT column on
	// both engines.
	requiredTaskCheckExpr   = `EXISTS (SELECT 1 FROM json_each(t.policy_json, '$.task_checks') WHERE json_extract(value, '$.required') = 1)`
	pgRequiredTaskCheckExpr = `EXISTS (SELECT 1 FROM jsonb_array_elements(t.policy_json::jsonb -> 'task_checks') WHERE value ->> 'required' IN ('true', '1'))`
	// proofWithoutRegressionExpr matches a policy that declared a proof spec
	// without its regression proof. SQLite reports a JSON path's type as NULL
	// when the path is absent; PostgreSQL answers key presence with
	// jsonb_exists because its ? operator would be rewritten into a bind
	// parameter.
	proofWithoutRegressionExpr   = `(json_type(t.policy_json, '$.proof') IS NOT NULL AND json_type(t.policy_json, '$.regression_proof') IS NULL)`
	pgProofWithoutRegressionExpr = `(jsonb_exists(t.policy_json::jsonb, 'proof') AND NOT jsonb_exists(t.policy_json::jsonb, 'regression_proof'))`
	// draftPolicyExpr computes verification.Policy.IsDraft() for a task, so a
	// listing or summary can derive draft status without transferring the
	// policy text.
	draftPolicyExpr   = `CASE WHEN t.kind = 'task' AND (NOT (` + requiredTaskCheckExpr + `) OR ` + proofWithoutRegressionExpr + `) THEN 1 ELSE 0 END`
	pgDraftPolicyExpr = `CASE WHEN t.kind = 'task' AND (NOT (` + pgRequiredTaskCheckExpr + `) OR ` + pgProofWithoutRegressionExpr + `) THEN 1 ELSE 0 END`
)

// claimableWhereTemplate is claimableWhere with placeholders for the two
// engine-specific JSON fragments.
const claimableWhereTemplate = `
  AND t.archived_at IS NULL AND t.completed_at IS NULL AND t.kind = 'task'
  AND NOT EXISTS (SELECT 1 FROM task_dependencies d JOIN tasks r ON r.id = d.requires_id
                  WHERE d.task_id = t.id AND r.completed_at IS NULL)
  AND (a.id IS NULL OR a.ended_at IS NOT NULL OR a.lease_expires_at <= ?)
  AND (s.id IS NULL OR vr.status IN ('failed', 'error'))
  AND t.next_eligible_at <= ?
  AND (? = 0 OR t.failures < ?)
  AND {TASK_CHECKS}
  AND {PROOF}
  AND t.workspace_error = ''`

// recordSelect returns the record query for this transaction's engine: the
// one query shape used for every task read.
func (t *Tx) recordSelect() string {
	projects := projectsExpr
	if t.d.isPostgres() {
		projects = pgProjectsExpr
	}
	return strings.Replace(recordSelectTemplate, "{PROJECTS}", projects, 1)
}

// claimableWhere mirrors task.Status.Claimable in SQL, for this
// transaction's engine. It is a pre-filter: the application re-derives the
// status from the returned facts before claiming.
func (t *Tx) claimableWhere() string {
	taskChecks, proof := requiredTaskCheckExpr, "NOT "+proofWithoutRegressionExpr
	if t.d.isPostgres() {
		taskChecks, proof = pgRequiredTaskCheckExpr, "NOT "+pgProofWithoutRegressionExpr
	}
	return strings.NewReplacer("{TASK_CHECKS}", taskChecks, "{PROOF}", proof).Replace(claimableWhereTemplate)
}

// taskChecksRequired is the pre-filter for a policy that carries at least
// one required task check.
func (t *Tx) taskChecksRequired() string {
	if t.d.isPostgres() {
		return pgRequiredTaskCheckExpr
	}
	return requiredTaskCheckExpr
}

// statusSelect returns the narrow status query for this transaction's
// engine: statusSelectTemplate with the policy facts computed in SQL. Both
// facts cross the wire as 0/1 integers: PostgreSQL's EXISTS yields a
// boolean, which the Go scan of a status row reads as an integer.
func (t *Tx) statusSelect() string {
	hasRequired, draft := requiredTaskCheckExpr, draftPolicyExpr
	if t.d.isPostgres() {
		hasRequired, draft = pgRequiredTaskCheckExpr, pgDraftPolicyExpr
	}
	hasRequired = `CASE WHEN ` + hasRequired + ` THEN 1 ELSE 0 END`
	return strings.NewReplacer("{HAS_REQUIRED}", hasRequired, "{DRAFT}", draft).Replace(statusSelectTemplate)
}

// idSet is the predicate suffix for one bound JSON array of task ids:
// SQLite reads it with json_each, PostgreSQL with jsonb_array_elements_text.
// The caller supplies the single JSON-array argument.
func (t *Tx) idSet() string {
	if t.d.isPostgres() {
		return `IN (SELECT value FROM jsonb_array_elements_text(?::jsonb))`
	}
	return `IN (SELECT value FROM json_each(?))`
}

// idOrder is the task-id sort expression in byte order, matching Go's
// string comparison: SQLite's default collation already does; PostgreSQL's
// locale collation may not.
func (t *Tx) idOrder() string {
	if t.d.isPostgres() {
		return `t.id COLLATE "C"`
	}
	return `t.id`
}
