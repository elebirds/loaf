package run

import (
    "context"
    "errors"
    "path"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

// CleanupIndex changes only one saved locator's availability metadata.
type CleanupIndex interface {
    RunIndex
    RecordCleanup(context.Context, task.RunRef, *task.RunCleanup) error
}

// CleanupRemote is the current-helper boundary, independent of live supervisors.
type CleanupRemote interface {
    RunnerArch(context.Context, config.Target, bool) (string, error)
    Clean(context.Context, config.Target, string, wire.Request, bool) (*wire.CleanupReceipt, error)
}

// CleanupService unifies cleanup for terminal runs, canceled/queued runs, failed
// preparations, and force-cleaned lost/dead-machine records.
type CleanupService struct {
    Runs   *Service
    Index  CleanupIndex
    Remote CleanupRemote
    Runner func(context.Context, config.Target, string, bool) (string, error)
}

// CleanResult names the entire destructive scope.
type CleanResult struct {
    Run       View        `json:"run"`
    Path      string      `json:"path"`
    Eligible  bool        `json:"eligible"`
    Cleaned   bool        `json:"cleaned"`
    Forced    bool        `json:"forced,omitempty"`
    ErrorCode string      `json:"error_code,omitempty"`
    Ref       task.RunRef `json:"-"`
}

func cleanResult(ref task.RunRef) CleanResult {
    return CleanResult{Run: view(ref, nil), Path: path.Join(ref.RemoteDir, "runs", ref.ID), Cleaned: ref.Cleanup != nil && ref.Cleanup.CleanedAt != nil, Ref: ref}
}

// Preview checks cleanup eligibility without deleting remote files.
func (s CleanupService) Preview(ctx context.Context, ref task.RunRef, batch, repair, force bool) (CleanResult, error) {
    result := cleanResult(ref)
    result.Forced = force
    if err := currentVersion(ref); err != nil {
        return result, err
    }
    if ref.Cleanup != nil {
        result.Eligible = true
        return result, nil
    }
    if force {
        result.Eligible = true
        return result, nil
    }
    if ref.Submission == "uncertain" {
        return result, cleanupFault("CLEAN_NOT_CONFIRMED", nil)
    }
    // Unsubmitted preparations and canceled queue runs are eligible via remote no-start fence.
    if ref.Submission == "preparing" && ref.QueueRequestID == "" {
        result.Eligible = true
        return result, nil
    }
    runner := ref.Runner
    if repair {
        prepared, err := s.Runs.prepareRef(ctx, ref, batch)
        if err != nil {
            return result, err
        }
        runner = prepared.Runner
    }
    if ref.QueueRequestID != "" && ref.Submission != "submitted" && s.Runs.Queue != nil {
        admission, err := s.Runs.Queue.ObserveQueue(ctx, ref, batch)
        if err != nil {
            return result, cleanupFault(errorCode(err), err)
        }
        result.Run.Queue = admission
        if admission.State == "canceled" || admission.State == "preparing" {
            result.Eligible = true
            return result, nil
        }
        if admission.AttemptedAt == nil {
            return result, cleanupFault("CLEAN_NOT_TERMINAL", nil)
        }
    }
    timeout, cancel := context.WithTimeout(ctx, 20*time.Second)
    defer cancel()
    req := request(ref, 0, 0)
    req.Action = "status"
    record, err := s.Runs.Remote.Control(timeout, ref.Connection, runner, req, batch)
    if err != nil {
        if errorCode(err) == "RUN_NOT_FOUND" && ref.Submission == "preparing" {
            result.Eligible = true
            return result, nil
        }
        return result, cleanupFault(errorCode(err), err)
    }
    result.Run = view(ref, record)
    if !matching(ref, record) {
        return result, cleanupFault("BAD_FORMAT", nil)
    }
    if wire.Summary(record).Valid() || (record.SupervisorPID == 0 && (record.Phase == "copying" || record.Phase == "prepared")) {
        result.Eligible = true
        return result, nil
    }
    return result, cleanupFault("CLEAN_NOT_TERMINAL", nil)
}

// Clean removes remote data (or fences unstarted preparations) for one explicit run ID.
// With force=true, if the remote machine is permanently gone/unreachable, the local
// record is marked force-cleaned so dead cloud machines never wedge local history.
func (s CleanupService) Clean(ctx context.Context, preview CleanResult, batch bool) (CleanResult, error) {
    ref := preview.Ref
    result := cleanResult(ref)
    result.Forced = preview.Forced
    if err := currentVersion(ref); err != nil {
        return result, err
    }
    if ref.Cleanup != nil && ref.Cleanup.CleanedAt != nil {
        result.Eligible = true
        return result, nil
    }
    if !preview.Eligible {
        return result, cleanupFault("CLEAN_NOT_CONFIRMED", nil)
    }
    setup, cancel := context.WithTimeout(ctx, 30*time.Second)
    arch, err := s.Remote.RunnerArch(setup, ref.Connection, batch)
    var runner string
    if err == nil {
        runner, err = s.Runner(setup, ref.Connection, arch, batch)
    }
    cancel()
    if err != nil {
        if ctx.Err() != nil {
            return preview, cleanupFault("CLEAN_CANCELED", ctx.Err())
        }
        if preview.Forced && canFallbackForcedClean(err) {
            return s.recordForcedLocalClean(ctx, ref)
        }
        return preview, cleanupFault(errorCode(err), err)
    }
    if ctx.Err() != nil {
        return preview, cleanupFault("CLEAN_CANCELED", ctx.Err())
    }
    now := time.Now().UTC()
    hadPending := ref.Cleanup != nil
    cleanup := ref.Cleanup
    if cleanup == nil {
        summary := summaryView(preview.Run)
        cleanup = &task.RunCleanup{RequestedAt: now, Forced: preview.Forced, Summary: summary}
        if !summary.Valid() && !preview.Forced {
            cleanup.NoStartAt = &now
        }
    }
    if err := s.Index.RecordCleanup(ctx, ref, cleanup); err != nil {
        return preview, err
    }
    ref.Cleanup = cleanup
    result = cleanResult(ref)
    result.Eligible = true
    result.Forced = preview.Forced
    req := wire.Request{
        FormatVersion:  wire.FormatVersion,
        Version:        ref.Version,
        Root:           ref.RemoteDir,
        ProjectID:      ref.ProjectID,
        RunID:          ref.ID,
        QueueRequestID: ref.QueueRequestID,
        Force:          preview.Forced,
    }
    receipt, err := s.Remote.Clean(ctx, ref.Connection, runner, req, batch)
    if err != nil && preview.Forced && receipt == nil && ctx.Err() == nil && canFallbackForcedClean(err) {
        return s.recordForcedLocalClean(ctx, ref)
    }
    if receipt != nil && !validCleanup(ref, receipt) {
        return result, cleanupFault("CLEAN_UNCONFIRMED", fault.New("BAD_RESPONSE", "clean_failed", nil))
    }
    if !hadPending && receipt == nil && err != nil && definiteCleanRefusal(errorCode(err)) {
        saved, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
        saveErr := s.Index.RecordCleanup(saved, ref, nil)
        cancel()
        result = preview
        if saveErr != nil {
            return result, saveErr
        }
        return result, cleanupFault(errorCode(err), err)
    }
    if receipt == nil || receipt.CleanedAt == nil || err != nil {
        return result, cleanupFault("CLEAN_UNCONFIRMED", err)
    }
    cleanup = &task.RunCleanup{
        RequestedAt: cleanup.RequestedAt,
        NoStartAt:   receipt.NoStartAt,
        CleanedAt:   receipt.CleanedAt,
        Forced:      receipt.Forced || preview.Forced,
        Summary:     receipt.Summary,
    }
    saved, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
    saveErr := s.Index.RecordCleanup(saved, ref, cleanup)
    cancelSave()
    if saveErr != nil {
        return result, cleanupFault("CLEAN_UNCONFIRMED", saveErr)
    }
    ref.Cleanup = cleanup
    result = cleanResult(ref)
    result.Eligible = true
    result.Forced = cleanup.Forced
    return result, nil
}

func (s CleanupService) recordForcedLocalClean(ctx context.Context, ref task.RunRef) (CleanResult, error) {
    now := time.Now().UTC()
    cleanup := &task.RunCleanup{
        RequestedAt: now,
        CleanedAt:   &now,
        Forced:      true,
        Summary: wire.RunSummary{
            Status:      "lost",
            CreatedAt:   ref.CreatedAt,
            CompletedAt: &now,
            Reason:      "FORCE_CLEANED",
        },
    }
    if s.Runs != nil && s.Runs.Observations != nil {
        obs, err := s.Runs.Observations.RunObservation(ref.ProjectID, ref.ID)
        if err != nil {
            return cleanResult(ref), cleanupFault("CLEAN_UNCONFIRMED", err)
        }
        if last := obs.Last; last != nil && wire.Terminal(last.Status) {
            completed := last.CompletedAt
            if completed == nil {
                completed = &last.ObservedAt
                if completed.IsZero() {
                    completed = &now
                }
            }
            cleanup.Summary = wire.RunSummary{
                Status:          last.Status,
                Phase:           last.Phase,
                CreatedAt:       ref.CreatedAt,
                CompletedAt:     completed,
                ExitCode:        last.ExitCode,
                Signal:          last.Signal,
                Reason:          last.Reason,
                StopGraceMillis: last.StopGraceMillis,
            }
        }
    }
    saved, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
    err := s.Index.RecordCleanup(saved, ref, cleanup)
    cancel()
    if err != nil {
        return cleanResult(ref), cleanupFault("CLEAN_UNCONFIRMED", err)
    }
    ref.Cleanup = cleanup
    res := cleanResult(ref)
    res.Eligible = true
    res.Forced = true
    return res, nil
}

func summaryView(v View) wire.RunSummary {
    return wire.RunSummary{Status: v.Status, Phase: v.Phase, CreatedAt: v.CreatedAt, CompletedAt: v.CompletedAt, ExitCode: v.ExitCode, Signal: v.Signal, Reason: v.Reason, StopGraceMillis: v.StopGraceMillis}
}

func validCleanup(ref task.RunRef, receipt *wire.CleanupReceipt) bool {
    if receipt.FormatVersion != 1 || receipt.Version != ref.Version || receipt.Root != ref.RemoteDir || receipt.ProjectID != ref.ProjectID || receipt.RunID != ref.ID {
        return false
    }
    if receipt.CleanedAt != nil && receipt.CleanedAt.IsZero() {
        return false
    }
    return receipt.Summary.Valid() || receipt.NoStartAt != nil || receipt.Forced
}

func canFallbackForcedClean(err error) bool {
    if err == nil || errors.Is(err, context.Canceled) {
        return false
    }
    var remote *ssh.RemoteError
    if errors.As(err, &remote) {
        return false
    }
    switch errorCode(err) {
    case "SSH_FAILED", "CLOUD_FAILED", "CLOUD_NOT_READY":
        return true
    }
    return errors.Is(err, context.DeadlineExceeded)
}

func definiteCleanRefusal(code string) bool {
    switch code {
    case "CLEAN_NOT_TERMINAL", "CLEAN_NOT_CONFIRMED", "CLEAN_BUSY", "CLEAN_UNSAFE", "UNSAFE_PATH", "PROJECT_MISMATCH", "RUN_NOT_FOUND", "BAD_FORMAT", "VERSION_MISMATCH", "BAD_REQUEST":
        return true
    }
    return false
}

func cleanupFault(code string, cause error) *fault.Error {
    if code == "VERSION_MISMATCH" {
        var original *fault.Error
        if errors.As(cause, &original) && original.Code == code {
            return original
        }
        return versionMismatch("unknown")
    }
    message := "clean_failed"
    switch code {
    case "CLEAN_NOT_TERMINAL":
        message = "clean_not_terminal"
    case "CLEAN_NOT_CONFIRMED":
        message = "clean_not_confirmed"
    case "CLEAN_BUSY":
        message = "clean_busy"
    case "CLEAN_UNSAFE", "UNSAFE_PATH", "PROJECT_MISMATCH", "BAD_FORMAT":
        message = "clean_unsafe"
    case "CLEAN_UNCONFIRMED":
        message = "clean_unconfirmed"
    case "RUN_CLEANED":
        message = "clean_run_cleaned"
    case "CLEAN_CANCELED":
        message = "clean_canceled"
    }
    f := fault.Wrap(code, message, cause)
    f.Hint = "clean_retry"
    if code == "CLEAN_NOT_CONFIRMED" {
        f.Hint = "clean_confirm_submission"
    }
    if code == "RUN_CLEANED" || code == "CLEAN_CANCELED" {
        f.Hint = ""
    }
    var original *fault.Error
    if errors.As(cause, &original) {
        if detail, ok := original.Params["Detail"].(string); ok {
            f.Params = map[string]any{"Detail": detail}
        }
    }
    return f
}

// AvailabilityError rejects a locator whose cleanup metadata says its logs and
// outputs are removed or not confirmed available.
func AvailabilityError(ref task.RunRef) error {
    if err := currentVersion(ref); err != nil {
        return err
    }
    if ref.Cleanup == nil {
        return nil
    }
    if ref.Cleanup.CleanedAt != nil {
        return cleanupFault("RUN_CLEANED", nil)
    }
    return cleanupFault("CLEAN_UNCONFIRMED", nil)
}
