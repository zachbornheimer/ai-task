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
	// blankPolicyExpr treats the schema's '' default as no policy at all:
	// verification.Parse reads the empty string as an empty Policy, while
	// both engines' JSON functions reject it as malformed.
	blankPolicyExpr = `NULLIF(t.policy_json, '')`
	// pgPolicyExpr parses the stored policy as PostgreSQL json, not jsonb:
	// jsonb cannot hold a string containing NUL, so a policy with a
	// \u0000 escape (a check command containing a NUL byte, for example)
	// fails the cast with SQLSTATE 22P05. The structural predicates only
	// read key presence and the required flag, so replacing the escape with
	// a valid non-NUL escape before parsing preserves their answers for
	// already-stored rows.
	pgPolicyExpr = `replace(` + blankPolicyExpr + `, '\u0000', '\uFFFD')::json`
	// requiredTaskCheckExpr matches a policy whose task_checks list holds at
	// least one required check. A check with no required field is required,
	// as CheckSpec.UnmarshalJSON reads it; only an explicit false is
	// optional. A missing, null, or non-array task_checks has none. The
	// CASE guard keeps json_each / jsonb_array_elements away from a NULL,
	// blank, or non-array value.
	requiredTaskCheckExpr   = `CASE WHEN json_type(` + blankPolicyExpr + `, '$.task_checks') = 'array' THEN EXISTS (SELECT 1 FROM json_each(` + blankPolicyExpr + `, '$.task_checks') WHERE COALESCE(json_extract(value, '$.required'), 1) <> 0) ELSE 0 END`
	pgRequiredTaskCheckExpr = `CASE WHEN json_typeof(` + pgPolicyExpr + ` -> 'task_checks') = 'array' THEN EXISTS (SELECT 1 FROM json_array_elements(` + pgPolicyExpr + ` -> 'task_checks') WHERE COALESCE(value ->> 'required', 'true') NOT IN ('false', '0')) ELSE false END`
	// proofWithoutRegressionExpr matches a policy that declared a proof spec
	// without its regression proof. Go reads a JSON null into a nil pointer,
	// the same as an absent key, so both absence and null count as no proof.
	// pgPolicyExpr is PostgreSQL json, whose type predicate is json_typeof:
	// the jsonb key-existence operator ? would be rewritten into a bind
	// parameter, and a minimal policy's flags must survive any policy text.
	proofWithoutRegressionExpr   = `CASE WHEN ` + blankPolicyExpr + ` IS NULL THEN 0 ELSE (COALESCE(json_type(` + blankPolicyExpr + `, '$.proof'), 'null') <> 'null' AND COALESCE(json_type(` + blankPolicyExpr + `, '$.regression_proof'), 'null') = 'null') END`
	pgProofWithoutRegressionExpr = `CASE WHEN ` + pgPolicyExpr + ` IS NULL THEN false ELSE (COALESCE(json_typeof(` + pgPolicyExpr + ` -> 'proof'), 'null') <> 'null' AND COALESCE(json_typeof(` + pgPolicyExpr + ` -> 'regression_proof'), 'null') = 'null') END`
	// draftPolicyExpr computes verification.Policy.IsDraft() for a task, so a
	// listing or summary can derive draft status without transferring the
	// policy text.
	draftPolicyExpr   = `CASE WHEN t.kind = 'task' AND (NOT (` + requiredTaskCheckExpr + `) OR ` + proofWithoutRegressionExpr + `) THEN 1 ELSE 0 END`
	pgDraftPolicyExpr = `CASE WHEN t.kind = 'task' AND (NOT (` + pgRequiredTaskCheckExpr + `) OR ` + pgProofWithoutRegressionExpr + `) THEN 1 ELSE 0 END`
)

// claimableWhereTemplate is claimableWhere with placeholders for the two
// engine-specific JSON fragments. The attempt limit comes from the task's
// home project, not from the listing or claiming project: a board-wide
// listing and a global claim pass the default limit, while a task reached
// through a member project still obeys its home project's limit. The bound
// parameter is the fallback only when the home project row is absent.
const claimableWhereTemplate = `
  AND t.archived_at IS NULL AND t.completed_at IS NULL AND t.kind = 'task'
  AND NOT EXISTS (SELECT 1 FROM task_dependencies d JOIN tasks r ON r.id = d.requires_id
                  WHERE d.task_id = t.id AND r.completed_at IS NULL)
  AND (a.id IS NULL OR a.ended_at IS NOT NULL OR a.lease_expires_at <= ?)
  AND (s.id IS NULL OR vr.status IN ('failed', 'error'))
  AND t.next_eligible_at <= ?
  AND (COALESCE((SELECT hp.max_attempts FROM projects hp WHERE hp.id = t.project_id), ?) = 0
       OR t.failures < COALESCE((SELECT hp.max_attempts FROM projects hp WHERE hp.id = t.project_id), ?))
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
