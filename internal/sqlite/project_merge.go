package sqlite

import (
	"strconv"

	"github.com/zachbornheimer/ai-task/internal/discard"
	"github.com/zachbornheimer/ai-task/internal/project"
)

// One merge of duplicate rootless projects re-points every row that
// references the absorbed project to the keeper, then deletes the
// absorbed row. This file owns that SQL; which project wins is the
// engine's decision (see app.DedupeProjects).

// ProjectRefs counts the rows referencing one project, per table, before
// a merge moves them.
type ProjectRefs struct {
	Tasks              int
	Memberships        int
	PlanChanges        int
	VerificationJobs   int
	IntegrationRecords int
	IntegrationIntents int
}

// projectRefTables names every project_id holder a merge must move, with
// the column it references the project by. plan_changes carries the
// project in its primary key (project_id, idempotency_key), so a merge
// can collide there like it can on task keys.
var projectRefTables = []struct{ table, column string }{
	{"tasks", "project_id"},
	{"task_projects", "project_id"},
	{"plan_changes", "project_id"},
	{"verification_jobs", "project_id"},
	{"integration_records", "project_id"},
	{"integration_intents", "project_id"},
}

// ProjectRefs counts the rows of every project_id holder referencing id.
func (t *Tx) ProjectRefs(id project.ID) (ProjectRefs, error) {
	count := func(table, column string) (int, error) {
		var n int
		err := t.tx.QueryRowContext(t.ctx, `SELECT count(*) FROM `+table+` WHERE `+column+` = ?`, id).Scan(&n)
		return n, wrapInternal(err, "count "+table)
	}
	var refs ProjectRefs
	for _, ref := range projectRefTables {
		n, err := count(ref.table, ref.column)
		if err != nil {
			return refs, err
		}
		switch ref.table {
		case "tasks":
			refs.Tasks = n
		case "task_projects":
			refs.Memberships = n
		case "plan_changes":
			refs.PlanChanges = n
		case "verification_jobs":
			refs.VerificationJobs = n
		case "integration_records":
			refs.IntegrationRecords = n
		case "integration_intents":
			refs.IntegrationIntents = n
		}
	}
	return refs, nil
}

// ProjectMergePlan classifies every row referencing an absorbed project
// for its merge into keeper. The plan is computed from the same
// transaction that applies it, so it can never describe state another
// writer changed in between.
type ProjectMergePlan struct {
	Refs ProjectRefs
	// RepointMemberships are the (task, position) membership rows that
	// become the keeper's.
	RepointMemberships [][2]string
	// DroppedMemberships are the membership rows deleted instead of
	// re-pointed: the task is already the keeper's member, or another
	// project holds the same (task, position) slot, which the
	// UNIQUE(task_id, position) constraint would reject.
	DroppedMemberships [][2]string
	// CollidingTaskKeys are task keys of the absorbed project that the
	// keeper already uses; moving both under one project would violate
	// the per-project task key uniqueness.
	CollidingTaskKeys []string
	// CollidingIdempotencyKeys are plan-change keys of the absorbed
	// project that the keeper already uses.
	CollidingIdempotencyKeys []string
}

// PlanProjectMerge classifies the rows referencing absorbed for a merge
// into keeper. It reads only; the same classification executed is
// ApplyProjectMerge.
func (t *Tx) PlanProjectMerge(absorbed, keeper project.ID) (ProjectMergePlan, error) {
	var plan ProjectMergePlan
	refs, err := t.ProjectRefs(absorbed)
	if err != nil {
		return plan, err
	}
	plan.Refs = refs

	// Memberships: one disposition per row of the absorbed project.
	memberships, err := t.absorbedMemberships(absorbed)
	if err != nil {
		return plan, err
	}
	for _, m := range memberships {
		member, err := t.taskMemberOf(m.taskID, keeper)
		if err != nil {
			return plan, err
		}
		slotTaken := false
		if !member {
			slotTaken, err = t.membershipSlotTaken(m.taskID, m.position, absorbed)
			if err != nil {
				return plan, err
			}
		}
		row := [2]string{m.taskID, strconv.FormatInt(m.position, 10)}
		if member || slotTaken {
			plan.DroppedMemberships = append(plan.DroppedMemberships, row)
		} else {
			plan.RepointMemberships = append(plan.RepointMemberships, row)
		}
	}

	// Task keys: a task moving home must keep its key unique per project.
	// Plan-change idempotency keys carry the project in their primary key
	// and collide the same way.
	if plan.CollidingTaskKeys, err = t.collidingKeys(`SELECT key FROM tasks WHERE project_id = ? AND key IS NOT NULL AND key IN (SELECT key FROM tasks WHERE project_id = ? AND key IS NOT NULL)`, absorbed, keeper); err != nil {
		return plan, err
	}
	plan.CollidingIdempotencyKeys, err = t.collidingKeys(`SELECT idempotency_key FROM plan_changes WHERE project_id = ? AND idempotency_key IN (SELECT idempotency_key FROM plan_changes WHERE project_id = ?)`, absorbed, keeper)
	return plan, err
}

// membership is one task_projects row of the absorbed project.
type membership struct {
	taskID   string
	position int64
}

// absorbedMemberships lists the absorbed project's memberships in a
// stable order.
func (t *Tx) absorbedMemberships(absorbed project.ID) ([]membership, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT task_id, position FROM task_projects WHERE project_id = ? ORDER BY task_id, position`, absorbed)
	if err != nil {
		return nil, wrapInternal(err, "list memberships")
	}
	defer discard.CloseReadOnly(rows)
	var out []membership
	for rows.Next() {
		var m membership
		if err := rows.Scan(&m.taskID, &m.position); err != nil {
			return nil, wrapInternal(err, "scan membership")
		}
		out = append(out, m)
	}
	return out, wrapInternal(rows.Err(), "list memberships")
}

// collidingKeys reads the keys one query's rows hold, in row order.
// Both callers pass a query naming the absorbed project first and the
// keeper second.
func (t *Tx) collidingKeys(query string, absorbed, keeper project.ID) ([]string, error) {
	rows, err := t.tx.QueryContext(t.ctx, query, absorbed, keeper)
	if err != nil {
		return nil, wrapInternal(err, "list colliding keys")
	}
	defer discard.CloseReadOnly(rows)
	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, wrapInternal(err, "scan colliding key")
		}
		out = append(out, key)
	}
	return out, wrapInternal(rows.Err(), "list colliding keys")
}

// taskMemberOf reports whether task is already a member of project.
func (t *Tx) taskMemberOf(taskID string, pid project.ID) (bool, error) {
	var n int
	err := t.tx.QueryRowContext(t.ctx, `SELECT count(*) FROM task_projects WHERE task_id = ? AND project_id = ?`, taskID, pid).Scan(&n)
	return n > 0, wrapInternal(err, "read membership")
}

// membershipSlotTaken reports whether any project other than the
// absorbed one holds task's position slot, which UNIQUE(task_id,
// position) reserves across projects: the absorbed project's own rows
// are the ones moving, so they cannot block themselves.
func (t *Tx) membershipSlotTaken(taskID string, position int64, absorbed project.ID) (bool, error) {
	var n int
	err := t.tx.QueryRowContext(t.ctx, `SELECT count(*) FROM task_projects WHERE task_id = ? AND position = ? AND project_id <> ?`, taskID, position, absorbed).Scan(&n)
	return n > 0, wrapInternal(err, "read membership slot")
}

// ApplyProjectMerge executes one planned merge: every reference to the
// absorbed project becomes the keeper's, the memberships the plan drops
// are deleted, and the absorbed project row goes away. It must run in
// the same transaction PlanProjectMerge read.
func (t *Tx) ApplyProjectMerge(absorbed, keeper project.ID, plan ProjectMergePlan) error {
	// Single-table re-points: these hold no per-project uniqueness, so
	// one statement moves them all. task_projects is not among them: its
	// (task_id, project_id) primary key and UNIQUE(task_id, position)
	// make the row dispositions matter.
	for _, table := range []string{"tasks", "plan_changes", "verification_jobs", "integration_records", "integration_intents"} {
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE `+table+` SET project_id = ? WHERE project_id = ?`, keeper, absorbed); err != nil {
			return wrapInternal(err, "re-point "+table)
		}
	}
	for _, row := range plan.RepointMemberships {
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE task_projects SET project_id = ? WHERE task_id = ? AND project_id = ?`, keeper, row[0], absorbed); err != nil {
			return wrapInternal(err, "re-point membership")
		}
	}
	for _, row := range plan.DroppedMemberships {
		if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM task_projects WHERE task_id = ? AND project_id = ?`, row[0], absorbed); err != nil {
			return wrapInternal(err, "drop membership")
		}
	}
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM projects WHERE id = ?`, absorbed); err != nil {
		return wrapInternal(err, "delete absorbed project")
	}
	return nil
}

// SetProjectNameKey stores the name comparison key of one project. Rows
// written before migration 0026 keep ” until this backfills them, so
// the rootless-name uniqueness covers them too.
func (t *Tx) SetProjectNameKey(id project.ID, key string) error {
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE projects SET name_key = ? WHERE id = ?`, key, id); err != nil {
		return wrapInternal(err, "store name key")
	}
	return nil
}

// RootlessProjectsWithoutNameKey lists the rootless projects whose
// stored name key is empty: rows written before migration 0026 (their
// writers did not compute a key yet) are the backfill a dedupe finishes
// with, so the rootless-name uniqueness covers them too. Every writer
// since the migration stores the key, so an empty key is exactly a
// pre-migration row. The read model carries no name_key; this is the one
// query that reads it.
func (t *Tx) RootlessProjectsWithoutNameKey() ([]project.Project, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT `+projectColumns+` FROM projects WHERE root_path IS NULL AND name_key = ''`)
	if err != nil {
		return nil, wrapInternal(err, "list rootless projects without name key")
	}
	defer discard.CloseReadOnly(rows)
	var out []project.Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, wrapInternal(err, "scan project")
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
