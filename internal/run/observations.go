package run

import (
    "context"
    "errors"
    "time"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/task"
)

// ObservationStore stores public summaries independently of frozen locators.
type ObservationStore interface {
    RunObservation(string, string) (task.RunObservation, error)
    SaveRunObservation(context.Context, string, string, task.RunObservation) error
}

func (s Service) localView(ref task.RunRef) (View, error) {
    v := view(ref, nil)
    if ref.Cleanup != nil {
        return v, nil
    }
    // Queue admission alone is not an observation of execution.
    v.Status = "unknown"
    if s.Observations == nil {
        return v, nil
    }
    observation, err := s.Observations.RunObservation(ref.ProjectID, ref.ID)
    if err != nil {
        return v, err
    }
    v.LastQueryFailure = observation.Failure
    if last := observation.Last; last != nil {
        v.Status, v.Phase = last.Status, last.Phase
        v.CompletedAt, v.ExitCode = last.CompletedAt, last.ExitCode
        v.Signal, v.Reason, v.StopGraceMillis = last.Signal, last.Reason, last.StopGraceMillis
        v.LogTail = appendFailureTail("", last.LogTail)
        v.markObserved(last.ObservedAt)
    }
    return v, nil
}

// JobKeyConflict reports the original run using only the local observation.
func (s Service) JobKeyConflict(ref task.RunRef) (View, error) {
    v, err := s.localView(ref)
    stateErr := recordStateError(&v, err)
    return v, errors.Join(task.JobKeyExists(ref.ID), stateErr)
}

// remember persists confirmed remote observations and query failures independently.
func (s Service) remember(ctx context.Context, ref task.RunRef, v View, queryErr error) error {
    if s.Observations == nil || v.ID == "" || ref.Cleanup != nil {
        return nil
    }
    next := task.RunObservation{}
    now := time.Now().UTC()
    if !v.ObservedAt.IsZero() {
        logTail := v.LogTail
        if v.Log != nil && (v.Status == "failed" || v.Status == "lost") {
            logTail = appendFailureTail("", v.Log.Text)
        }
        next.Last = &task.ObservedRun{ObservedAt: v.ObservedAt, Status: v.Status, Phase: v.Phase, ExitCode: v.ExitCode, Signal: v.Signal, Reason: v.Reason, StopGraceMillis: v.StopGraceMillis, LogTail: logTail, CompletedAt: v.CompletedAt}
    }
    if queryErr != nil && ctx.Err() == nil {
        stage := fault.Stage(queryErr)
        if stage == "" {
            stage = "observe"
        }
        next.Failure = &task.QueryFailure{ObservedAt: now, Code: errorCode(queryErr), Stage: stage}
    }
    if next.Last == nil && next.Failure == nil {
        return nil
    }
    // Leave time for SQLite's two-second busy timeout to report contention.
    saved, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
    defer cancel()
    return s.Observations.SaveRunObservation(saved, ref.ProjectID, ref.ID, next)
}

func recordStateError(v *View, err error) error {
    if err == nil {
        return nil
    }
    var known *fault.Error
    if !errors.As(err, &known) {
        err = fault.Wrap("STATE_FAILED", "run_state", err)
    }
    v.StateError = errorCode(err)
    return fault.At(err, "local_state")
}
