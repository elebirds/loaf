package run

import (
    "context"
    "crypto/rand"
    "encoding/hex"
    "errors"
    "strings"
    "time"
    "unicode/utf8"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/queue"
    "github.com/elebirds/loaf/internal/ssh"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

// DefaultFailureLogTailLines is automatically fetched for failed/lost runs in JSON responses.
const DefaultFailureLogTailLines = 60
const maxFailureLogTailBytes = 32 * 1024

// RunIndex is the concrete local storage seam consumed by execution.
type RunIndex interface {
    SaveRun(context.Context, task.RunRef) error
    Run(string, string) (task.RunRef, error)
    Runs(string) ([]task.RunRef, error)
}

// MetadataStore persists optional run names and tags.
type MetadataStore interface {
    SaveRunMetadata(context.Context, string, string, task.RunMetadata) error
}

// Remote is the SSH control and observation boundary, independent of rendering.
type Remote interface {
    Control(context.Context, config.Target, string, wire.Request, bool) (*wire.RunRecord, error)
    Observe(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error)
    StatusBatch(context.Context, config.Target, string, wire.Request, bool) (map[string]*wire.RunRecord, map[string]string, error)
    Follow(context.Context, config.Target, string, wire.Request, bool, func(wire.LogEvent) error) error
}

// QueueObserver reads and cancels admission facts for a frozen queued Run.
type QueueObserver interface {
    ObserveQueue(context.Context, task.RunRef, bool) (*queue.Request, error)
    ListQueue(context.Context, []task.RunRef, bool) (map[string]queue.Request, error)
    CancelQueuedRun(context.Context, task.RunRef, bool) (*queue.Request, error)
}

// Service composes existing SSH, native source transfer and private run locators.
type Service struct {
    Index        RunIndex
    Check        sources.Checker
    Runner       func(context.Context, config.Target, string, bool) (string, error)
    Send         sources.Sender
    Remote       Remote
    Queue        QueueObserver
    Metadata     MetadataStore
    Observations ObservationStore
}

// Admission checks the remote queue before any local claim or launch.
type Admission interface {
    QueueTarget(context.Context, task.RunRef, bool) (string, error)
    PrepareQueued(context.Context, task.RunRef, SubmitInput) error
    Enqueue(context.Context, task.RunRef, bool) (View, error)
}

// SubmitInput carries the execution and metadata resolved during local planning.
type SubmitInput struct {
    Admission                Admission
    BeforeLaunch             func(context.Context, task.RunRef) error
    Claim                    func(context.Context, task.RunRef) (task.RunRef, error)
    Project                  config.Project
    Execution                ExecutionSpec
    Target                   string
    Connection               config.Target
    RemoteDir                string
    Plan                     sources.Plan
    Batch                    bool
    Metadata                 task.RunMetadata
    JobKey                   string
    MaxRuntimeMillis         int64
    AutoStop                 bool
    AutoStopDelayMillis      int64
    WebhookURL               string
    WebhookBearer            string
    WebhookAllowInsecureHTTP bool
}

// AutoStopResult records the outcome of an authorized post-run machine stop.
type AutoStopResult struct {
    Target    string `json:"target,omitempty"`
    Instance  string `json:"instance_id,omitempty"`
    Method    string `json:"method"`
    Status    string `json:"status"`
    RequestID string `json:"request_id,omitempty"`
    Error     string `json:"error,omitempty"`
}

// View exposes operational results without leaking private request environments.
type View struct {
    Shutdown         *cloud.ShutdownResult `json:"shutdown,omitempty"`
    ID               string                `json:"run_id"`
    Version          string                `json:"version"`
    JobKey           string                `json:"job_key,omitempty"`
    Name             string                `json:"name,omitempty"`
    Tags             []string              `json:"tags,omitempty"`
    Target           string                `json:"target"`
    RemoteDir        string                `json:"remote_dir"`
    Status           string                `json:"status"`
    Submission       string                `json:"submission,omitempty"`
    QueueRequestID   string                `json:"queue_request_id,omitempty"`
    Queue            *queue.Request        `json:"queue,omitempty"`
    Phase            string                `json:"phase,omitempty"`
    CreatedAt        time.Time             `json:"created_at"`
    CompletedAt      *time.Time            `json:"completed_at,omitempty"`
    DurationMillis   *int64                `json:"duration_millis,omitempty"`
    ExitCode         *int                  `json:"exit_code"`
    Signal           string                `json:"signal,omitempty"`
    Reason           string                `json:"reason,omitempty"`
    QueryError       string                `json:"query_error,omitempty"`
    StateError       string                `json:"state_error,omitempty"`
    Log              *wire.LogChunk        `json:"log,omitempty"`
    LogTail          string                `json:"log_tail,omitempty"`
    Pull             *sources.PullResult   `json:"pull,omitempty"`
    AutoStop         *AutoStopResult       `json:"auto_stop,omitempty"`
    StopGraceMillis  *int64                `json:"stop_grace_millis,omitempty"`
    CleanedAt        *time.Time            `json:"cleaned_at,omitempty"`
    CleanupPending   bool                  `json:"cleanup_pending,omitempty"`
    LastObservation  *task.ObservedRun     `json:"last_observation,omitempty"`
    LastQueryFailure *task.QueryFailure    `json:"last_query_failure,omitempty"`
    ObservedAt       time.Time             `json:"observed_at,omitzero"`
    QueryInterrupted bool                  `json:"query_interrupted,omitempty"`
    Ref              task.RunRef           `json:"-"`
}

func (v View) QueueState() string {
    if v.Queue == nil {
        return ""
    }
    return v.Queue.State
}

func (v View) QueueCanceled() bool {
    if v.Queue != nil {
        return v.Queue.State == "canceled" && v.Queue.AttemptedAt == nil
    }
    return v.QueueRequestID != "" && v.Status == "stopped" && v.Reason == "QUEUE_CANCELED"
}

func (v *View) updateDuration() {
    v.DurationMillis = nil
    end := v.ObservedAt
    if wire.Terminal(v.Status) {
        if v.CompletedAt == nil {
            return
        }
        end = *v.CompletedAt
    }
    if !v.CreatedAt.IsZero() && !end.IsZero() {
        v.DurationMillis = new(max(int64(0), end.Sub(v.CreatedAt).Milliseconds()))
    }
}

func (v *View) markObserved(at time.Time) {
    v.ObservedAt = at
    v.updateDuration()
}

// CapFailureLog bounds the finite run outcome without changing the explicit
// log field or the cursor used by callers of logs.
func (v *View) CapFailureLog() {
    if v.Log != nil && (v.Status == "failed" || v.Status == "lost") {
        chunk := *v.Log
        if text := appendFailureTail("", chunk.Text); text != chunk.Text {
            chunk.Text, chunk.Truncated = text, true
        }
        v.Log, v.LogTail = &chunk, ""
    }
}

// SavedView reports the saved locator without inferring a live state.
func SavedView(ref task.RunRef) View { return view(ref, nil) }

func view(ref task.RunRef, r *wire.RunRecord) View {
    v := View{
        ID:             ref.ID,
        Version:        ref.Version,
        JobKey:         ref.JobKey,
        Name:           ref.Name,
        Tags:           ref.Tags,
        Target:         ref.Target,
        RemoteDir:      ref.RemoteDir,
        CreatedAt:      ref.CreatedAt,
        Status:         "unknown",
        Submission:     ref.Submission,
        QueueRequestID: ref.QueueRequestID,
        Ref:            ref,
    }
    if ref.Submission == "queued" {
        v.Status = "queued"
    }
    if ref.Cleanup != nil {
        summary := ref.Cleanup.Summary
        if summary.Status != "" {
            v.Status, v.Phase = summary.Status, summary.Phase
            if !summary.CreatedAt.IsZero() {
                v.CreatedAt = summary.CreatedAt
            }
            v.CompletedAt, v.ExitCode = summary.CompletedAt, summary.ExitCode
            v.Signal, v.Reason, v.StopGraceMillis = summary.Signal, summary.Reason, summary.StopGraceMillis
        } else if ref.Cleanup.NoStartAt != nil {
            v.Status = "stopped"
            v.Reason = "CANCELED_BEFORE_START"
            v.CompletedAt = ref.Cleanup.NoStartAt
        } else if ref.Cleanup.Forced {
            v.Status = "lost"
            v.Reason = "FORCE_CLEANED"
            v.CompletedAt = ref.Cleanup.CleanedAt
        }
        v.CleanedAt = ref.Cleanup.CleanedAt
        v.CleanupPending = v.CleanedAt == nil
        v.updateDuration()
        return v
    }
    if r != nil {
        v.Status = r.Status
        v.Phase = r.Phase
        if !r.CreatedAt.IsZero() {
            v.CreatedAt = r.CreatedAt
        }
        v.CompletedAt = r.CompletedAt
        v.ExitCode = r.ExitCode
        v.Signal = r.Signal
        v.Reason = r.Reason
        v.StopGraceMillis = r.StopGraceMillis
        if r.SupervisorPID == 0 && !wire.Terminal(r.Status) {
            v.Status = "unknown"
            v.Reason = "SUBMISSION_UNCONFIRMED"
        }
        v.updateDuration()
    }
    return v
}

func refTimestamp(ref task.RunRef) time.Time {
    if ref.AttemptedAt != nil {
        return *ref.AttemptedAt
    }
    return ref.CreatedAt
}

// SyncRun prepares the source before launch or enqueue. Only the invocation
// that saw this failure can report NOT_SUBMITTED. Never infer it from a saved
// preparation or from a later error with the same code.
func (s Service) SyncRun(ctx context.Context, ref task.RunRef, plan sources.Plan, batch bool) (View, error) {
    input := ssh.SyncInput{Root: ref.RemoteDir, ProjectID: ref.ProjectID, RunID: ref.ID, Mode: plan.Policy.Mode, Checksum: plan.Policy.Checksum}
    for _, file := range plan.Files {
        input.Paths = append(input.Paths, file.Path)
    }
    prepared := view(ref, nil)
    _, err := s.Send.Sync(ctx, ref.Connection, ref.Runner, plan.Root, input, batch)
    if err == nil {
        return prepared, nil
    }
    prepared.Reason = "NOT_SUBMITTED"
    var failure *fault.Error
    if errors.As(err, &failure) && failure.Hint == "sync_retry" {
        copy := *failure
        copy.Hint = "run_sync_retry"
        copy.Cause = err
        err = &copy
    }
    return prepared, fault.At(err, "sync")
}

// Submit never retries execution. Lost confirmation is resolved against the
// same already-persisted ID, not by replaying a start request.
func (s Service) Submit(ctx context.Context, in SubmitInput, progress func(string)) (View, error) {
    spec, metadata := in.Execution, in.Metadata
    if (metadata.Name != "" || len(metadata.Tags) > 0) && s.Metadata == nil {
        return View{}, fault.New("BAD_CONFIG", "run_metadata_unavailable", nil)
    }
    req := wire.Request{
        FormatVersion:            wire.FormatVersion,
        Version:                  wire.Version,
        Action:                   "launch",
        ProjectID:                in.Project.ID,
        Args:                     spec.Args,
        Setup:                    spec.Setup,
        Env:                      spec.Env,
        SharedDirs:               spec.SharedDirs,
        Outputs:                  spec.Outputs,
        MaxRuntimeMillis:         in.MaxRuntimeMillis,
        AutoStop:                 in.AutoStop,
        AutoStopDelayMillis:      in.AutoStopDelayMillis,
        WebhookURL:               in.WebhookURL,
        WebhookBearer:            in.WebhookBearer,
        WebhookAllowInsecureHTTP: in.WebhookAllowInsecureHTTP,
    }
    notify := func(stage string) {
        if progress != nil {
            progress(stage)
        }
    }
    notify("checking")
    report, runner, err := s.Preflight(ctx, in.Connection, in.RemoteDir, in.Batch)
    if err != nil {
        return View{}, err
    }
    var id [24]byte
    if _, err := rand.Read(id[:]); err != nil {
        return View{}, err
    }
    ref := task.RunRef{
        ID:         "r_" + hex.EncodeToString(id[:12]),
        ProjectID:  in.Project.ID,
        Target:     in.Target,
        Connection: in.Connection,
        RemoteDir:  report.RemoteDir,
        Runner:     runner,
        Version:    wire.Version,
        JobKey:     in.JobKey,
        Outputs:    spec.Outputs,
        CreatedAt:  time.Now().UTC(),
        Submission: "preparing",
    }
    ref.Name, ref.Tags = metadata.Name, metadata.Tags
    if in.Admission != nil && !report.QueueAbsent {
        ref.QueueTargetID, err = in.Admission.QueueTarget(ctx, ref, in.Batch)
        if err != nil {
            return View{}, err
        }
        if ref.QueueTargetID != "" {
            if in.AutoStop {
                return View{}, fault.Invalid("--auto-stop", "conflicting_arguments", "run_queue_auto_stop_conflict")
            }
            if in.BeforeLaunch != nil {
                return View{}, fault.Invalid("shutdown", "conflicting_arguments", "run_timer_direct")
            }
            ref.QueueRequestID = "q_" + hex.EncodeToString(id[12:])
        }
    }
    if in.Claim != nil {
        claimed, err := in.Claim(ctx, ref)
        if err != nil {
            if claimed.ID != "" {
                return view(claimed, nil), err
            }
            return View{}, err
        }
        if claimed.ID != "" {
            ref = claimed
        }
    } else if err := s.Index.SaveRun(ctx, ref); err != nil {
        return View{}, err
    }
    if metadata.Name != "" || len(metadata.Tags) > 0 {
        if err := s.Metadata.SaveRunMetadata(ctx, ref.ProjectID, ref.ID, metadata); err != nil {
            result := view(ref, nil)
            err = recordStateError(&result, err)
            return result, err
        }
    }
    if ref.QueueRequestID != "" {
        if err := in.Admission.PrepareQueued(ctx, ref, in); err != nil {
            return SavedView(ref), err
        }
    }
    notify("syncing")
    prepared, err := s.SyncRun(ctx, ref, in.Plan, in.Batch)
    if err != nil {
        return prepared, err
    }
    if ref.QueueRequestID != "" {
        return in.Admission.Enqueue(ctx, ref, in.Batch)
    }
    if in.BeforeLaunch != nil {
        if err := in.BeforeLaunch(ctx, ref); err != nil {
            return prepared, err
        }
    }
    now := time.Now().UTC()
    ref.AttemptedAt = &now
    ref.Submission = "uncertain"
    if err := s.Index.SaveRun(ctx, ref); err != nil {
        ref.Submission = "preparing"
        ref.AttemptedAt = nil
        result := view(ref, nil)
        err = recordStateError(&result, err)
        return result, err
    }
    req.RunID = ref.ID
    req.Root = ref.RemoteDir
    req.JobKey = ref.JobKey
    req.Name = metadata.Name
    req.Target = ref.Target
    notify("submitting")
    submitCtx, stop := context.WithTimeout(ctx, 20*time.Second)
    record, err := s.Remote.Control(submitCtx, ref.Connection, ref.Runner, req, in.Batch)
    stop()
    if err != nil {
        var rejected *ssh.RemoteError
        if errors.As(err, &rejected) && definiteRejection(rejected.Code) {
            ref.Submission = "preparing"
            ref.AttemptedAt = nil
            saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
            saveErr := s.Index.SaveRun(saveCtx, ref)
            cancel()
            if saveErr != nil {
                result := view(ref, record)
                saveErr = recordStateError(&result, saveErr)
                return result, saveErr
            }
            return view(ref, record), remoteFault(err)
        }
        recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
        query := request(ref, 0, 0)
        query.Action = "status"
        recovered, recoveryErr := s.Remote.Control(recovery, ref.Connection, ref.Runner, query, true)
        cancel()
        if recoveryErr == nil {
            record = recovered
        }
    }
    if !accepted(ref, record) {
        result := view(ref, record)
        f := fault.New("SUBMISSION_UNKNOWN", "submission_unknown", nil)
        f.Cause = err
        var original *fault.Error
        if errors.As(err, &original) {
            f.Params = original.Params
        }
        f.Hint = "submission_query"
        return result, fault.At(f, "launch")
    }
    ref.Submission = "submitted"
    saved, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
    saveErr := s.Index.SaveRun(saved, ref)
    cancelSave()
    result := view(ref, record)
    saveErr = recordStateError(&result, saveErr)
    return result, saveErr
}

func definiteRejection(code string) bool {
    switch code {
    case "BAD_COMMAND", "BAD_ENV", "BAD_FORMAT", "VERSION_MISMATCH", "UNSAFE_PATH", "PROJECT_MISMATCH", "RUN_NOT_FOUND", "COPY_FAILED", "START_FAILED", "RUN_CLEANED":
        return true
    }
    return false
}

func matching(ref task.RunRef, r *wire.RunRecord) bool {
    if r == nil || r.FormatVersion != wire.FormatVersion || r.Request.Version != ref.Version || r.Request.RunID != ref.ID || r.Request.ProjectID != ref.ProjectID || r.Request.Root != ref.RemoteDir {
        return false
    }
    return ref.QueueRequestID == "" || ref.QueueRequestID == r.Request.QueueRequestID || r.Request.QueueRequestID == "" && r.SupervisorPID == 0 && !wire.Terminal(r.Status) && (r.Phase == "copying" || r.Phase == "prepared")
}

func accepted(ref task.RunRef, r *wire.RunRecord) bool {
    return matching(ref, r) && (ref.QueueRequestID == "" || ref.QueueRequestID == r.Request.QueueRequestID) && (r.SupervisorPID > 0 || wire.Terminal(r.Status) && r.Phase != "copying")
}

func queueAttemptAccepted(ref task.RunRef, r *wire.RunRecord) bool {
    return ref.QueueRequestID != "" && accepted(ref, r) && r.Request.AttemptedAt != nil && !r.Request.AttemptedAt.IsZero()
}

func (s Service) confirmObservation(ctx context.Context, v *View, r *wire.RunRecord) error {
    ref := v.Ref
    queued := queueAttemptAccepted(ref, r)
    if !(ref.Submission == "uncertain" && v.Status != "unknown" && accepted(ref, r) ||
        queued && ref.Submission != "submitted") {
        return nil
    }
    ref.Submission = "submitted"
    if queued {
        ref.AttemptedAt = new(r.Request.AttemptedAt.UTC())
    }
    v.Ref, v.Submission = ref, ref.Submission
    saved, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
    defer cancel()
    return recordStateError(v, s.Index.SaveRun(saved, ref))
}

func request(ref task.RunRef, wait time.Duration, tail int) wire.Request {
    return wire.Request{FormatVersion: wire.FormatVersion, Version: ref.Version, Root: ref.RemoteDir, ProjectID: ref.ProjectID, RunID: ref.ID, WaitMillis: int64((wait + time.Millisecond - 1) / time.Millisecond), Tail: tail}
}

// CancelAutoStop disarms the fallback on the exact runner that accepted the Run.
func (s Service) CancelAutoStop(ctx context.Context, ref task.RunRef, batch bool) error {
    ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
    defer cancel()
    req := request(ref, 0, 0)
    req.Action = wire.ActionCancelAutoStop
    _, err := s.Remote.Control(ctx, ref.Connection, ref.Runner, req, batch)
    return err
}

// CachedTerminalView returns a locally saved terminal outcome if available.
func (s Service) CachedTerminalView(ref task.RunRef) (View, bool) {
    if ref.Cleanup != nil {
        return view(ref, nil), true
    }
    if s.Observations == nil {
        return View{}, false
    }
    obs, err := s.Observations.RunObservation(ref.ProjectID, ref.ID)
    if err != nil || obs.Last == nil || !wire.Terminal(obs.Last.Status) {
        return View{}, false
    }
    v := view(ref, nil)
    v.Status = obs.Last.Status
    v.Phase = obs.Last.Phase
    v.ExitCode = obs.Last.ExitCode
    v.Signal = obs.Last.Signal
    v.Reason = obs.Last.Reason
    v.StopGraceMillis = obs.Last.StopGraceMillis
    v.LogTail = appendFailureTail("", obs.Last.LogTail)
    v.CompletedAt = obs.Last.CompletedAt
    v.markObserved(obs.Last.ObservedAt)
    last := *obs.Last
    last.LogTail = v.LogTail
    v.LastObservation = &last
    v.LastQueryFailure = obs.Failure
    return v, true
}

// Observe queries a bound locator without reading today's target configuration.
func (s Service) Observe(ctx context.Context, ref task.RunRef, wait time.Duration, tail int, batch bool) (View, error) {
    return s.observe(ctx, ref, wait, tail, batch, false, true)
}

// ObserveLifecycle follows admission until there is a Run to observe, a durable
// no-start, or no observation budget left.
func (s Service) ObserveLifecycle(ctx context.Context, ref task.RunRef, wait time.Duration, tail int, batch bool) (View, error) {
    return s.observe(ctx, ref, wait, tail, batch, true, true)
}

// ObserveCached returns locally confirmed terminal outcomes without SSH unless refresh is true.
func (s Service) ObserveCached(ctx context.Context, ref task.RunRef, wait time.Duration, tail int, batch, refresh bool) (View, error) {
    return s.observe(ctx, ref, wait, tail, batch, true, refresh)
}

// awaitDispatch reads the frozen queue request. A reserved slot (even after a
// launch attempt is recorded) is not yet a Run ready for log observation.
// poll=false takes one snapshot; poll=true with no deadline waits until canceled.
func (s Service) awaitDispatch(ctx context.Context, ref task.RunRef, deadline time.Time, poll, batch bool) (View, error) {
    result := view(ref, nil)
    if s.Queue == nil {
        failure := fault.New("SSH_FAILED", "ssh_missing", nil)
        result.QueryError = failure.Code
        return result, failure
    }
    for {
        if ctx.Err() != nil {
            return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
        }
        until := time.Now().Add(20 * time.Second)
        if !deadline.IsZero() && deadline.Before(until) {
            until = deadline
        }
        query, cancel := context.WithDeadline(ctx, until)
        admission, err := s.Queue.ObserveQueue(query, ref, batch)
        waitExpired := query.Err() != nil && until.Equal(deadline)
        cancel()
        if err != nil {
            if ctx.Err() != nil {
                return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
            }
            if waitExpired {
                return result, nil
            }
            if fault.Stage(err) == "local_state" {
                return result, recordStateError(&result, err)
            }
            result.QueryError = errorCode(err)
            return result, err
        }
        if admission == nil {
            failure := fault.New("BAD_RESPONSE", "run_query", nil)
            result.QueryError = failure.Code
            return result, failure
        }
        result = queueSnapshot(ref, admission, time.Now().UTC())
        step := time.Second
        switch admission.State {
        case "queued", "preparing":
        case "dispatching":
            step = 200 * time.Millisecond
        default:
            return result, nil
        }
        if !poll {
            return result, nil
        }
        if !deadline.IsZero() {
            step = min(step, time.Until(deadline))
            if step <= 0 {
                return result, nil
            }
        }
        timer := time.NewTimer(step)
        select {
        case <-ctx.Done():
            timer.Stop()
            return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
        case <-timer.C:
            if !deadline.IsZero() && !time.Now().Before(deadline) {
                return result, nil
            }
        }
    }
}

func queueSnapshot(ref task.RunRef, admission *queue.Request, now time.Time) View {
    v := view(ref, nil)
    v.Queue = admission
    switch admission.State {
    case "queued", "preparing":
        v.Status = admission.State
    case "dispatching":
        v.Status = "queued"
    case "canceled":
        v.Status, v.Reason = "stopped", "QUEUE_CANCELED"
        if !admission.UpdatedAt.IsZero() {
            v.CompletedAt = &admission.UpdatedAt
        }
        v.markObserved(now)
    }
    return v
}

func dispatchReady(admission *queue.Request) bool {
    if admission == nil {
        return false
    }
    if admission.State == "completed" && admission.ReasonCode != "" {
        return true
    }
    if admission.AttemptedAt == nil {
        return false
    }
    switch admission.State {
    case "submitted", "completed", "unconfirmed":
        return true
    }
    return false
}

// A durable queue rejection is a terminal outcome even if dispatch failed
// before it could create the Run record. Other query failures stay pending.
func (s Service) missingQueuedRun(ctx context.Context, ref task.RunRef, admission *queue.Request, err error, batch bool) (View, bool) {
    if ctx.Err() != nil || errorCode(err) != "RUN_NOT_FOUND" || ref.QueueRequestID == "" || s.Queue == nil {
        return View{}, false
    }
    if admission == nil || admission.State != "completed" {
        snapshot, err := s.awaitDispatch(ctx, ref, time.Time{}, false, batch)
        if err != nil {
            return View{}, false
        }
        admission = snapshot.Queue
    }
    return queueRejection(ref, admission, time.Now().UTC())
}

func queueRejection(ref task.RunRef, admission *queue.Request, now time.Time) (View, bool) {
    if admission == nil || admission.State != "completed" || admission.ReasonCode == "" {
        return View{}, false
    }
    result := view(ref, nil)
    result.Queue, result.Status, result.Reason = admission, "failed", admission.ReasonCode
    if !admission.UpdatedAt.IsZero() {
        result.CompletedAt = &admission.UpdatedAt
    }
    result.markObserved(now)
    return result, true
}

func (s Service) observe(ctx context.Context, ref task.RunRef, wait time.Duration, tail int, batch, lifecycle, refresh bool) (result View, resultErr error) {
    var queryErr error
    defer func() {
        if err := s.remember(ctx, ref, result, queryErr); err != nil {
            resultErr = errors.Join(resultErr, recordStateError(&result, err))
        }
    }()
    if err := currentVersion(ref); err != nil {
        return view(ref, nil), err
    }
    if ref.Cleanup != nil {
        return view(ref, nil), nil
    }
    if !refresh && wait == 0 && tail == 0 {
        if cached, ok := s.CachedTerminalView(ref); ok {
            return cached, nil
        }
    }
    bound := ref
    prepared, prepareErr := s.prepareRef(ctx, ref, batch)
    if prepareErr != nil {
        result = view(ref, nil)
        result.QueryError = errorCode(prepareErr)
        queryErr = prepareErr
        return result, prepareErr
    }
    ref = prepared
    remainingWait := wait
    var admission *queue.Request
    if lifecycle && ref.QueueRequestID != "" && ref.Submission != "submitted" {
        deadline := time.Time{}
        if wait > 0 {
            deadline = time.Now().Add(wait)
        }
        var err error
        result, err = s.awaitDispatch(ctx, ref, deadline, wait > 0, batch)
        result.Ref = bound
        if result.QueryError != "" {
            queryErr = err
        }
        admission = result.Queue
        if err != nil || !dispatchReady(admission) {
            return result, err
        }
        if !deadline.IsZero() {
            remainingWait = max(0, time.Until(deadline))
        }
    }
    const maxObserveSlice = 5 * time.Minute
    observeDeadline := time.Time{}
    if remainingWait > maxObserveSlice {
        observeDeadline = time.Now().Add(remainingWait)
    }
    var observed wire.Observation
    var err error
    for {
        sliceWait := remainingWait
        if !observeDeadline.IsZero() {
            sliceWait = max(0, time.Until(observeDeadline))
            if sliceWait > maxObserveSlice {
                sliceWait = maxObserveSlice
            }
        }
        timeout, cancel := context.WithTimeout(ctx, sliceWait+20*time.Second)
        observed, err = s.Remote.Observe(timeout, ref.Connection, ref.Runner, request(ref, sliceWait, tail), batch)
        cancel()
        if err != nil || observed.Record == nil || wire.Terminal(observed.Record.Status) || observed.Record.Status == "unknown" || observeDeadline.IsZero() || !time.Now().Before(observeDeadline) {
            break
        }
    }
    result = view(bound, nil)
    if matching(ref, observed.Record) {
        result = view(bound, observed.Record)
    }
    result.Queue = admission
    if err != nil {
        if lifecycle && observed.Record == nil {
            if failed, ok := s.missingQueuedRun(ctx, ref, admission, err, batch); ok {
                failed.Ref = bound
                return failed, nil
            }
        }
        if ctx.Err() != nil {
            return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
        }
        result.QueryError = errorCode(err)
        queryErr = remoteFault(err)
        return result, queryErr
    }
    if observed.Record != nil && !wire.CompatibleVersion(wire.Version, observed.Record.Request.Version) {
        queryErr = versionMismatch(observed.Record.Request.Version)
        result.QueryError = errorCode(queryErr)
        return result, queryErr
    }
    if !matching(ref, observed.Record) {
        queryErr = fault.New("BAD_RESPONSE", "run_query", nil)
        result.QueryError = errorCode(queryErr)
        return result, queryErr
    }
    result.markObserved(time.Now().UTC())
    if tail > 0 {
        result.Log = &observed.Log
    } else if result.Status == "failed" || result.Status == "lost" {
        result.LogTail = appendFailureTail("", observed.Log.Text)
    }
    saveErr := s.confirmObservation(ctx, &result, observed.Record)
    return result, saveErr
}

func trimTailBytes(s string, maxBytes int) string {
    if maxBytes <= 0 {
        return ""
    }
    if len(s) <= maxBytes {
        return s
    }
    start := len(s) - maxBytes
    for start < len(s) && !utf8.RuneStart(s[start]) {
        start++
    }
    return s[start:]
}

func appendFailureTail(tail, text string) string {
    if text == "" {
        return tail
    }
    tail = trimTailBytes(tail+trimTailBytes(text, maxFailureLogTailBytes), maxFailureLogTailBytes)
    end := len(strings.TrimSuffix(tail, "\n"))
    for range DefaultFailureLogTailLines {
        newline := strings.LastIndexByte(tail[:end], '\n')
        if newline < 0 {
            return strings.Clone(tail)
        }
        end = newline
    }
    return strings.Clone(tail[end+1:])
}

// Follow streams logs for one saved Run after any queue dispatch.
// Canceling or rejecting a chunk only closes the observation.
func (s Service) Follow(ctx context.Context, ref task.RunRef, wait time.Duration, tail int, batch bool, emit func(View, string) error) (last View, resultErr error) {
    var queryErr error
    var streamedTail string
    defer func() {
        snapshot := last
        if last.Status == "failed" || last.Status == "lost" {
            if last.Log == nil || last.Log.Text == "" {
                last.Log = nil
                last.LogTail = streamedTail
            }
            snapshot.Log = nil
            snapshot.LogTail = streamedTail
        }
        if err := s.remember(ctx, ref, snapshot, queryErr); err != nil {
            resultErr = errors.Join(resultErr, recordStateError(&last, err))
        }
    }()
    if err := AvailabilityError(ref); err != nil {
        return view(ref, nil), err
    }
    bound := ref
    prepared, err := s.prepareRef(ctx, ref, batch)
    if err != nil {
        queryErr = err
        last = view(ref, nil)
        last.QueryError = errorCode(err)
        return last, err
    }
    ref = prepared
    last = view(bound, nil)
    emitLog := func(v View, kind string) error {
        if emit == nil {
            return nil
        }
        err := emit(v, kind)
        var known *fault.Error
        if err != nil && !errors.As(err, &known) {
            return fault.Wrap("LOG_CONSUMER_FAILED", "log_consumer_failed", err)
        }
        return err
    }
    var admission *queue.Request
    if s.Queue != nil && ref.QueueRequestID != "" && ref.Submission != "submitted" {
        deadline := time.Time{}
        if wait > 0 {
            deadline = time.Now().Add(wait)
        }
        last, err = s.awaitDispatch(ctx, ref, deadline, true, batch)
        last.Ref = bound
        if last.QueryError != "" {
            queryErr = err
        }
        if err != nil {
            return last, err
        }
        if last.QueueCanceled() {
            return last, emitLog(last, "end")
        }
        admission = last.Queue
        if !dispatchReady(admission) {
            return last, nil
        }
        if !deadline.IsZero() {
            // A zero-ms Follow means unbounded, not a final snapshot.
            wait = max(time.Millisecond, time.Until(deadline))
        }
    }
    req := request(ref, wait, tail)
    var localErr error
    err = s.Remote.Follow(ctx, ref.Connection, ref.Runner, req, batch, func(event wire.LogEvent) error {
        if event.Record != nil && !wire.CompatibleVersion(wire.Version, event.Record.Request.Version) {
            return versionMismatch(event.Record.Request.Version)
        }
        if !matching(ref, event.Record) {
            return errors.New("BAD_RESPONSE")
        }
        next := view(bound, event.Record)
        next.Queue = admission
        next.Log = &event.Log
        next.markObserved(time.Now().UTC())
        streamedTail = appendFailureTail(streamedTail, event.Log.Text)
        saveErr := s.confirmObservation(ctx, &next, event.Record)
        bound = next.Ref
        consumedLog := last.Log
        last = next
        last.Log = consumedLog
        if saveErr != nil {
            localErr = saveErr
            return localErr
        }
        if localErr = emitLog(next, event.Type); localErr != nil {
            return localErr
        }
        last = next
        return nil
    })
    if localErr != nil {
        return last, localErr
    }
    if err == nil {
        return last, nil
    }
    if last.ObservedAt.IsZero() {
        if failed, ok := s.missingQueuedRun(ctx, ref, admission, err, batch); ok {
            failed.Ref = bound
            return failed, emitLog(failed, "end")
        }
    }
    if ctx.Err() != nil {
        return last, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
    }
    queryErr = remoteFault(err)
    last.QueryError = errorCode(queryErr)
    return last, queryErr
}

func errorCode(err error) string {
    var remote *ssh.RemoteError
    if errors.As(err, &remote) {
        return remote.Code
    }
    var f *fault.Error
    if errors.As(err, &f) {
        return f.Code
    }
    return "QUERY_FAILED"
}

func remoteFault(err error) error {
    var f *fault.Error
    if errors.As(err, &f) {
        return err
    }
    code := errorCode(err)
    switch code {
    case "VERSION_MISMATCH":
        return versionMismatch("unknown")
    case "PROJECT_MISMATCH":
        f = fault.Wrap(code, "sync_mismatch", err)
        f.Hint = "run_mismatch_hint"
        return f
    }
    f = fault.Wrap(code, "run_query", err)
    f.Hint = "run_query_hint"
    return f
}

// CheckShutdown asks the original runner about its own boot, run and machine.
func (s Service) CheckShutdown(ctx context.Context, ref task.RunRef, batch bool) error {
    if ref.Cleanup != nil || s.Remote == nil {
        return fault.New("SHUTDOWN_UNVERIFIED", "cloud_shutdown_unverified", nil)
    }
    req := request(ref, 0, 0)
    req.Action = wire.ActionCheckShutdown
    r, err := s.Remote.Control(ctx, ref.Connection, ref.Runner, req, batch)
    if err != nil {
        switch code := errorCode(err); code {
        case "RUN_NOT_ELIGIBLE":
            return fault.New(code, "cloud_run_ineligible", map[string]any{"ID": ref.ID})
        case "RUN_BOOT_CHANGED":
            return fault.New(code, "cloud_run_boot", nil)
        case "MACHINE_NOT_IDLE":
            return fault.New(code, "cloud_machine_busy", nil)
        }
    }
    if err != nil || r == nil || r.Request.RunID != ref.ID || r.Request.ProjectID != ref.ProjectID || !wire.AutoStopEligible(r.Status, r.Reason) {
        return fault.Wrap("SHUTDOWN_UNVERIFIED", "cloud_shutdown_unverified", err)
    }
    return nil
}

// CheckIdle uses a run's saved helper when available. A standalone machine
// operation (such as restart) has no run and must prepare its own helper.
func (s *Service) CheckIdle(ctx context.Context, target config.Target, runner string, batch bool) error {
    if s == nil || s.Remote == nil || (runner == "" && s.Runner == nil) {
        return fault.New("SHUTDOWN_UNVERIFIED", "cloud_shutdown_unverified", nil)
    }
    bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
    defer cancel()
    var err error
    if runner == "" {
        runner, err = s.Runner(bounded, target, "", batch)
    }
    if err == nil {
        _, err = s.Remote.Control(bounded, target, runner, wire.Request{Action: wire.ActionCheckIdle, Version: wire.Version, FormatVersion: wire.FormatVersion}, batch)
    }
    if err != nil {
        if errorCode(err) == "MACHINE_NOT_IDLE" {
            return fault.New("MACHINE_NOT_IDLE", "cloud_machine_busy", nil)
        }
        return fault.Wrap("SHUTDOWN_UNVERIFIED", "cloud_shutdown_unverified", err)
    }
    return nil
}
