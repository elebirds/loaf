package client

import (
    "context"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
)

// StopInput selects one run. Grace distinguishes the default from zero.
type StopInput struct {
    ID     string
    Grace  *string
    Policy CallPolicy
}

// Stop targets a saved binding, including an unstarted queued preparation.
func (c *Projects) Stop(ctx context.Context, in StopInput, emit ProgressFunc) (execution.View, error) {
    if c.Runs == nil {
        return execution.View{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    grace, err := config.ResolveStopGrace(in.Grace)
    if err != nil {
        return execution.View{}, err
    }
    ref, _, err := c.State.LookupRun(in.ID)
    if err != nil {
        return execution.View{}, err
    }
    progress(emit, Progress{Stage: "stop", Target: ref.Target, RunID: ref.ID})
    return c.Runs.Stop(ctx, ref, grace, in.Policy.Batch)
}
