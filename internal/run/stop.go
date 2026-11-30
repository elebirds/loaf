package run

import (
    "context"
    "errors"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

// Stop terminates a running task OR cancels a queued task that has not yet dispatched.
func (s Service) Stop(ctx context.Context, ref task.RunRef, grace *time.Duration, batch bool) (View, error) {
    result := view(ref, nil)
    if err := AvailabilityError(ref); err != nil {
        return result, err
    }
    if ref.QueueRequestID != "" && ref.Submission != "submitted" && s.Queue != nil {
        canceled, err := s.Queue.CancelQueuedRun(ctx, ref, batch)
        if err == nil && canceled != nil && canceled.State == "canceled" {
            result.Queue = canceled
            result.Status = "stopped"
            result.Reason = "QUEUE_CANCELED"
            now := time.Now().UTC()
            result.CompletedAt = &now
            result.markObserved(now)
            if remErr := s.remember(ctx, ref, result, nil); remErr != nil {
                return result, recordStateError(&result, remErr)
            }
            return result, nil
        }
        // If already dispatched (QUEUE_NOT_CANCELABLE), fall through to live process stop.
        if err != nil && errorCode(err) != "QUEUE_NOT_CANCELABLE" {
            return result, err
        }
    }
    prepared, prepareErr := s.prepareRef(ctx, ref, batch)
    if prepareErr != nil {
        return result, prepareErr
    }
    req := request(ref, 0, 0)
    req.Action = "stop"
    if grace != nil {
        if *grace < 0 || *grace > wire.MaxStopGrace {
            return result, fault.New("BAD_CONFIG", "invalid_stop_grace", nil)
        }
        millis := int64((*grace + time.Millisecond - 1) / time.Millisecond)
        req.GraceMillis = &millis
    }
    // A live supervisor acknowledges immediately. With an orphaned group the
    // runner confirms termination itself, honoring any previously saved grace.
    submitCtx, cancel := context.WithTimeout(ctx, wire.MaxStopGrace+20*time.Second)
    record, err := s.Remote.Control(submitCtx, ref.Connection, prepared.Runner, req, batch)
    cancel()
    if record != nil && matching(ref, record) {
        result = view(ref, record)
        if wire.Terminal(result.Status) {
            result.markObserved(time.Now().UTC())
            saveErr := recordStateError(&result, s.remember(ctx, ref, result, nil))
            return result, saveErr
        }
    } else if record != nil {
        return result, unconfirmedStop(fault.New("BAD_RESPONSE", "run_query", nil))
    }
    if err != nil {
        switch errorCode(err) {
        case "BAD_REQUEST", "BAD_FORMAT", "VERSION_MISMATCH", "UNSAFE_PATH", "PROJECT_MISMATCH", "RUN_NOT_FOUND":
            return result, remoteFault(err)
        case "STOP_UNCONFIRMED":
            return result, unconfirmedStop(err)
        }
        result.QueryError = errorCode(err)
    }
    if ctx.Err() != nil {
        return result, unconfirmedStop(ctx.Err())
    }
    budget := wire.DefaultStopGrace
    if grace != nil {
        budget = *grace
    }
    if result.StopGraceMillis != nil {
        if *result.StopGraceMillis < 0 || *result.StopGraceMillis > wire.MaxStopGrace.Milliseconds() {
            return result, unconfirmedStop(fault.New("BAD_RESPONSE", "run_query", nil))
        }
        budget = time.Duration(*result.StopGraceMillis) * time.Millisecond
    }
    budget = min(budget+5*time.Second, 5*time.Minute)
    observer := s
    observer.Runner = func(context.Context, config.Target, string, bool) (string, error) { return prepared.Runner, nil }
    observed, observeErr := observer.Observe(ctx, ref, budget, 0, batch)
    if observed.StopGraceMillis == nil {
        observed.StopGraceMillis = result.StopGraceMillis
    }
    if !observed.ObservedAt.IsZero() && observed.QueryError == "" && wire.Terminal(observed.Status) {
        return observed, observeErr
    }
    if observeErr != nil {
        if observed.StateError != "" && observed.QueryError == "" {
            return observed, unconfirmedStop(observeErr)
        }
        if observed.Status == "unknown" && observed.Reason == "" {
            result.QueryError = observed.QueryError
            result.StateError = observed.StateError
            return result, unconfirmedStop(observeErr)
        }
    }
    return observed, unconfirmedStop(observeErr)
}

func unconfirmedStop(cause error) error {
    f := fault.New("STOP_UNCONFIRMED", "stop_unconfirmed", nil)
    f.Cause = cause
    f.Hint = "stop_query_hint"
    var original *fault.Error
    if errors.As(cause, &original) {
        if detail, ok := original.Params["Detail"].(string); ok {
            f.Params = map[string]any{"Detail": detail}
        }
    }
    return f
}
