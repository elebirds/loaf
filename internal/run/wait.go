package run

import (
    "context"
    "slices"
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
    FailedFast  bool             `json:"failed_fast,omitempty"`
    AutoStops   []AutoStopResult `json:"auto_stops,omitempty"`
}

// Freeze selects explicit IDs or all exact tags once, without remote access.
func (s Service) Freeze(projectID string, ids, tags []string) ([]task.RunRef, error) {
    if (len(ids) == 0) == (len(tags) == 0) || len(ids) > 1000 {
        return nil, fault.Invalid("run-id/--tag", "conflicting_arguments", "wait_selection")
    }
    if _, err := task.NormalizeRunMetadata(task.RunMetadata{Tags: tags}); err != nil {
        return nil, err
    }
    if len(ids) > 0 {
        return s.freezeIDs(projectID, ids)
    }
    refs, err := s.Index.Runs(projectID)
    if err != nil {
        return nil, err
    }
    selected := []task.RunRef{}
    for _, ref := range refs {
        ref, err = s.describe(ref)
        if err != nil {
            return nil, err
        }
        if slices.ContainsFunc(tags, func(tag string) bool { return !slices.Contains(ref.Tags, tag) }) {
            continue
        }
        selected = append(selected, ref)
    }
    if len(selected) == 0 || len(selected) > 1000 {
        return nil, fault.Invalid("run-id/--tag", "conflicting_arguments", "wait_selection")
    }
    return selected, nil
}

// SelectAttempts selects explicit visible runs (including queued runs) for batch pull.
func (s Service) SelectAttempts(projectID string, ids []string) ([]task.RunRef, error) {
    return s.freezeIDs(projectID, ids)
}

func (s Service) freezeIDs(projectID string, ids []string) ([]task.RunRef, error) {
    if len(ids) == 0 || len(ids) > 1000 {
        return nil, fault.Invalid("run-id/--tag", "conflicting_arguments", "wait_selection")
    }
    selected := make([]task.RunRef, 0, len(ids))
    seen := make(map[string]bool, len(ids))
    for _, id := range ids {
        if id == "" || seen[id] {
            return nil, fault.Invalid("run-id/--tag", "conflicting_arguments", "wait_selection")
        }
        seen[id] = true
        ref, err := s.Select(projectID, id)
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

type WaitOptions struct {
    Timeout  time.Duration
    Batch    bool
    FailFast bool
}

// Wait is foreground observation only. Query failures remain pending, and
// cancellation never sends a stop.
func (s Service) Wait(ctx context.Context, refs []task.RunRef, timeout time.Duration, batch bool, changed func(View)) (WaitResult, error) {
    return s.WaitWithOptions(ctx, refs, WaitOptions{Timeout: timeout, Batch: batch}, changed)
}

func observedFailure(item historyObservation) bool {
    return item.examined && !item.interrupted && item.view.QueryError == "" &&
        (item.err == nil || item.view.StateError != "") && (item.view.Status == "failed" || item.view.Status == "lost")
}

// WaitWithOptions may end observation at the first confirmed failure or loss.
// It only cancels in-flight reads, leaving every accepted run alone.
func (s Service) WaitWithOptions(ctx context.Context, refs []task.RunRef, opts WaitOptions, changed func(View)) (WaitResult, error) {
    result := WaitResult{Runs: []View{}, Selected: len(refs)}
    if len(refs) == 0 || len(refs) > 1000 || opts.Timeout <= 0 || opts.Timeout > 24*time.Hour {
        return result, fault.Invalid("--timeout", "out_of_range", "wait_timeout")
    }
    for _, ref := range refs {
        result.Runs = append(result.Runs, view(ref, nil))
    }
    seen := make([]bool, len(refs))
    refs = slices.Clone(refs)
    waiting, cancel := context.WithTimeout(ctx, opts.Timeout)
    defer cancel()
    var stopWhen func(historyObservation) bool
    if opts.FailFast {
        stopWhen = observedFailure
    }
    rotation := 0
    for {
        pending, indices := []task.RunRef{}, []int{}
        for i, v := range result.Runs {
            if !waitComplete(v) {
                pending = append(pending, refs[i])
                indices = append(indices, i)
            }
        }
        if len(pending) > 0 {
            n := rotation % len(pending)
            pending = append(pending[n:], pending[:n]...)
            indices = append(indices[n:], indices[:n]...)
        }
        round, stop := context.WithTimeout(waiting, 20*time.Second)
        observations := s.observeBounded(round, pending, opts.Batch, true, 20*time.Second, stopWhen, s.ObserveLifecycle)
        stop()
        rotation++
        result.FailedFast = opts.FailFast && slices.ContainsFunc(observations, observedFailure)
        for j, item := range observations {
            if !item.examined {
                continue
            }
            i := indices[j]
            if item.interrupted && (seen[i] || result.FailedFast) {
                if seen[i] {
                    result.Runs[i].QueryInterrupted = true
                }
                continue
            }
            seen[i] = true
            next := item.view
            next.QueryInterrupted = item.interrupted
            if item.err != nil && next.QueryError == "" && next.StateError == "" {
                next.QueryError = errorCode(item.err)
            }
            old := result.Runs[i]
            if next.Ref.Submission == "submitted" && next.StateError == "" {
                refs[i] = next.Ref
            }
            if changed != nil && (old.Status != next.Status || old.Phase != next.Phase || old.QueueState() != next.QueueState() || old.QueryError != next.QueryError || old.StateError != next.StateError) {
                changed(next)
            }
            result.Runs[i] = next
        }
        result.Completed, result.Examined, result.QueryErrors, result.StateErrors, result.Interrupted = 0, 0, 0, 0, 0
        for i, v := range result.Runs {
            if v.QueryInterrupted {
                result.Interrupted++
            }
            if seen[i] {
                result.Examined++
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
        result.Unexamined = result.Selected - result.Examined
        if result.FailedFast || result.Pending == 0 {
            if result.StateErrors > 0 {
                return result, fault.New("STATE_PARTIAL", "run_state_partial", nil)
            }
            return result, nil
        }
        if waiting.Err() != nil {
            if ctx.Err() != nil {
                return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
            }
            result.TimedOut = true
            return result, fault.New("WAIT_TIMEOUT", "wait_timed_out", nil)
        }
        timer := time.NewTimer(2 * time.Second)
        select {
        case <-waiting.Done():
            timer.Stop()
        case <-timer.C:
        }
    }
}
