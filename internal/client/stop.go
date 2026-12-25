package client

import (
    "context"
    "errors"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/wire"
)

// StopInput selects explicit IDs. Grace distinguishes the default from zero.
type StopInput struct {
    IDs    []string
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

// StopMany freezes the selection before sending any stop. Each row retains its
// bound run and independent outcome; unconfirmed requests are never retried.
func (c *Projects) StopMany(ctx context.Context, in StopInput, emit ProgressFunc) (StopResult, error) {
    if c.Runs == nil {
        return StopResult{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    if in.Grace != nil && *in.Grace == "" {
        return StopResult{}, fault.New("BAD_CONFIG", "invalid_stop_grace", nil)
    }
    grace, err := config.ResolveStopGrace(config.StopSettings{Grace: value(in.Grace)})
    if err != nil {
        return StopResult{}, err
    }
    if len(in.IDs) == 1 {
        ref, _, err := c.State.LookupRun(in.IDs[0])
        if err != nil {
            return StopResult{}, err
        }
        progress(emit, Progress{Stage: "stop", Target: ref.Target, RunID: ref.ID})
        v, err := c.Runs.Stop(ctx, ref, grace, in.Policy.Batch)
        return StopResult{Single: &v}, err
    }
    refs, err := c.savedAttempts(in.IDs)
    if err != nil {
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
