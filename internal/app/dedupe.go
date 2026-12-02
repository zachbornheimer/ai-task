package app

import (
	"context"
	"sort"
	"strings"

	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/project"
	"github.com/zachbornheimer/ai-task/internal/sqlite"
)

// ProjectDedupe is what one `atask project dedupe` run did (or, dry, would
// do): the duplicate rootless projects merged into one row each, and the
// stored name keys backfilled so the rootless-name uniqueness covers every
// row.
type ProjectDedupe struct {
	Merged             []MergedNameKey `json:"merged"`
	BackfilledNameKeys int             `json:"backfilled_name_keys"`
	DryRun             bool            `json:"dry_run"`
}

// MergedNameKey is one name key's duplicates merged into its keeper.
type MergedNameKey struct {
	NameKey  string            `json:"name_key"`
	Kept     project.ID        `json:"kept"`
	Absorbed []AbsorbedProject `json:"absorbed"`
}

// AbsorbedProject is one duplicate row merged away, with the references
// that moved to the keeper.
type AbsorbedProject struct {
	ID                 project.ID `json:"id"`
	Tasks              int        `json:"tasks"`
	Memberships        int        `json:"memberships"`
	DroppedMemberships int        `json:"dropped_memberships"`
	PlanChanges        int        `json:"plan_changes"`
	VerificationJobs   int        `json:"verification_jobs"`
	IntegrationRecords int        `json:"integration_records"`
	IntegrationIntents int        `json:"integration_intents"`
}

// DedupeProjects merges rootless projects that share a name key into one
// row each, re-pointing every task, membership, plan change, cohort job,
// and integration record to the kept project and deleting the extras.
// Repository projects are never merged: they are distinguished by their
// root path, and several may share a display name on purpose.
//
// The keeper of a group holds the most tasks; ties go to the earliest
// created project, then to the lowest id, so the choice is deterministic
// and reportable.
//
// The run refuses (INVALID_INPUT, before any write) when a merge would
// collide per-project keys: two tasks with the same key, or two plan
// changes with the same idempotency key, cannot live under one project.
// A dry run reports the same plan without writing; on a board with
// nothing to merge both answer an empty report and zero backfills.
func (e *Engine) DedupeProjects(ctx context.Context, dryRun bool) (ProjectDedupe, error) {
	report := ProjectDedupe{DryRun: dryRun}
	run := func(tx *sqlite.Tx) error {
		merges, err := planProjectMerges(tx)
		if err != nil {
			return err
		}
		backfill, err := nameKeyBackfill(tx, merges)
		if err != nil {
			return err
		}
		report.Merged = make([]MergedNameKey, len(merges))
		for i, m := range merges {
			report.Merged[i] = m.group
		}
		if dryRun {
			report.BackfilledNameKeys = len(backfill)
			return nil
		}
		for _, m := range merges {
			for i, dup := range m.absorbed {
				if err := tx.ApplyProjectMerge(dup, m.group.Kept, m.plans[i]); err != nil {
					return err
				}
			}
		}
		// Backfill the stored name keys of every rootless project still
		// missing one, so the unique rootless-name index covers rows
		// created before the migration, not only rows written since.
		for i := range backfill {
			if err := tx.SetProjectNameKey(backfill[i].ID, project.NameKey(backfill[i].Name)); err != nil {
				return err
			}
			report.BackfilledNameKeys++
		}
		return nil
	}
	var err error
	if dryRun {
		err = e.store.Read(ctx, run)
	} else {
		err = e.store.Write(ctx, run)
	}
	if err == nil {
		e.notify()
	}
	return report, err
}

// plannedMerge is one name key's merge: the report's view, the absorbed
// ids, and each absorbed project's row dispositions, all read from the
// transaction that applies them.
type plannedMerge struct {
	group    MergedNameKey
	absorbed []project.ID
	plans    []sqlite.ProjectMergePlan
}

// planProjectMerges groups a board's rootless projects by name key and,
// for every key naming more than one project, plans the merge into its
// keeper. Groups are reported by name key in a stable order.
func planProjectMerges(tx *sqlite.Tx) ([]plannedMerge, error) {
	projects, err := tx.ListProjects()
	if err != nil {
		return nil, err
	}
	groups := map[string][]project.Project{}
	for i := range projects {
		if projects[i].Rootless() {
			if key := project.NameKey(projects[i].Name); key != "" {
				groups[key] = append(groups[key], projects[i])
			}
		}
	}
	keys := make([]string, 0, len(groups))
	for key, members := range groups {
		if len(members) > 1 {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)

	var merges []plannedMerge
	for _, key := range keys {
		keeper, err := electMergeKeeper(tx, groups[key])
		if err != nil {
			return nil, err
		}
		merge := plannedMerge{group: MergedNameKey{NameKey: key, Kept: keeper.ID}}
		for j := range groups[key] {
			dup := groups[key][j]
			if dup.ID == keeper.ID {
				continue
			}
			plan, err := tx.PlanProjectMerge(dup.ID, keeper.ID)
			if err != nil {
				return nil, err
			}
			if len(plan.CollidingTaskKeys) > 0 || len(plan.CollidingIdempotencyKeys) > 0 {
				return nil, collisionError(dup.ID, keeper.ID, plan)
			}
			merge.group.Absorbed = append(merge.group.Absorbed, AbsorbedProject{
				ID:                 dup.ID,
				Tasks:              plan.Refs.Tasks,
				Memberships:        len(plan.RepointMemberships),
				DroppedMemberships: len(plan.DroppedMemberships),
				PlanChanges:        plan.Refs.PlanChanges,
				VerificationJobs:   plan.Refs.VerificationJobs,
				IntegrationRecords: plan.Refs.IntegrationRecords,
				IntegrationIntents: plan.Refs.IntegrationIntents,
			})
			merge.absorbed = append(merge.absorbed, dup.ID)
			merge.plans = append(merge.plans, plan)
		}
		merges = append(merges, merge)
	}
	return merges, nil
}

// nameKeyBackfill returns the rootless projects whose stored name key
// is empty — the pre-migration rows whose key a dedupe writes, so the
// rootless-name uniqueness covers them. Absorbed rows are absent: they
// are deleted by the merges the backfill follows.
func nameKeyBackfill(tx *sqlite.Tx, merges []plannedMerge) ([]project.Project, error) {
	absorbed := map[project.ID]bool{}
	for _, m := range merges {
		for _, id := range m.absorbed {
			absorbed[id] = true
		}
	}
	without, err := tx.RootlessProjectsWithoutNameKey()
	if err != nil {
		return nil, err
	}
	var out []project.Project
	for i := range without {
		if !absorbed[without[i].ID] {
			out = append(out, without[i])
		}
	}
	return out, nil
}

// electMergeKeeper picks which of a name key's duplicate projects keeps
// the name: the one holding the most tasks; ties go to the earliest
// created, then to the lowest id.
func electMergeKeeper(tx *sqlite.Tx, members []project.Project) (project.Project, error) {
	var keeper project.Project
	maxTasks := -1
	for i := range members {
		p := members[i]
		refs, err := tx.ProjectRefs(p.ID)
		if err != nil {
			return keeper, err
		}
		switch {
		case refs.Tasks > maxTasks,
			refs.Tasks == maxTasks && p.CreatedAt.Before(keeper.CreatedAt),
			refs.Tasks == maxTasks && p.CreatedAt.Equal(keeper.CreatedAt) && p.ID < keeper.ID:
			keeper, maxTasks = p, refs.Tasks
		}
	}
	return keeper, nil
}

// collisionError names the per-project keys a merge refused to collide.
func collisionError(dup, keeper project.ID, plan sqlite.ProjectMergePlan) error {
	var parts []string
	for _, key := range plan.CollidingTaskKeys {
		parts = append(parts, "task key "+key)
	}
	for _, key := range plan.CollidingIdempotencyKeys {
		parts = append(parts, "plan-change idempotency key "+key)
	}
	return fault.New(fault.CodeInvalidInput, "merging %s into %s would collide per-project keys: %s; resolve the collision first (rename or archive one of them)", dup, keeper, strings.Join(parts, ", "))
}
