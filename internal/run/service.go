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
    "github.com/elebirds/loaf/internal/webhook"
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

// Remote is the SSH control and observation boundary, independent of rendering.
type Remote interface {
    Control(context.Context, config.Target, string, wire.Request, bool) (*wire.RunRecord, error)
    Observe(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error)
    Follow(context.Context, config.Target, string, wire.Request, bool, func(wire.LogEvent) error) error
}

// QueueObserver reads and cancels admission facts for a frozen queued Run.
type QueueObserver interface {
    ObserveQueue(context.Context, task.RunRef, time.Duration, bool) (*queue.Request, error)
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
    Observations ObservationStore
}

// Admission checks the remote queue before any local claim or launch.
type Admission interface {
    QueueTarget(context.Context, task.RunRef, bool) (string, error)
    Enqueue(context.Context, task.RunRef, wire.Request, *int, bool) (View, error)
}

// SubmitInput carries the execution and metadata resolved during local planning.
type SubmitInput struct {
    Admission           Admission
    BeforeLaunch        func(context.Context, task.RunRef) error
    Project             config.Project
    Execution           ExecutionSpec
    Target              string
    Connection          config.Target
    OnRun               *task.RunRef
    Plan                sources.Plan
    Push                bool
    Batch               bool
    JobKey              string
    Priority            *int
    MaxRuntimeMillis    int64
    AutoStop            bool
    AutoStopDelayMillis int64
    Webhook             webhook.Config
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
    TimedOut         *bool                 `json:"timed_out,omitempty"`
    Shutdown         *cloud.ShutdownResult `json:"shutdown,omitempty"`
    ID               string                `json:"run_id"`
    Version          string                `json:"version"`
    JobKey           string                `json:"job_key,omitempty"`
    Target           string                `json:"target"`
    RemoteDir        string                `json:"remote_dir"`
    WorkDir          string                `json:"work_dir,omitempty"`
    Status           string                `json:"status"`
    Submission       string                `json:"submission,omitempty"`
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
    LastQueryFailure *task.QueryFailure    `json:"last_query_failure,omitempty"`
    ObservedAt       time.Time             `json:"observed_at,omitzero"`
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
    return v.Status == "stopped" && v.Reason == "QUEUE_CANCELED"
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

// SavedView reports the saved locator without inferring a live state.
func SavedView(ref task.RunRef) View { return view(ref, nil) }

func view(ref task.RunRef, r *wire.RunRecord) View {
    v := View{
        ID:         ref.ID,
        Version:    ref.Version,
        JobKey:     ref.JobKey,
        Target:     ref.Target,
        RemoteDir:  ref.RemoteDir,
        WorkDir:    ref.WorkDir(),
        CreatedAt:  ref.CreatedAt,
        Status:     "unknown",
        Submission: ref.Submission,
        Ref:        ref,
    }
    if ref.Submission == "queued" {
        v.Status = "queued"
    } else if ref.Submission == "not_submitted" && ref.Cleanup == nil {
        v.Reason = "NOT_SUBMITTED"
    }
    if ref.Cleanup != nil {
        summary := ref.Cleanup.Summary
        if summary.Valid() {
            v.Status, v.Phase, v.CreatedAt = summary.Status, summary.Phase, summary.CreatedAt
            v.CompletedAt, v.ExitCode = summary.CompletedAt, summary.ExitCode
            v.Signal, v.Reason, v.StopGraceMillis = summary.Signal, summary.Reason, summary.StopGraceMillis
        } else if ref.Cleanup.CleanedAt == nil {
            v.Status = "unknown"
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

// Only the sender that failed before launch or enqueue can retire the claim.
func (s Service) syncRun(ctx context.Context, ref task.RunRef, in SubmitInput) (View, error) {
    plan := in.Plan
    input := ssh.SyncInput{Root: ref.RemoteDir, ProjectID: ref.ProjectID, RunID: ref.ID, Checksum: plan.Policy.Checksum, Push: in.Push}
    for _, file := range plan.Files {
        input.Paths = append(input.Paths, file.Path)
    }
    _, err := s.Send.Sync(ctx, ref.Connection, ref.Runner, plan.Root, input, in.Batch)
    if err == nil {
        return view(ref, nil), nil
    }
    ref.Submission = "not_submitted"
    prepared := view(ref, nil)
    save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
    defer cancel()
    saveErr := recordStateError(&prepared, s.Index.SaveRun(save, ref))
    var failure *fault.Error
    if errors.As(err, &failure) && failure.Hint == "sync_retry" {
        copy := *failure
        copy.Hint = "run_sync_retry"
        copy.Cause = err
        err = &copy
    }
    return prepared, errors.Join(fault.At(err, "sync"), saveErr)
}

// Submit never retries execution. Lost confirmation is resolved against the
// same already-persisted ID, not by replaying a start request.
func (s Service) Submit(ctx context.Context, in SubmitInput, progress func(string)) (View, error) {
    spec := in.Execution
    req := wire.Request{
        FormatVersion:            wire.FormatVersion,
        Version:                  wire.Version,
        Action:                   "launch",
        ProjectID:                in.Project.ID,
        Args:                     spec.Args,
        Env:                      spec.Env,
        SharedDirs:               spec.SharedDirs,
        Outputs:                  spec.Outputs,
        MaxRuntimeMillis:         in.MaxRuntimeMillis,
        AutoStop:                 in.AutoStop,
        AutoStopDelayMillis:      in.AutoStopDelayMillis,
        WebhookURL:               in.Webhook.URL,
        WebhookBearer:            in.Webhook.BearerToken,
        WebhookAllowInsecureHTTP: in.Webhook.AllowInsecureHTTP,
    }
    notify := func(stage string) {
        if progress != nil {
            progress(stage)
        }
    }
    notify("checking")
    report, runner, err := s.Preflight(ctx, in.Connection, in.Project.RemoteDir(in.Connection.RemoteBase), in.Batch)
    if err != nil {
        return View{}, err
    }
    if original := in.OnRun; original != nil {
        // A saved SSH alias can now resolve to another host. Verify the original
        // record on this connection before sending source or claiming a new ID.
        if s.Remote == nil {
            return View{}, fault.New("SSH_FAILED", "ssh_missing", nil)
        }
        check, cancel := context.WithTimeout(ctx, 20*time.Second)
        query := request(*original, 0, nil)
        query.Action = "status"
        record, err := s.Remote.Control(check, in.Connection, runner, query, in.Batch)
        cancel()
        if err != nil || !matching(*original, record) {
            code := "RUN_BINDING_MISMATCH"
            if err != nil {
                code = errorCode(err)
            }
            failure := fault.Wrap(code, "run_binding_mismatch", err)
            failure.Params = map[string]any{"ID": original.ID}
            return View{}, fault.At(failure, "preflight")
        }
    }
    var id [12]byte
    if _, err := rand.Read(id[:]); err != nil {
        return View{}, err
    }
    ref := task.RunRef{
        ID:         "r_" + hex.EncodeToString(id[:]),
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
    if in.Admission != nil && !report.QueueAbsent {
        ref.QueueTargetID, err = in.Admission.QueueTarget(ctx, ref, in.Batch)
        if err != nil {
            return View{}, err
        }
        if ref.QueueTargetID != "" {
            if _, explicit := req.Env["CUDA_VISIBLE_DEVICES"]; explicit {
                return View{}, fault.Invalid("CUDA_VISIBLE_DEVICES", "conflicting_arguments", "queue_gpu_override")
            }
            if in.AutoStop {
                return View{}, fault.Invalid("--auto-stop", "conflicting_arguments", "run_queue_auto_stop_conflict")
            }
            if in.BeforeLaunch != nil {
                return View{}, fault.Invalid("shutdown", "conflicting_arguments", "run_timer_direct")
            }
        }
    }
    if in.Priority != nil && ref.QueueTargetID == "" {
        return View{}, fault.Invalid("--priority", "invalid_value", "run_priority_requires_queue")
    }
    if err := s.Index.SaveRun(ctx, ref); err != nil {
        var f *fault.Error
        if errors.As(err, &f) && f.Code == "JOB_KEY_EXISTS" {
            // Another submitter won the key between planning and the insert.
            id, _ := f.Params["RunID"].(string)
            if existing, lookupErr := s.Index.Run(ref.ProjectID, id); lookupErr == nil {
                return s.JobKeyConflict(existing)
            }
        }
        return View{}, err
    }
    req.RunID, req.Root = ref.ID, ref.RemoteDir
    req.JobKey, req.Target = ref.JobKey, ref.Target
    notify("syncing")
    prepared, err := s.syncRun(ctx, ref, in)
    if err != nil {
        return prepared, err
    }
    if ref.QueueTargetID != "" {
        return in.Admission.Enqueue(ctx, ref, req, in.Priority, in.Batch)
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
        query := request(ref, 0, nil)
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
    return ref.QueueTargetID == r.Request.QueueTargetID || r.Request.QueueTargetID == "" && !wire.Terminal(r.Status) && r.PreparationOnly()
}

func accepted(ref task.RunRef, r *wire.RunRecord) bool {
    return matching(ref, r) && ref.QueueTargetID == r.Request.QueueTargetID && (r.SupervisorPID > 0 || wire.Terminal(r.Status) && r.Phase != "copying")
}

func queueAttemptAccepted(ref task.RunRef, r *wire.RunRecord) bool {
    return ref.QueueTargetID != "" && accepted(ref, r) && r.Request.AttemptedAt != nil && !r.Request.AttemptedAt.IsZero()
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

func request(ref task.RunRef, wait time.Duration, tail *int) wire.Request {
    return wire.Request{FormatVersion: wire.FormatVersion, Version: ref.Version, Root: ref.RemoteDir, ProjectID: ref.ProjectID, RunID: ref.ID, WaitMillis: int64((wait + time.Millisecond - 1) / time.Millisecond), Tail: tail}
}

// CancelAutoStop disarms the fallback on the exact runner that accepted the Run.
func (s Service) CancelAutoStop(ctx context.Context, ref task.RunRef, batch bool) error {
    ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
    defer cancel()
    req := request(ref, 0, nil)
    req.Action = wire.ActionCancelAutoStop
    _, err := s.Remote.Control(ctx, ref.Connection, ref.Runner, req, batch)
    return err
}

// Observe queries a bound locator without reading today's target configuration.
func (s Service) Observe(ctx context.Context, ref task.RunRef, wait time.Duration, tail int, batch bool) (View, error) {
    if tail == 0 {
        return s.observe(ctx, ref, wait, nil, batch, false, true)
    }
    return s.observe(ctx, ref, wait, &tail, batch, false, true)
}

// ObserveLifecycle requests a finite log tail, including an explicit zero.
func (s Service) ObserveLifecycle(ctx context.Context, ref task.RunRef, wait time.Duration, tail int, batch bool) (View, error) {
    return s.observe(ctx, ref, wait, &tail, batch, true, true)
}

// ObserveCached returns locally confirmed terminal outcomes without SSH unless refresh is true.
func (s Service) ObserveCached(ctx context.Context, ref task.RunRef, wait time.Duration, batch, refresh bool) (View, error) {
    return s.observe(ctx, ref, wait, nil, batch, true, refresh)
}

// awaitDispatch asks the remote runner to wait in bounded slices. A reserved
// slot alone does not establish that the Supervisor accepted the Run.
func (s Service) awaitDispatch(ctx context.Context, ref task.RunRef, deadline time.Time, follow, batch bool) (View, error) {
    result := view(ref, nil)
    if s.Queue == nil {
        failure := fault.New("SSH_FAILED", "ssh_missing", nil)
        result.QueryError = failure.Code
        return result, failure
    }
    for {
        wait := time.Duration(0)
        if follow {
            wait = maxObserveSlice
            if !deadline.IsZero() {
                wait = min(wait, max(0, time.Until(deadline)))
            }
        }
        admission, err := s.Queue.ObserveQueue(ctx, ref, wait, batch)
        if ctx.Err() != nil {
            return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
        }
        if err != nil {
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
        if wait < maxObserveSlice || !deadline.IsZero() && !time.Now().Before(deadline) ||
            (admission.State != "queued" && admission.State != "dispatching") {
            return result, nil
        }
    }
}

func queueSnapshot(ref task.RunRef, admission *queue.Request, now time.Time) View {
    v := view(ref, nil)
    v.Queue = admission
    switch admission.State {
    case "queued":
        v.Status = admission.State
    case "dispatching":
        v.Status = "queued"
    case "canceled":
        v.Status, v.Reason = "stopped", "QUEUE_CANCELED"
        if admission.UpdatedAt.IsZero() {
            v.CompletedAt = &now
        } else {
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
    if ctx.Err() != nil || errorCode(err) != "RUN_NOT_FOUND" || ref.QueueTargetID == "" || s.Queue == nil {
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

// A rejected dispatch can leave its original source copy behind. An actual
// execution (including a lost or stopped process) owns its own outcome.
func observedView(ref task.RunRef, record *wire.RunRecord, admission *queue.Request) View {
    if record.PreparationOnly() && !wire.Terminal(record.Status) {
        if failed, ok := queueRejection(ref, admission, time.Now().UTC()); ok {
            return failed
        }
    }
    result := view(ref, record)
    result.Queue = admission
    return result
}

func (s Service) observe(ctx context.Context, ref task.RunRef, wait time.Duration, tail *int, batch, lifecycle, refresh bool) (result View, resultErr error) {
    if err := currentVersion(ref); err != nil {
        return view(ref, nil), err
    }
    if ref.Cleanup != nil || ref.Submission == "not_submitted" {
        return view(ref, nil), nil
    }
    if !refresh && tail == nil {
        if cached, err := s.localView(ref); err == nil && wire.Terminal(cached.Status) {
            return cached, nil
        }
    }
    var queryErr error
    defer func() {
        if err := s.remember(ctx, ref, result, queryErr); err != nil {
            resultErr = errors.Join(resultErr, recordStateError(&result, err))
        }
    }()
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
    if lifecycle && ref.QueueTargetID != "" && ref.Submission != "submitted" {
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
        if admission.State == "completed" {
            remainingWait = 0
        } else if !deadline.IsZero() {
            remainingWait = max(0, time.Until(deadline))
        }
    }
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
    if matching(ref, observed.Record) {
        result = observedView(bound, observed.Record, admission)
    } else {
        result = view(bound, nil)
        result.Queue = admission
    }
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
    if tail != nil {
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
func (s Service) Follow(ctx context.Context, ref task.RunRef, tail int, batch bool, emit func(View, string) error) (last View, resultErr error) {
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
    if s.Queue != nil && ref.QueueTargetID != "" && ref.Submission != "submitted" {
        last, err = s.awaitDispatch(ctx, ref, time.Time{}, true, batch)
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
    }
    req := request(ref, 0, &tail)
    var localErr error
    err = s.Remote.Follow(ctx, ref.Connection, ref.Runner, req, batch, func(event wire.LogEvent) error {
        if event.Record != nil && !wire.CompatibleVersion(wire.Version, event.Record.Request.Version) {
            return versionMismatch(event.Record.Request.Version)
        }
        if !matching(ref, event.Record) {
            return errors.New("BAD_RESPONSE")
        }
        next := observedView(bound, event.Record, admission)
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
    req := request(ref, 0, nil)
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
