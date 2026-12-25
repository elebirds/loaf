package run

import (
    "context"
    "time"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

func waitComplete(v View) bool {
    return v.QueryError == "" && (wire.Terminal(v.Status) || v.QueueCanceled())
}

const maxObserveSlice = 5 * time.Minute

type WaitOptions struct {
    Timeout time.Duration
    Batch   bool
    Refresh bool
}

// Wait observes exactly one saved run. A deadline only ends observation.
func (s Service) Wait(ctx context.Context, ref task.RunRef, opts WaitOptions) (View, error) {
    waiting := ctx
    if opts.Timeout > 0 {
        var cancel context.CancelFunc
        waiting, cancel = context.WithTimeout(ctx, opts.Timeout)
        defer cancel()
    }
    wait := opts.Timeout
    if wait == 0 {
        wait = maxObserveSlice
    }
    for {
        result, err := s.ObserveCached(waiting, ref, wait, 0, opts.Batch, opts.Refresh)
        result.TimedOut = new(false)
        if waitComplete(result) {
            return result, err
        }
        if ctx.Err() != nil {
            return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
        }
        if waiting.Err() != nil || err == nil && opts.Timeout > 0 && result.Status != "unknown" {
            *result.TimedOut = true
            return result, fault.New("WAIT_TIMEOUT", "wait_timed_out", nil)
        }
        if err != nil {
            return result, err
        }
        if result.Status == "unknown" {
            return result, fault.New("QUERY_PARTIAL", "run_query_partial", nil)
        }
        ref = result.Ref
    }
}
