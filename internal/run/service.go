package run

import (
    "context"
    "crypto/rand"
    "encoding/hex"
    "errors"
    "time"
    "unicode/utf8"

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

// RunIndex is the concrete local storage seam consumed by execution.
type RunIndex interface {
    SaveRun(context.Context, task.RunRef) error
    Run(string, string) (task.RunRef, error)
    Runs(string) ([]task.RunRef, error)
}

// MetadataStore persists optional run names and tags.
type MetadataStore interface {
    RunMetadata(string, string) (task.RunMetadata, error)
    SaveRunMetadata(context.Context, string, string, task.RunMetadata) error
}

// Remote is the SSH control and observation boundary, independent of rendering.
type Remote interface {
    Control(context.Context, config.Target, string, wire.Request, bool) (*wire.RunRecord, error)
    Observe(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error)
    Follow(context.Context, config.Target, string, wire.Request, bool, func(wire.LogEvent) error) error
}

// BatchRemote is an optional fast-path interface for multi-run status queries.
type BatchRemote interface {
    StatusBatch(context.Context, config.Target, string, wire.Request, bool) (map[string]*wire.RunRecord, map[string]string, error)
}

// QueueObserver reads and cancels admission facts for a frozen queued Run.
type QueueObserver interface {
    ObserveQueue(context.Context, task.RunRef, bool) (*queue.Request, error)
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

// SubmitInput freezes one project's explicit execution inputs.
type SubmitInput struct {
    Claim                    func(context.Context, task.RunRef) (task.RunRef, error)
    Project                  config.Project
    File                     config.ProjectFile
    Target                   string
    Connection               config.Target
    RemoteDir                string
    Plan                     sources.Plan
    Args                     []string
    Batch                    bool
    Metadata                 task.RunMetadata
    AutoStop                 bool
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
    ID               string              `json:"run_id"`
    Version          string              `json:"version"`
    JobKey           string              `json:"job_key,omitempty"`
    Name             string              `json:"name,omitempty"`
    Tags             []string            `json:"tags,omitempty"`
    Target           string              `json:"target"`
    RemoteDir        string              `json:"remote_dir"`
    Status           string              `json:"status"`
    Submission       string              `json:"submission,omitempty"`
    QueueRequestID   string              `json:"queue_request_id,omitempty"`
    Queue            *queue.Request      `json:"queue,omitempty"`
    Phase            string              `json:"phase,omitempty"`
    CreatedAt        time.Time           `json:"created_at"`
    CompletedAt      *time.Time          `json:"completed_at,omitempty"`
    ExitCode         *int                `json:"exit_code"`
    Signal           string              `json:"signal,omitempty"`
    Reason           string              `json:"reason,omitempty"`
    QueryError       string              `json:"query_error,omitempty"`
    StateError       string              `json:"state_error,omitempty"`
    Log              *wire.LogChunk      `json:"log,omitempty"`
    LogTail          string              `json:"log_tail,omitempty"`
    Pull             *sources.PullResult `json:"pull,omitempty"`
    AutoStop         *AutoStopResult     `json:"auto_stop,omitempty"`
    StopGraceMillis  *int64              `json:"stop_grace_millis,omitempty"`
    CleanedAt        *time.Time          `json:"cleaned_at,omitempty"`
    CleanupPending   bool                `json:"cleanup_pending,omitempty"`
    LastObservation  *task.ObservedRun   `json:"last_observation,omitempty"`
    LastQueryFailure *task.QueryFailure  `json:"last_query_failure,omitempty"`
    ObservedAt       time.Time           `json:"observed_at,omitzero"`
    QueryInterrupted bool                `json:"query_interrupted,omitempty"`
    Ref              task.RunRef         `json:"-"`
}

func (v View) QueueState() string {
    if v.Queue == nil {
        return ""
    }
    return v.Queue.State
}

func (v View) QueueCanceled() bool {
    return v.Queue != nil && v.Queue.State == "canceled" && v.Queue.AttemptedAt == nil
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
        return v
    }
    if r != nil {
        v.Status = r.Status
        v.Phase = r.Phase
        v.CreatedAt = r.CreatedAt
        v.CompletedAt = r.CompletedAt
        v.ExitCode = r.ExitCode
        v.Signal = r.Signal
        v.Reason = r.Reason
        v.StopGraceMillis = r.StopGraceMillis
        if r.SupervisorPID == 0 && !wire.Terminal(r.Status) {
            v.Status = "unknown"
            v.Reason = "SUBMISSION_UNCONFIRMED"
        }
    }
    return v
}

func refTimestamp(ref task.RunRef) time.Time {
    if ref.AttemptedAt != nil {
        return *ref.AttemptedAt
    }
    return ref.CreatedAt
}

// Submit never retries execution. Lost confirmation is resolved against the
// same already-persisted ID, not by replaying a start request.
func (s Service) Submit(ctx context.Context, in SubmitInput, progress func(string)) (View, error) {
    metadata, err := task.NormalizeRunMetadata(in.Metadata)
    if err != nil {
        return View{}, err
    }
    if (metadata.Name != "" || len(metadata.Tags) > 0) && s.Metadata == nil {
        return View{}, fault.New("BAD_CONFIG", "run_metadata_unavailable", nil)
    }
    spec, err := ResolveExecution(in.File, in.Args)
    if err != nil {
        return View{}, err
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
        AutoStop:                 in.AutoStop,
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
    preflight, cancel := context.WithTimeout(ctx, 30*time.Second)
    report, err := s.Check.Check(preflight, in.Connection, in.RemoteDir, in.Batch)
    if err != nil {
        cancel()
        return View{}, err
    }
    runner, err := s.Runner(preflight, in.Connection, report.Arch, in.Batch)
    cancel()
    if err != nil {
        return View{}, err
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
        Outputs:    spec.Outputs,
        CreatedAt:  time.Now().UTC(),
        Submission: "preparing",
    }
    ref.Name, ref.Tags = metadata.Name, metadata.Tags
    if in.Claim != nil {
        claimed, err := in.Claim(ctx, ref)
        if err != nil {
            if claimed.ID != "" {
                claimed, _ = s.describe(claimed)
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
    input := ssh.SyncInput{Root: ref.RemoteDir, ProjectID: ref.ProjectID, RunID: ref.ID, Mode: in.Plan.Policy.Mode, Checksum: in.Plan.Policy.Checksum}
    for _, file := range in.Plan.Files {
        input.Paths = append(input.Paths, file.Path)
    }
    notify("syncing")
    if _, err := s.Send.Sync(ctx, in.Connection, runner, in.Plan.Root, input, in.Batch); err != nil {
        var failure *fault.Error
        if errors.As(err, &failure) && failure.Hint == "sync_retry" {
            copy := *failure
            copy.Hint = "run_sync_retry"
            err = &copy
        }
        return view(ref, nil), err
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
        query := req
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

// Select resolves an ID only within the current project. Ambiguity never falls
// back to an older, successful run.
func (s Service) Select(projectID, id string) (task.RunRef, error) {
    if id != "" {
        ref, err := s.Index.Run(projectID, id)
        if err != nil {
            return task.RunRef{}, err
        }
        return s.describe(ref)
    }
    refs, err := s.Index.Runs(projectID)
    if err != nil {
        return task.RunRef{}, err
    }
    if len(refs) == 0 {
        return task.RunRef{}, fault.New("RUN_NOT_FOUND", "run_not_found", nil)
    }
    if len(refs) > 1 && refTimestamp(refs[0]).Equal(refTimestamp(refs[1])) {
        return task.RunRef{}, fault.New("RUN_AMBIGUOUS", "run_ambiguous", nil)
    }
    return s.describe(refs[0])
}

func (s Service) describe(ref task.RunRef) (task.RunRef, error) {
    if s.Metadata != nil && ref.Name == "" && len(ref.Tags) == 0 {
        m, err := s.Metadata.RunMetadata(ref.ProjectID, ref.ID)
        if err != nil {
            return ref, err
        }
        ref.Name, ref.Tags = m.Name, m.Tags
    }
    return ref, nil
}

func request(ref task.RunRef, wait time.Duration, tail int) wire.Request {
    return wire.Request{FormatVersion: wire.FormatVersion, Version: ref.Version, Root: ref.RemoteDir, ProjectID: ref.ProjectID, RunID: ref.ID, WaitMillis: int64((wait + time.Millisecond - 1) / time.Millisecond), Tail: tail}
}

// cachedTerminalView returns a locally saved terminal outcome if available.
func (s Service) cachedTerminalView(ref task.RunRef) (View, bool) {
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
    v.LogTail = obs.Last.LogTail
    v.CompletedAt = obs.Last.CompletedAt
    v.ObservedAt = obs.Last.ObservedAt
    v.LastObservation = obs.Last
    v.LastQueryFailure = obs.Failure
    return v, true
}

// Observe queries a bound locator without reading today's target configuration.
func (s Service) Observe(ctx context.Context, ref task.RunRef, wait time.Duration, tail int, batch bool) (View, error) {
    return s.observe(ctx, ref, wait, tail, batch, false, true)
}

// ObserveLifecycle follows admission (including waiting while queued) until there is a Run
// to observe or a durable no-start. When refresh is false, confirmed local terminal results
// are returned without contacting old/stopped machines.
func (s Service) ObserveLifecycle(ctx context.Context, ref task.RunRef, wait time.Duration, tail int, batch bool) (View, error) {
    return s.observe(ctx, ref, wait, tail, batch, true, true)
}

// ObserveCached returns locally confirmed terminal outcomes without SSH unless refresh is true.
func (s Service) ObserveCached(ctx context.Context, ref task.RunRef, wait time.Duration, tail int, batch, refresh bool) (View, error) {
    return s.observe(ctx, ref, wait, tail, batch, true, refresh)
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
        if cached, ok := s.cachedTerminalView(ref); ok {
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
        for {
            result = view(bound, nil)
            reqTimeout, cancel := context.WithTimeout(ctx, 20*time.Second)
            var err error
            if s.Queue == nil {
                err = fault.New("SSH_FAILED", "ssh_missing", nil)
            } else {
                admission, err = s.Queue.ObserveQueue(reqTimeout, ref, batch)
            }
            cancel()
            if err != nil {
                if ctx.Err() != nil {
                    return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
                }
                if fault.Stage(err) == "local_state" {
                    return result, recordStateError(&result, err)
                }
                queryErr = err
                result.QueryError = errorCode(err)
                return result, err
            }
            result.Queue = admission
            if admission.State == "queued" || admission.State == "preparing" {
                result.Status = admission.State
            } else if admission.State == "canceled" {
                result.Status = "stopped"
                result.Reason = "QUEUE_CANCELED"
            }
            if admission.AttemptedAt != nil || admission.State == "canceled" {
                break
            }
            if deadline.IsZero() || !time.Now().Before(deadline) {
                return result, nil
            }
            step := min(time.Second, time.Until(deadline))
            timer := time.NewTimer(step)
            select {
            case <-ctx.Done():
                timer.Stop()
                return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
            case <-timer.C:
            }
        }
        if admission != nil && admission.AttemptedAt == nil {
            return result, nil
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
    result.ObservedAt = time.Now().UTC()
    if tail > 0 {
        result.Log = &observed.Log
    }
    if (result.Status == "failed" || result.Status == "lost") && observed.Log.Text != "" {
        result.LogTail = trimTailBytes(observed.Log.Text, 32*1024)
    }
    queueAccepted := ref.QueueRequestID != "" && accepted(ref, observed.Record) && observed.Record.Request.AttemptedAt != nil && !observed.Record.Request.AttemptedAt.IsZero()
    if ref.Submission == "uncertain" && result.Status != "unknown" && accepted(ref, observed.Record) || queueAccepted && (ref.Submission == "preparing" || ref.Submission == "queued" || ref.Submission == "uncertain") {
        bound.Submission = "submitted"
        if queueAccepted {
            attempted := observed.Record.Request.AttemptedAt.UTC()
            bound.AttemptedAt = &attempted
        }
        result.Ref = bound
        result.Submission = bound.Submission
        saved, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
        saveErr := s.Index.SaveRun(saved, bound)
        cancelSave()
        if saveErr != nil {
            saveErr = recordStateError(&result, saveErr)
            return result, saveErr
        }
    }
    return result, nil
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

// Follow observes one run over one SSH connection; callback errors only close it.
func (s Service) Follow(ctx context.Context, ref task.RunRef, wait time.Duration, tail int, batch bool, emit func(View, string) error) (last View, resultErr error) {
    var queryErr error
    defer func() {
        if err := s.remember(ctx, ref, last, queryErr); err != nil {
            resultErr = errors.Join(resultErr, recordStateError(&last, err))
        }
    }()
    if err := AvailabilityError(ref); err != nil {
        return view(ref, nil), err
    }
    req := request(ref, wait, tail)
    bound := ref
    prepared, err := s.prepareRef(ctx, ref, batch)
    if err != nil {
        queryErr = err
        last = view(ref, nil)
        last.QueryError = errorCode(err)
        return last, err
    }
    ref = prepared
    last = view(ref, nil)
    var localErr error
    err = s.Remote.Follow(ctx, ref.Connection, ref.Runner, req, batch, func(event wire.LogEvent) error {
        if event.Record != nil && !wire.CompatibleVersion(wire.Version, event.Record.Request.Version) {
            return versionMismatch(event.Record.Request.Version)
        }
        if !matching(ref, event.Record) {
            return errors.New("BAD_RESPONSE")
        }
        next := view(ref, event.Record)
        next.Log = &event.Log
        next.ObservedAt = time.Now().UTC()
        queueAccepted := ref.QueueRequestID != "" && accepted(ref, event.Record) && event.Record.Request.AttemptedAt != nil && !event.Record.Request.AttemptedAt.IsZero()
        confirm := ref.Submission == "uncertain" && next.Status != "unknown" && accepted(ref, event.Record) || queueAccepted && (ref.Submission == "preparing" || ref.Submission == "queued" || ref.Submission == "uncertain")
        if confirm {
            bound.Submission, ref.Submission = "submitted", "submitted"
            if queueAccepted {
                attempted := event.Record.Request.AttemptedAt.UTC()
                bound.AttemptedAt, ref.AttemptedAt = &attempted, &attempted
            }
            next.Submission, next.Ref = "submitted", bound
        }
        consumedLog := last.Log
        last = next
        last.Log = consumedLog
        if confirm {
            saved, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
            saveErr := s.Index.SaveRun(saved, bound)
            cancelSave()
            if saveErr != nil {
                localErr = recordStateError(&last, saveErr)
                return localErr
            }
        }
        if emit != nil {
            if err := emit(next, event.Type); err != nil {
                var known *fault.Error
                localErr = err
                if !errors.As(err, &known) {
                    localErr = fault.Wrap("LOG_CONSUMER_FAILED", "log_consumer_failed", err)
                }
                return localErr
            }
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
    if errorCode(err) == "VERSION_MISMATCH" {
        return versionMismatch("unknown")
    }
    f = fault.Wrap(errorCode(err), "run_query", err)
    f.Hint = "run_query_hint"
    return f
}
