package cli

import (
	"context"
	"io"
	"strconv"
)

func init() {
	register("run", "show a verification run: atask run show RUN_ID — the run's task, project, mode, status and summary, and its log directory (result.json and one log per check) resolved from the database, never guessed from a path", runRun)
}

// runRun handles `atask run show RUN_ID`: a run read back after the verify
// command that produced it is gone. The run id is the run_id a verify
// result reported; an unknown id is NOT_FOUND, not an empty success.
func runRun(ctx context.Context, c *ctxt, args []string) error {
	if err := c.parse(args); err != nil {
		return err
	}
	if len(c.args) != 2 || c.args[0] != "show" {
		return usage("usage: atask run show RUN_ID (the run_id a verify result reported)")
	}
	runID, err := strconv.ParseInt(c.args[1], 10, 64)
	if err != nil || runID <= 0 {
		return usage("run id must be the number a verify result reported as run_id")
	}
	e, err := c.engine(ctx)
	if err != nil {
		return err
	}
	rl, err := e.RunLog(ctx, runID)
	if err != nil {
		return err
	}
	return c.emit(rl, func(w io.Writer) { renderRunLog(w, rl) })
}
