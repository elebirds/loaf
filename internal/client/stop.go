package client

import (
    "context"
    "errors"
    "slices"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/wire"
)

// StopInput selects the latest, explicit IDs or matching tags. Grace distinguishes
// the default from explicit zero.
type StopInput struct {
    ID     string
    IDs    []string
    Tags   []string
    Grace  *string
    Policy CallPolicy
}

type StopRow struct {
    Result  execution.View `json:"run"`
    Outcome string         `json:"outcome"`
    Error   error          `json:"-"`
}

type StopBatch struct {
    Runs            []StopRow `json:"runs"`
    Selected        int       `json:"selected"`
    Stopped         int       `json:"stopped"`
    AlreadyTerminal int       `json:"already_terminal"`
    Failed          int       `json:"failed"`
}

type StopResult struct {
    Single *execution.View `json:"single,omitempty"`
    Batch  *StopBatch      `json:"batch,omitempty"`
}

// Stop sends one request and observes the same bound run. Use StopMany for
// multiple IDs or tag selection.
func (c *Projects) Stop(ctx context.Context, in StopInput, emit ProgressFunc) (execution.View, error) {
    ids := stopIDs(in)
    if len(in.Tags) > 0 || len(ids) > 1 || len(ids) == 1 && ids[0] == "" {
        return execution.View{}, fault.Invalid("run-id/--tag", "conflicting_arguments", "stop_selection")
    }
    if c.Runs == nil {
        return execution.View{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    project, grace, err := c.stopContext(ctx, in)
    if err != nil {
        return execution.View{}, err
    }
    id := ""
    if len(ids) == 1 {
        id = ids[0]
    }
    ref, err := c.Runs.Select(project.ID, id)
    if err != nil {
        return execution.View{}, err
    }
    progress(emit, Progress{Stage: "stop", Target: ref.Target, RunID: ref.ID})
    return c.Runs.Stop(ctx, ref, grace, in.Policy.Batch)
}

// StopMany freezes the selection before sending any stop. Each row retains its
// bound run and independent outcome; unconfirmed requests are never retried.
func (c *Projects) StopMany(ctx context.Context, in StopInput, emit ProgressFunc) (StopResult, error) {
    ids := stopIDs(in)
    if len(ids) <= 1 && len(in.Tags) == 0 {
        v, err := c.Stop(ctx, in, emit)
        if v.ID == "" {
            return StopResult{}, err
        }
        return StopResult{Single: &v}, err
    }
    if c.Runs == nil {
        return StopResult{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    project, grace, err := c.stopContext(ctx, in)
    if err != nil {
        return StopResult{}, err
    }
    refs, err := c.Runs.Freeze(project.ID, ids, in.Tags)
    if err != nil {
        var failure *fault.Error
        if errors.As(err, &failure) && failure.Message == "wait_selection" {
            err = fault.Invalid("run-id/--tag", "conflicting_arguments", "stop_selection")
        }
        return StopResult{}, err
    }
    result := &StopBatch{Runs: make([]StopRow, 0, len(refs)), Selected: len(refs)}
    unconfirmed := false
    for _, ref := range refs {
        var row StopRow
        if cached, ok := c.Runs.CachedTerminalView(ref); ok && wire.Terminal(cached.Status) {
            row = StopRow{Result: cached, Outcome: "already_terminal"}
        } else if err := ctx.Err(); err != nil {
            row = StopRow{Result: execution.SavedView(ref), Error: fault.Wrap("NOT_EXAMINED", "stop_not_examined", err)}
        } else {
            progress(emit, Progress{Stage: "stop", Target: ref.Target, RunID: ref.ID})
            row.Result, row.Error = c.Runs.Stop(ctx, ref, grace, in.Policy.Batch)
            if row.Error == nil {
                if row.Result.Status == "stopped" && row.Result.Reason != "MAX_RUNTIME_EXCEEDED" {
                    row.Outcome = "stopped"
                } else {
                    row.Outcome = "already_terminal"
                }
            }
        }
        switch row.Outcome {
        case "stopped":
            result.Stopped++
        case "already_terminal":
            result.AlreadyTerminal++
        default:
            row.Outcome = "failed"
            result.Failed++
            var failure *fault.Error
            unconfirmed = unconfirmed || errors.As(row.Error, &failure) && failure.Code == "STOP_UNCONFIRMED"
        }
        result.Runs = append(result.Runs, row)
    }
    if unconfirmed {
        err = fault.New("STOP_UNCONFIRMED", "stop_batch_partial", nil)
    } else if result.Failed > 0 {
        err = fault.New("STOP_PARTIAL", "stop_batch_partial", nil)
    }
    return StopResult{Batch: result}, err
}

func stopIDs(in StopInput) []string {
    if in.ID == "" {
        return in.IDs
    }
    return slices.Concat([]string{in.ID}, in.IDs)
}

func (c *Projects) stopContext(ctx context.Context, in StopInput) (config.Project, *time.Duration, error) {
    project, file, err := c.boundProject(ctx)
    if err != nil {
        return project, nil, err
    }
    layers := []config.StopSettings{c.Settings.Stop, file.Stop}
    if in.Grace != nil {
        if *in.Grace == "" {
            return project, nil, fault.New("BAD_CONFIG", "invalid_stop_grace", nil)
        }
        layers = append(layers, config.StopSettings{Grace: *in.Grace})
    }
    grace, err := config.ResolveStopGrace(layers...)
    return project, grace, err
}
