package sqlite

import (
	"time"

	"github.com/zachbornheimer/ai-task/internal/discard"
	"github.com/zachbornheimer/ai-task/internal/task"
)

// AppendCheckChange records one change to a task's checks.
func (t *Tx) AppendCheckChange(id task.ID, c task.CheckChange) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO check_history (task_id, changed_at, field, old_spec, new_spec, actor, cwd) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, ms(c.ChangedAt), c.Field, c.OldSpec, c.NewSpec, c.Actor, c.Cwd)
	return wrapInternal(err, "record check change")
}

// CheckChanges lists a task's recorded check changes made at or after since,
// oldest first. A zero since lists them all.
func (t *Tx) CheckChanges(id task.ID, since time.Time) ([]task.CheckChange, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT changed_at, field, old_spec, new_spec, actor, cwd FROM check_history WHERE task_id = ? AND changed_at >= ? ORDER BY id`, id, ms(since))
	if err != nil {
		return nil, wrapInternal(err, "list check changes")
	}
	defer discard.CloseReadOnly(rows)
	out := []task.CheckChange{}
	for rows.Next() {
		var c task.CheckChange
		var at int64
		if err := rows.Scan(&at, &c.Field, &c.OldSpec, &c.NewSpec, &c.Actor, &c.Cwd); err != nil {
			return nil, wrapInternal(err, "scan check change")
		}
		c.ChangedAt = fromMS(at)
		out = append(out, c)
	}
	return out, wrapInternal(rows.Err(), "read check changes")
}

// CheckChangesFor lists the recorded check changes of many tasks in one
// query per chunk: for every id, the same rows CheckChanges(id,
// time.Time{}) returns, oldest first. The result has an entry for every id
// asked for.
func (t *Tx) CheckChangesFor(ids []task.ID) (map[task.ID][]task.CheckChange, error) {
	out := make(map[task.ID][]task.CheckChange, len(ids))
	for _, id := range ids {
		out[id] = []task.CheckChange{}
	}
	for _, chunk := range chunkIDs(uniqueIDs(ids)) {
		rows, err := t.tx.QueryContext(t.ctx, `SELECT task_id, changed_at, field, old_spec, new_spec, actor, cwd FROM check_history
			WHERE task_id IN (`+placeholders(len(chunk))+`) AND changed_at >= ? ORDER BY task_id, id`, append(idArgs(chunk), ms(time.Time{}))...)
		if err != nil {
			return nil, wrapInternal(err, "list check changes")
		}
		for rows.Next() {
			var id task.ID
			var c task.CheckChange
			var at int64
			if err := rows.Scan(&id, &at, &c.Field, &c.OldSpec, &c.NewSpec, &c.Actor, &c.Cwd); err != nil {
				discard.CloseReadOnly(rows)
				return nil, wrapInternal(err, "scan check change")
			}
			c.ChangedAt = fromMS(at)
			out[id] = append(out[id], c)
		}
		if err := rows.Err(); err != nil {
			discard.CloseReadOnly(rows)
			return nil, wrapInternal(err, "read check changes")
		}
		discard.CloseReadOnly(rows)
	}
	return out, nil
}
