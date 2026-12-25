package run

import (
    "context"
    "time"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

// WaitResult describes the complete frozen selection, including unresolved rows.
type WaitResult struct {
    Runs        []View           `json:"runs"`
    Selected    int              `json:"selected"`
    Examined    int              `json:"examined"`
    Unexamined  int              `json:"unexamined"`
    Completed   int              `json:"completed"`
    Pending     int              `json:"pending"`
    Interrupted int              `json:"interrupted"`
    QueryErrors int              `json:"query_errors"`
    StateErrors int              `json:"state_errors"`
    TimedOut    bool             `json:"timed_out"`
    AutoStops   []AutoStopResult `json:"auto_stops,omitempty"`
}

// SelectAttempts selects explicit visible runs (including queued runs) for wait and pull.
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

// A single wait can block remotely. Keep each status RPC bounded even when
// the caller has not set a deadline. Follow streams until the context ends.
func (s Service) waitOne(ctx context.Context, ref task.RunRef, opts WaitOptions) (View, error) {
    if opts.Log != nil {
        v, err := s.Follow(ctx, ref, waitLogLines, opts.Batch, opts.Log)
        v.Log = nil
        return v, err
    }
    for {
        wait := opts.Timeout
        if wait == 0 {
            wait = maxObserveSlice
        }
        v, err := s.ObserveLifecycle(ctx, ref, wait, waitLogLines, opts.Batch)
        if v.Log != nil && (v.Status == "failed" || v.Status == "lost") {
            v.LogTail = appendFailureTail("", v.Log.Text)
            v.Log = nil
        }
        if err != nil || waitComplete(v) || ctx.Err() != nil || opts.Timeout > 0 || v.Status == "unknown" {
            return v, err
        }
        ref = v.Ref
    }
}

// Wait only owns observation. Leaving it never stops or resubmits a run.
func (s Service) Wait(ctx context.Context, refs []task.RunRef, opts WaitOptions, changed func(View)) (WaitResult, error) {
    result := WaitResult{Selected: len(refs)}
    if len(refs) == 0 || len(refs) > 1000 {
        return result, fault.Invalid("run-id", "invalid_value", "wait_selection")
    }
    waiting := ctx
    if opts.Timeout > 0 {
        var cancel context.CancelFunc
        waiting, cancel = context.WithTimeout(ctx, opts.Timeout)
        defer cancel()
    }
    for _, ref := range refs {
        result.Runs = append(result.Runs, view(ref, nil))
    }
    for {
        var pending []task.RunRef
        var indices []int
        for i, v := range result.Runs {
            if !waitComplete(v) {
                pending = append(pending, v.Ref)
                indices = append(indices, i)
            }
        }
        var observations []historyObservation
        var singleErr error
        if len(refs) == 1 && len(pending) > 0 {
            v, err := s.waitOne(waiting, refs[0], opts)
            singleErr = err
            observations = []historyObservation{{view: v, err: err, examined: true, interrupted: err != nil && waiting.Err() != nil}}
        } else {
            round, stop := context.WithTimeout(waiting, 20*time.Second)
            observations = s.observeHistory(round, pending, opts.Batch, true)
            stop()
        }
        for j, item := range observations {
            i := indices[j]
            old := result.Runs[i]
            if !item.examined {
                if old.ObservedAt.IsZero() {
                    result.Unexamined++
                } else {
                    result.Runs[i].QueryInterrupted = true
                }
                continue
            }
            if item.interrupted && !old.ObservedAt.IsZero() {
                result.Runs[i].QueryInterrupted = true
                continue
            }
            next := item.view
            next.QueryInterrupted = item.interrupted
            if item.err != nil && !item.interrupted && next.QueryError == "" && next.StateError == "" {
                next.QueryError = errorCode(item.err)
            }
            if changed != nil && (old.Status != next.Status || old.Phase != next.Phase || old.QueueState() != next.QueueState() || old.QueryError != next.QueryError || old.StateError != next.StateError) {
                changed(next)
            }
            result.Runs[i] = next
        }
        result.Completed = 0
        for _, v := range result.Runs {
            if v.QueryInterrupted {
                result.Interrupted++
            }
            if waitComplete(v) {
                result.Completed++
            }
            if v.QueryError != "" {
                result.QueryErrors++
            }
            if v.StateError != "" {
                result.StateErrors++
            }
        }
        result.Pending = result.Selected - result.Completed
        result.Examined = result.Selected - result.Unexamined
        if result.Pending > 0 && waiting.Err() != nil {
            break
        }
        if singleErr != nil {
            return result, singleErr
        }
        if result.QueryErrors+result.Unexamined+result.Interrupted > 0 {
            return result, fault.New("QUERY_PARTIAL", "run_query_partial", nil)
        }
        if result.StateErrors > 0 {
            return result, fault.New("STATE_PARTIAL", "run_state_partial", nil)
        }
        if result.Pending == 0 {
            return result, nil
        }
        if len(refs) == 1 {
            if opts.Timeout == 0 || result.Runs[0].Status == "unknown" {
                return result, fault.New("QUERY_PARTIAL", "run_query_partial", nil)
            }
            break
        }
        select {
        case <-waiting.Done():
        case <-time.After(2 * time.Second):
            continue
        }
        break
    }
    if ctx.Err() != nil {
        return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
    }
    result.TimedOut = true
    return result, fault.New("WAIT_TIMEOUT", "wait_timed_out", nil)
}
