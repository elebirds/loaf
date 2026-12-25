package run

import (
    "context"
    "time"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

type WaitResult struct {
    View
    TimedOut bool `json:"timed_out"`
}

// SelectAttempts selects explicit visible runs (including queued runs) for stop and pull.
func SelectAttempts(ids []string, lookup func(string) (task.RunRef, error)) ([]task.RunRef, error) {
    if len(ids) == 0 || len(ids) > 1000 {
        return nil, fault.Invalid("run-id", "invalid_value", "wait_selection")
    }
    selected := make([]task.RunRef, 0, len(ids))
    seen := make(map[string]bool, len(ids))
    for _, id := range ids {
        if id == "" || seen[id] {
            return nil, fault.Invalid("run-id", "invalid_value", "wait_selection")
        }
        seen[id] = true
        ref, err := lookup(id)
        if err != nil {
            return nil, err
        }
        if !ref.Visible() {
            return nil, fault.New("RUN_NOT_FOUND", "run_not_found", nil)
        }
        selected = append(selected, ref)
    }
    return selected, nil
}

func waitComplete(v View) bool {
    return v.QueryError == "" && (wire.Terminal(v.Status) || v.QueueCanceled())
}

const (
    waitLogLines    = 100
    maxObserveSlice = 5 * time.Minute
)

type WaitOptions struct {
    Timeout time.Duration
    Batch   bool
    Log     func(View, string) error
}

// Wait observes exactly one saved run. A deadline only ends observation.
func (s Service) Wait(ctx context.Context, ref task.RunRef, opts WaitOptions) (WaitResult, error) {
    waiting := ctx
    if opts.Timeout > 0 {
        var cancel context.CancelFunc
        waiting, cancel = context.WithTimeout(ctx, opts.Timeout)
        defer cancel()
    }
    var result WaitResult
    var err error
    for {
        if opts.Log != nil {
            result.View, err = s.Follow(waiting, ref, waitLogLines, opts.Batch, opts.Log)
            result.Log = nil
        } else {
            wait := opts.Timeout
            if wait == 0 {
                wait = maxObserveSlice
            }
            result.View, err = s.ObserveLifecycle(waiting, ref, wait, waitLogLines, opts.Batch)
            if result.Log != nil && (result.Status == "failed" || result.Status == "lost") {
                result.LogTail = appendFailureTail("", result.Log.Text)
                result.Log = nil
            }
        }
        if waitComplete(result.View) {
            return result, err
        }
        if ctx.Err() != nil {
            return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
        }
        if waiting.Err() != nil || err == nil && opts.Timeout > 0 && result.Status != "unknown" {
            result.TimedOut = true
            return result, fault.New("WAIT_TIMEOUT", "wait_timed_out", nil)
        }
        if err != nil {
            return result, err
        }
        if opts.Log != nil || result.Status == "unknown" {
            return result, fault.New("QUERY_PARTIAL", "run_query_partial", nil)
        }
        ref = result.Ref
    }
}
