package sqlite

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/zachbornheimer/ai-task/internal/discard"
	"github.com/zachbornheimer/ai-task/internal/execution"
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/task"
	"github.com/zachbornheimer/ai-task/internal/verification"
)

// StatusRecord is the narrow projection of a task from which its derived
// status and its listing membership follow: identity, the policy facts the
// derivation reads, completion and archive stamps, and the attempt and
// submission facts. Contract prose, policy text, and presentation columns
// stay behind; a listing loads the full Record only for the rows it shows,
// and a summary never needs them. Record widens it to the Record shape the
// status and listing rules already read, so those rules have one owner.
type StatusRecord struct {
	Task                 task.Task
	UnmetRequires        int
	Attempt              *execution.Attempt
	Submission           *Submission
	CompletedAt          *time.Time
	CompletedRevision    string
	Failures             int
	NextEligibleAt       time.Time
	LastFailureAttemptID int64
	LastError            string
	WorkspaceError       string
	// hasRequiredChecks and draftPolicy are the only policy facts status
	// derivation reads, computed in SQL from the stored policy.
	hasRequiredChecks bool
	draftPolicy       bool
}

// Record widens the narrow row to the Record the listing and summary rules
// read. Only the fields status derivation guarantees are filled; Task's
// Verification carries just enough policy shape for IsDraft (tasks) and
// HasRequired(task checks) (groups) to answer as the stored policy would.
func (s StatusRecord) Record() Record {
	t := s.Task
	t.Verification = verification.Policy{}
	switch {
	case t.Kind == task.KindTask && !s.draftPolicy:
		t.Verification.TaskChecks = []verification.CheckSpec{{ID: "required", Required: true}}
	case t.Kind != task.KindTask && s.hasRequiredChecks:
		t.Verification.TaskChecks = []verification.CheckSpec{{ID: "required", Required: true}}
	}
	return Record{
		Task:                 t,
		UnmetRequires:        s.UnmetRequires,
		Attempt:              s.Attempt,
		Submission:           s.Submission,
		CompletedAt:          s.CompletedAt,
		CompletedRevision:    s.CompletedRevision,
		Failures:             s.Failures,
		NextEligibleAt:       s.NextEligibleAt,
		LastFailureAttemptID: s.LastFailureAttemptID,
		LastError:            s.LastError,
		WorkspaceError:       s.WorkspaceError,
	}
}

func scanStatusRecord(sc interface{ Scan(...any) error }) (StatusRecord, error) {
	var s StatusRecord
	var key, parent, endReason sql.NullString
	var archived, completed, nextEligible sql.NullInt64
	var failures, unmet, created int64
	var aID, aLeaseExpires, aEnded sql.NullInt64
	var sID, sAttempt, vrID sql.NullInt64
	var vrStatus, completedRev sql.NullString
	var hasRequired, draft int64
	err := sc.Scan(&s.Task.ID, &s.Task.ProjectID, &s.Task.Kind, &key, &parent, &s.Task.Description,
		&archived, &completed, &failures, &nextEligible, &unmet,
		&aID, &aLeaseExpires, &aEnded, &endReason,
		&sID, &sAttempt, &vrID, &vrStatus,
		&s.LastFailureAttemptID, &s.LastError, &s.WorkspaceError, &completedRev, &created,
		&hasRequired, &draft)
	if err != nil {
		return s, err
	}
	s.Task.Key, s.Task.ParentID = key.String, task.ID(parent.String)
	s.Task.ArchivedAt = nullMS(archived)
	s.Task.CreatedAt = fromMS(created)
	s.CompletedAt = nullMS(completed)
	s.CompletedRevision = completedRev.String
	s.Failures = int(failures)
	s.UnmetRequires = int(unmet)
	if nextEligible.Int64 > 0 {
		s.NextEligibleAt = fromMS(nextEligible.Int64)
	}
	if aID.Valid {
		s.Attempt = &execution.Attempt{
			ID: aID.Int64, TaskID: s.Task.ID,
			LeaseExpiresAt: fromMS(aLeaseExpires.Int64),
			EndedAt:        nullMS(aEnded),
			EndReason:      execution.EndReason(endReason.String),
		}
	}
	if sID.Valid {
		sub := &Submission{ID: sID.Int64, TaskID: s.Task.ID, AttemptID: sAttempt.Int64}
		if vrID.Valid {
			sub.Run = &Run{ID: vrID.Int64, TaskID: s.Task.ID, SubmissionID: sID.Int64, Status: RunStatus(vrStatus.String)}
		}
		s.Submission = sub
	}
	s.hasRequiredChecks = hasRequired != 0
	s.draftPolicy = draft != 0
	return s, nil
}

// ListStatusRecords returns the narrow status rows of a project in creation
// order, under the same project and state scope as ListRecords.
func (t *Tx) ListStatusRecords(pid project.ID, scope ListScope, now time.Time, maxAttempts int) ([]StatusRecord, error) {
	where, args := t.scopeWhere(pid, scope, now, maxAttempts, true)
	return t.queryStatus(t.statusSelect()+where+` ORDER BY t.created_at, t.id`, args...)
}

// ListTaskPage returns the task records a listing shows and how many
// finished tasks its history bound left out. scope narrows the rows at the
// SQL level (groups are not returned; a listing reads them with
// GroupRecords). limit bounds finished work: for ScopeLive it bounds the
// live completed tasks while every live open task stays, and for
// ScopeComplete and ScopeArchived it bounds the matching set itself; a
// negative limit lifts the bound. The page is the same set the history
// bound keeps: the newest finished rows by their completion (or archival)
// stamp, ties in creation order, returned in creation order.
func (t *Tx) ListTaskPage(pid project.ID, scope ListScope, limit int, now time.Time, maxAttempts int) ([]Record, int, error) {
	where, args := t.scopeWhere(pid, scope, now, maxAttempts, true)
	where += ` AND t.kind = 'task'`
	var hist, stamp string
	switch scope {
	case ScopeLive, ScopeComplete:
		hist, stamp = `h.kind = 'task' AND h.archived_at IS NULL AND h.completed_at IS NOT NULL`, `h.completed_at`
	case ScopeArchived:
		hist, stamp = `h.kind = 'task' AND h.archived_at IS NOT NULL`, `h.archived_at`
	}
	omitted := 0
	if hist != "" && limit >= 0 {
		projCond, projArgs := projectCond("h", pid, true)
		countWhere := hist
		if projCond != "" {
			countWhere = projCond + ` AND ` + hist
		}
		var n int
		if err := t.tx.QueryRowContext(t.ctx, `SELECT count(*) FROM tasks h WHERE `+countWhere, projArgs...).Scan(&n); err != nil {
			return nil, 0, wrapInternal(err, "count finished tasks")
		}
		if n > limit {
			omitted = n - limit
			subWhere := hist
			subArgs := append([]any{}, projArgs...)
			if projCond != "" {
				subWhere = projCond + ` AND ` + hist
			}
			sub := `SELECT h.id FROM tasks h WHERE ` + subWhere + ` ORDER BY ` + stamp + ` DESC, h.created_at, h.id LIMIT ?`
			subArgs = append(subArgs, limit)
			if scope == ScopeLive {
				where += ` AND (t.completed_at IS NULL OR t.id IN (` + sub + `))`
			} else {
				where += ` AND t.id IN (` + sub + `)`
			}
			args = append(args, subArgs...)
		}
	}
	records, err := t.queryRecords(t.recordSelect()+where+` ORDER BY t.created_at, t.id`, args...)
	if err != nil {
		return nil, 0, err
	}
	return records, omitted, nil
}

// GroupRecords returns the full records of a listing's groups: the archived
// ones or the live ones, in creation order. Groups are few compared with
// tasks and a listing builds their progress and own verification, so they
// are loaded whole.
func (t *Tx) GroupRecords(pid project.ID, archived bool) ([]Record, error) {
	cond, args := projectCond("t", pid, true)
	where := ` WHERE `
	if cond != "" {
		where += cond + ` AND `
	}
	if archived {
		where += `t.archived_at IS NOT NULL`
	} else {
		where += `t.archived_at IS NULL`
	}
	where += ` AND t.kind = 'group'`
	return t.queryRecords(t.recordSelect()+where+` ORDER BY t.created_at, t.id`, args...)
}

// GroupCandidates returns the full records of the live incomplete groups of
// a project that carry a required task check, in creation order: the only
// groups group verification can run. A running group is verified under its
// own checks, so these rows carry the whole record.
func (t *Tx) GroupCandidates(pid project.ID) ([]Record, error) {
	cond, args := projectCond("t", pid, true)
	conds := []string{}
	if cond != "" {
		conds = append(conds, cond)
	}
	conds = append(conds, `t.kind = 'group'`, `t.archived_at IS NULL`, `t.completed_at IS NULL`, t.taskChecksRequired())
	return t.queryRecords(t.recordSelect()+` WHERE `+strings.Join(conds, " AND ")+` ORDER BY t.created_at, t.id`, args...)
}

// StatusRecordsByIDs returns the narrow rows of the given tasks, in creation
// order: the facts a listing needs to show a related task it did not list
// itself, such as the prerequisite of a blocked task.
func (t *Tx) StatusRecordsByIDs(ids []task.ID) ([]StatusRecord, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	payload, err := json.Marshal(ids)
	if err != nil {
		return nil, wrapInternal(err, "encode task ids")
	}
	q := t.statusSelect() + ` WHERE t.id ` + t.idSet() + ` ORDER BY t.created_at, t.id`
	return t.queryStatus(q, string(payload))
}

// OpenTaskSiblings returns the narrow rows of a project's live open tasks
// other than exclude, in ID order, at most limit (limit <= 0 means all):
// exactly the siblings a task context lists before its own bound.
func (t *Tx) OpenTaskSiblings(pid project.ID, exclude task.ID, limit int) ([]StatusRecord, error) {
	cond, args := projectCond("t", pid, true)
	conds := []string{}
	if cond != "" {
		conds = append(conds, cond)
	}
	conds = append(conds, `t.kind = 'task'`, `t.archived_at IS NULL`, `t.completed_at IS NULL`, `t.id <> ?`)
	args = append(args, exclude)
	q := t.statusSelect() + ` WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY ` + t.idOrder()
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	return t.queryStatus(q, args...)
}

func (t *Tx) queryStatus(q string, args ...any) ([]StatusRecord, error) {
	rows, err := t.tx.QueryContext(t.ctx, q, args...)
	if err != nil {
		return nil, wrapInternal(err, "list task status")
	}
	defer discard.CloseReadOnly(rows)
	var out []StatusRecord
	for rows.Next() {
		s, err := scanStatusRecord(rows)
		if err != nil {
			return nil, wrapInternal(err, "scan task status")
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
