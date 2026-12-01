package app

import "context"

// SetFaultHook installs a crash-injection hook: when it returns a non-nil
// error for a point, the operation stops there as a killed process would.
func SetFaultHook(e *Engine, f func(point string) error) { e.faults = f }

// Reconcile runs the sweep every atask command runs first: it closes what a
// lapsed lease left open, exactly as a second process would while a claim is
// still building its worktree.
func Reconcile(e *Engine) error { return e.reconcile(context.Background()) }
