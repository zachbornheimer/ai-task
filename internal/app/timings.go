package app

import "time"

// PhaseTiming is one stage of a verification run and its wall-clock cost. A
// run reports them so a slow completion names the stage that was slow
// instead of showing one opaque total: snapshot (materializing the revision
// checks run on), checks, cleanup (removing those snapshots), record (the
// transaction that records the result), prune (removing the task's
// quarantined directories) and actions (the task's on-complete actions).
type PhaseTiming struct {
	Phase  string `json:"phase"`
	TookMS int64  `json:"took_ms"`
}

// phaseNames are the stages a complete run reports, in the order it runs
// them. A stage that did not run reports zero.
var phaseNames = []string{"snapshot", "checks", "cleanup", "record", "prune", "actions"}

// phaseTimer accumulates a run's stage costs. Add is called with the time a
// stage took; the caller times a stage with `stop := timer.start(name)` and
// `stop()`.
type phaseTimer struct {
	took map[string]time.Duration
}

func newPhaseTimer() *phaseTimer {
	return &phaseTimer{took: map[string]time.Duration{}}
}

// start begins timing one stage and returns the function that ends it. The
// durations of a stage that runs more than once (one snapshot per check
// category) accumulate.
func (p *phaseTimer) start(name string) func() {
	begin := time.Now()
	return func() { p.took[name] += time.Since(begin) }
}

// add records a stage that was timed elsewhere.
func (p *phaseTimer) add(name string, took time.Duration) {
	p.took[name] += took
}

// result lists every phase in run order, zero when it did not run.
func (p *phaseTimer) result() []PhaseTiming {
	out := make([]PhaseTiming, 0, len(phaseNames))
	for _, name := range phaseNames {
		out = append(out, PhaseTiming{Phase: name, TookMS: p.took[name].Milliseconds()})
	}
	return out
}
