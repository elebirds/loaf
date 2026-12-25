package client

import (
    "context"
    "crypto/rand"
    "encoding/hex"
    "errors"
    "path"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/queue"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

// QueueService owns target-scoped queue configuration and listing.
type QueueService interface {
    Enable(context.Context, QueueEnableInput) (QueueEnableResult, error)
    List(context.Context, QueueListInput) (queue.Result, error)
    SetPaused(context.Context, QueuePauseInput) (queue.Result, error)
    Reset(context.Context, QueueResetInput) (queue.Result, error)
}

// QueueEnableInput enables or reconfigures a target queue.
type QueueEnableInput struct {
    Target       *string
    Slots        int
    GPUs         []string
    GPUsPerSlot  *int
    IdleShutdown *time.Duration
    Webhook      *string
    Policy       CallPolicy
}

// QueueEnableResult pairs the remote queue with the local alias preference.
// Enabling a queue never changes how the alias submits new runs.
type QueueEnableResult struct {
    queue.Result
    RunModeResult
}

// QueueListInput lists active/recent queued requests on one target.
type QueueListInput struct {
    Target *string
    Limit  int
    Policy CallPolicy
}

// QueuePauseInput pauses or resumes target queue dispatch.
type QueuePauseInput struct {
    Target *string
    Paused bool
    Policy CallPolicy
}

// QueueResetInput resets a stuck or orphaned target queue directory.
type QueueResetInput struct {
    Target *string
    Policy CallPolicy
}

// QueueSubmitInput captures parameters for a queued run submission.
type QueueSubmitInput struct {
    Target                   string
    Name                     string
    JobKey                   *string
    MaxRuntimeMillis         int64
    WebhookURL               string
    WebhookBearer            string
    WebhookAllowInsecureHTTP bool
    Policy                   CallPolicy
}

// QueueSubmitResult returns the offline preview or submitted queue/run view.
type QueueSubmitResult struct {
    Preview    *execution.RunPreview `json:"preview,omitempty"`
    Request    *queue.Request        `json:"request,omitempty"`
    Run        *execution.View       `json:"run,omitempty"`
    Stage      string                `json:"stage,omitempty"`
    NextAction string                `json:"next_action,omitempty"`
}

// QueueRemote is the finite SSH control boundary consumed by admission.
type QueueRemote interface {
    QueueControl(context.Context, config.Target, string, wire.Request, bool) (queue.Result, error)
}

// Queues owns local planning, frozen request bindings and remote admission.
// Projects retains direct Run behavior and needs no queue service.
type Queues struct {
    Projects *Projects
    Remote   QueueRemote
}

// NewQueueService composes admission with existing project and transfer services.
func NewQueueService(projects *Projects, remote QueueRemote) *Queues {
    service := &Queues{Projects: projects, Remote: remote}
    if projects != nil {
        projects.queues = service
        if projects.Runs != nil {
            projects.Runs.Queue = service
        }
    }
    return service
}

func (q *Queues) services() error {
    if q.Projects == nil || q.Projects.State == nil || q.Projects.Runs == nil || q.Projects.Runs.Check == nil || q.Projects.Runs.Runner == nil || q.Remote == nil {
        return fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    return nil
}

func (q *Queues) target(ctx context.Context, override *string) (string, config.Target, string, config.ProjectFile, error) {
    root, file, err := config.Discover(ctx, q.Projects.CWD)
    if err != nil {
        return "", config.Target{}, "", file, err
    }
    project, err := q.Projects.State.Existing(root)
    if err != nil {
        return "", config.Target{}, "", file, err
    }
    name, machine, err := config.Resolve(value(override), project, file, q.Projects.Settings)
    if err != nil {
        return "", machine, "", file, err
    }
    directory := file.RemoteDir
    if directory == "" {
        directory = machine.RemoteBase
    }
    return name, machine, directory, file, nil
}

func (q *Queues) prepareConnection(ctx context.Context, machine config.Target, directory string, batch bool) (ssh.Report, string, error) {
    return q.Projects.Runs.Preflight(ctx, machine, directory, batch)
}

func queueHostBinding(machine config.Target) string {
    if machine.Cloud == nil {
        return ""
    }
    ref := machine.Cloud.Ref
    return strings.Join([]string{ref.Provider, ref.Product, ref.ID}, ":")
}

func (q *Queues) call(ctx context.Context, ref task.RunRef, command queue.Command, batch bool, runIDs ...string) (queue.Result, error) {
    if q.Remote == nil {
        return queue.Result{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    if ref.Version != "" && !wire.CompatibleVersion(wire.Version, ref.Version) {
        return queue.Result{}, queueFailure("VERSION_MISMATCH", nil)
    }
    command.HostBinding = queueHostBinding(ref.Connection)
    request := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Action: "queue", Root: ref.RemoteDir, ProjectID: ref.ProjectID, RunID: ref.ID, RunIDs: runIDs, Queue: &command}
    bounded, cancel := context.WithTimeout(ctx, 25*time.Second)
    defer cancel()
    result, err := q.Remote.QueueControl(bounded, ref.Connection, ref.Runner, request, batch)
    expected := command.ID
    if command.Request != nil {
        expected = command.Request.ID
    }
    if result.Request != nil && (expected != "" && result.Request.ID != expected || ref.ID != "" && result.Request.RunID != ref.ID || command.TargetID != "" && result.Request.TargetID != command.TargetID) {
        return queue.Result{}, queueFailure("QUEUE_RESPONSE_MISMATCH", err)
    }
    if result.Status != nil && command.TargetID != "" && result.Status.TargetID != command.TargetID {
        return queue.Result{}, queueFailure("QUEUE_RESPONSE_MISMATCH", err)
    }
    if err == nil {
        return result, nil
    }
    var remote *ssh.RemoteError
    if errors.As(err, &remote) {
        return result, queueFailure(remote.Code, err)
    }
    switch command.Action {
    case "list", "show", "status", wire.QueueActionListRuns:
        return result, err
    case "enqueue":
        // Typed rejections can also be returned by adapters. SSH transport
        // failures don't establish whether admission committed.
        var rejected *fault.Error
        if errors.As(err, &rejected) && rejected.Code != "SSH_FAILED" && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
            return result, err
        }
        return result, queueFailure("QUEUE_ENQUEUE_UNCONFIRMED", err)
    case "prepare":
        return result, queueFailure("QUEUE_PREPARATION_UNCONFIRMED", err)
    case "cancel":
        return result, queueFailure("QUEUE_CANCEL_UNCONFIRMED", err)
    default:
        return result, queueFailure("QUEUE_CONTROL_UNCONFIRMED", err)
    }
}

func queueFailure(code string, cause error) error {
    return fault.At(queueFault(code, cause), "queue")
}

func queueFault(code string, cause error) *fault.Error {
    message := "queue_operation_failed"
    if code == "QUEUE_NOT_ENABLED" {
        message = "queue_not_enabled"
    }
    f := fault.Wrap(code, message, cause)
    f.Params = map[string]any{"Code": code}
    return f
}

// autoStopBlocker preserves queue-specific diagnostics on the saved binding.
// Even an empty or absent queue still requires the final machine idle check.
func (q *Queues) autoStopBlocker(ctx context.Context, ref task.RunRef, batch bool) *fault.Error {
    result, err := q.call(ctx, ref, queue.Command{Action: "status"}, batch)
    var f *fault.Error
    if errors.As(err, &f) && f.Code == "QUEUE_NOT_ENABLED" {
        return nil
    }
    params := map[string]any{"Target": ref.Target}
    if err != nil || result.Status == nil || result.Status.TargetID == "" {
        blocked := fault.Wrap("QUEUE_STATUS_UNAVAILABLE", "wait_auto_stop_queue_check", err)
        blocked.Params = params
        return blocked
    }
    if result.Status.Reserved > 0 || result.Status.Queued > 0 {
        return fault.New("QUEUE_NOT_IDLE", "wait_auto_stop_queue_busy", params)
    }
    return nil
}

func (q *Queues) Enable(ctx context.Context, in QueueEnableInput) (QueueEnableResult, error) {
    if in.Slots < 1 || in.Slots > 64 {
        f := fault.Invalid("--slots", "out_of_range", "queue_operation_failed")
        f.Params = map[string]any{"Code": "QUEUE_INVALID_SLOTS"}
        return QueueEnableResult{}, f
    }
    if in.GPUsPerSlot != nil && (*in.GPUsPerSlot < 1 || *in.GPUsPerSlot > 16) {
        f := fault.Invalid("--gpus-per-slot", "out_of_range", "queue_operation_failed")
        f.Params = map[string]any{"Code": "QUEUE_BAD_REQUEST"}
        return QueueEnableResult{}, f
    }
    if in.IdleShutdown != nil && (*in.IdleShutdown < 0 || *in.IdleShutdown > 24*time.Hour) {
        f := fault.Invalid("--idle-shutdown", "out_of_range", "queue_operation_failed")
        f.Params = map[string]any{"Code": "QUEUE_BAD_REQUEST"}
        return QueueEnableResult{}, f
    }
    if err := q.services(); err != nil {
        return QueueEnableResult{}, err
    }
    name, machine, directory, file, err := q.target(ctx, in.Target)
    if err != nil {
        return QueueEnableResult{}, err
    }
    cmd := queue.Command{
        Action:      "enable",
        Slots:       &in.Slots,
        GPUs:        append([]string(nil), in.GPUs...),
        GPUsPerSlot: in.GPUsPerSlot,
    }
    if in.Webhook != nil && strings.TrimSpace(*in.Webhook) == "" {
        cmd.ClearWebhook = true
    } else {
        webhookCfg, err := resolveWebhook(q.Projects.Settings.Notify, file.Notify, in.Webhook, q.Projects.LookupEnv)
        if err != nil {
            return QueueEnableResult{}, err
        }
        cmd.WebhookURL = webhookCfg.URL
        cmd.WebhookBearer = webhookCfg.BearerToken
        cmd.WebhookAllowInsecureHTTP = webhookCfg.AllowInsecureHTTP
    }
    if in.IdleShutdown != nil {
        ms := in.IdleShutdown.Milliseconds()
        cmd.IdleShutdownMillis = &ms
    }
    report, runner, err := q.prepareConnection(ctx, machine, directory, in.Policy.Batch)
    if err != nil {
        return QueueEnableResult{}, err
    }
    ref := task.RunRef{Target: name, Connection: machine, RemoteDir: report.RemoteDir, Runner: runner, Version: wire.Version}
    result, err := q.call(ctx, ref, cmd, in.Policy.Batch)
    return QueueEnableResult{
        Result:        result,
        RunModeResult: RunModeResult{Target: name, RunMode: q.Projects.Settings.RunMode(name)},
    }, err
}

func (q *Queues) submitPlanned(ctx context.Context, p runPlan, in QueueSubmitInput, emit ProgressFunc) (result QueueSubmitResult, err error) {
    result.Stage = "planning"
    identitySaved := false
    defer func() {
        if err != nil && result.Request != nil {
            result.NextAction = "repair_local_state"
            if identitySaved {
                result.NextAction = "inspect_original_request"
            }
        }
    }()
    if err = q.services(); err != nil {
        return result, err
    }
    if q.Projects.Runs.Send == nil {
        return result, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    p.project, err = q.Projects.State.Select(ctx, p.root, "")
    if err != nil {
        return result, err
    }
    remote := p.file.RemoteDir
    if remote == "" {
        remote = path.Join(p.machine.RemoteBase, p.project.ID)
    }
    progress(emit, Progress{Stage: "queue_checking", Target: in.Target})
    report, runner, err := q.prepareConnection(ctx, p.machine, remote, in.Policy.Batch)
    if err != nil {
        return result, err
    }
    probe := task.RunRef{Target: in.Target, Connection: p.machine, RemoteDir: report.RemoteDir, Runner: runner, Version: wire.Version}
    status, err := q.call(ctx, probe, queue.Command{Action: "status"}, in.Policy.Batch)
    if err != nil {
        return result, err
    }
    if status.Status == nil || status.Status.TargetID == "" {
        return result, queueFailure("QUEUE_RESPONSE_MISMATCH", nil)
    }
    var random [24]byte
    if _, err = rand.Read(random[:]); err != nil {
        return result, err
    }
    now := time.Now().UTC()
    ref := task.RunRef{
        ID:             "r_" + hex.EncodeToString(random[12:]),
        ProjectID:      p.project.ID,
        Target:         in.Target,
        Connection:     p.machine,
        RemoteDir:      report.RemoteDir,
        Runner:         runner,
        Version:        wire.Version,
        Outputs:        p.execution.Outputs,
        CreatedAt:      now,
        Submission:     "preparing",
        QueueRequestID: "q_" + hex.EncodeToString(random[:12]),
        QueueTargetID:  status.Status.TargetID,
        JobKey:         value(in.JobKey),
        Name:           in.Name,
        Tags:           p.metadata.Tags,
    }
    r := queueRequest(ref)
    result.Request = &r
    saved := execution.SavedView(ref)
    result.Run = &saved
    result.Stage = "saving_identity"
    if in.JobKey != nil {
        existing, claimErr := q.Projects.State.ClaimJob(ctx, *in.JobKey, ref)
        if claimErr != nil {
            if existing.ID != "" {
                saved = execution.SavedView(existing)
                result.Request = nil
            }
            return result, claimErr
        }
    } else if err = q.Projects.State.SaveRun(ctx, ref); err != nil {
        return result, err
    }
    identitySaved = true
    if p.metadata.Name != "" || len(p.metadata.Tags) > 0 {
        if err = q.Projects.State.SaveRunMetadata(ctx, p.project.ID, ref.ID, p.metadata); err != nil {
            return result, err
        }
    }
    private := queue.Execution{
        Version:                  wire.Version,
        Root:                     ref.RemoteDir,
        JobKey:                   ref.JobKey,
        Name:                     ref.Name,
        Target:                   ref.Target,
        Args:                     p.execution.Args,
        Setup:                    p.execution.Setup,
        Env:                      p.execution.Env,
        SharedDirs:               p.execution.SharedDirs,
        Outputs:                  p.execution.Outputs,
        MaxRuntimeMillis:         in.MaxRuntimeMillis,
        WebhookURL:               in.WebhookURL,
        WebhookBearer:            in.WebhookBearer,
        WebhookAllowInsecureHTTP: in.WebhookAllowInsecureHTTP,
    }
    result.Stage = "preparing_remote"
    prepared, err := q.call(ctx, ref, queue.Command{Action: "prepare", TargetID: r.TargetID, Request: &r, Execution: &private}, in.Policy.Batch)
    if prepared.Request != nil {
        result.Request = prepared.Request
    }
    if err != nil {
        return result, err
    }
    input := ssh.SyncInput{Root: ref.RemoteDir, ProjectID: ref.ProjectID, RunID: ref.ID, Mode: p.source.Policy.Mode, Checksum: p.source.Policy.Checksum}
    for _, file := range p.source.Files {
        input.Paths = append(input.Paths, file.Path)
    }
    result.Stage = "syncing"
    progress(emit, Progress{Stage: "queue_syncing", Target: in.Target, RunID: ref.ID, Count: len(input.Paths)})
    if _, err = q.Projects.Runs.Send.Sync(ctx, p.machine, runner, p.source.Root, input, in.Policy.Batch); err != nil {
        return result, err
    }
    if err = ctx.Err(); err != nil {
        return result, err
    }
    result.Stage = "enqueueing"
    // The request can become visible once admission may have crossed SSH.
    // The Coordinator, not this client, records the eventual launch attempt.
    ref.Submission = "uncertain"
    if err = q.Projects.State.SaveRun(ctx, ref); err != nil {
        result.Run.StateError = "WRITE_FAILED"
        return result, err
    }
    uncertain := execution.SavedView(ref)
    result.Run = &uncertain
    admitted, err := q.call(ctx, ref, queue.Command{Action: "enqueue", ID: r.ID, TargetID: r.TargetID}, in.Policy.Batch)
    if admitted.Request != nil {
        result.Request = admitted.Request
        result.Run.Queue = admitted.Request
    }
    if err != nil {
        var rejected *fault.Error
        if !errors.As(err, &rejected) || strings.HasSuffix(rejected.Code, "_UNCONFIRMED") || rejected.Code == "QUEUE_RESPONSE_MISMATCH" ||
            (admitted.Request != nil && admitted.Request.State != "preparing" && admitted.Request.State != "canceled") {
            return result, err
        }
        ref.Submission = "preparing"
    } else {
        if admitted.Request == nil || admitted.Request.State != "queued" {
            return result, queueFailure("QUEUE_RESPONSE_MISMATCH", nil)
        }
        ref.Submission = "queued"
        result.Stage = "admitted"
    }
    saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
    saveErr := q.Projects.State.SaveRun(saveCtx, ref)
    cancel()
    view := execution.SavedView(ref)
    view.Queue = admitted.Request
    result.Run = &view
    if saveErr != nil {
        result.Run.StateError = "WRITE_FAILED"
        return result, errors.Join(err, saveErr)
    }
    return result, err
}

func queueRequest(ref task.RunRef) queue.Request {
    return queue.Request{
        FormatVersion: queue.Version,
        ID:            ref.QueueRequestID,
        RunID:         ref.ID,
        ProjectID:     ref.ProjectID,
        TargetID:      ref.QueueTargetID,
        State:         "preparing",
        CreatedAt:     ref.CreatedAt,
        UpdatedAt:     ref.CreatedAt,
        Name:          ref.Name,
        Tags:          ref.Tags,
    }
}

// ObserveQueue uses the already prepared control helper and the saved queue
// identity. It does not recheck today's machine alias or wake the Coordinator.
func (q *Queues) ObserveQueue(ctx context.Context, ref task.RunRef, batch bool) (*queue.Request, error) {
    if ref.QueueRequestID == "" || ref.QueueTargetID == "" {
        return nil, fault.At(queueFault("QUEUE_IDENTITY_MISMATCH", nil), "local_state")
    }
    result, err := q.call(ctx, ref, queue.Command{Action: "show", ID: ref.QueueRequestID, TargetID: ref.QueueTargetID}, batch)
    if err != nil {
        return nil, err
    }
    req := result.Request
    if req == nil || !validAdmission(*req, ref) {
        return nil, queueFailure("QUEUE_RESPONSE_MISMATCH", nil)
    }
    return req, nil
}

func validAdmission(req queue.Request, ref task.RunRef) bool {
    if req.FormatVersion != queue.Version || req.ID != ref.QueueRequestID || req.RunID != ref.ID ||
        req.ProjectID != ref.ProjectID || req.TargetID != ref.QueueTargetID {
        return false
    }
    attempted := req.AttemptedAt != nil && !req.AttemptedAt.IsZero()
    switch req.State {
    case "dispatching":
        return req.AttemptedAt == nil || attempted
    case "preparing", "queued", "canceled":
        return req.AttemptedAt == nil
    case "unconfirmed", "submitted":
        return attempted
    case "completed":
        return attempted || req.AttemptedAt == nil && req.ReasonCode != ""
    default:
        return false
    }
}

// ListQueue reads admission state in one RPC for runs on the same frozen
// connection and queue. Different queue targets fall back to per-run reads.
func (q *Queues) ListQueue(ctx context.Context, refs []task.RunRef, batch bool) (map[string]queue.Request, error) {
    var first task.RunRef
    ids := make([]string, 0, len(refs))
    saved := make(map[string]task.RunRef, len(refs))
    for _, ref := range refs {
        if ref.QueueRequestID == "" || ref.QueueTargetID == "" {
            continue
        }
        if first.QueueTargetID == "" {
            first = ref
            first.ID = "" // This request targets the frozen ledger, not one run.
        }
        if ref.QueueTargetID == first.QueueTargetID && ref.ProjectID == first.ProjectID {
            ids = append(ids, ref.ID)
            saved[ref.ID] = ref
        }
    }
    if len(ids) == 0 {
        return nil, nil
    }
    result, err := q.call(ctx, first, queue.Command{Action: wire.QueueActionListRuns, TargetID: first.QueueTargetID}, batch, ids...)
    if err != nil {
        return nil, err
    }
    requests := make(map[string]queue.Request, len(ids))
    for _, req := range result.Requests {
        if ref, ok := saved[req.RunID]; ok && validAdmission(req, ref) {
            requests[req.RunID] = req
        }
    }
    return requests, nil
}

// CancelQueuedRun durably cancels a queued/preparing run before dispatch, or returns
// the admitted queue state when the Coordinator already launched it.
func (q *Queues) CancelQueuedRun(ctx context.Context, ref task.RunRef, batch bool) (*queue.Request, error) {
    if ref.QueueRequestID == "" || ref.QueueTargetID == "" {
        return nil, fault.At(queueFault("QUEUE_IDENTITY_MISMATCH", nil), "local_state")
    }
    cmd := queue.Command{Action: "cancel", ID: ref.QueueRequestID, TargetID: ref.QueueTargetID, Request: new(queueRequest(ref))}
    result, err := q.call(ctx, ref, cmd, batch)
    if err != nil {
        return result.Request, err
    }
    req := result.Request
    if req == nil || req.ProjectID != ref.ProjectID || req.FormatVersion != queue.Version {
        return nil, queueFailure("QUEUE_RESPONSE_MISMATCH", nil)
    }
    return req, nil
}

func (q *Queues) List(ctx context.Context, in QueueListInput) (queue.Result, error) {
    if in.Limit < 1 || in.Limit > 1000 {
        return queue.Result{}, queueFailure("QUEUE_BAD_REQUEST", nil)
    }
    if err := q.services(); err != nil {
        return queue.Result{}, err
    }
    name, machine, directory, _, err := q.target(ctx, in.Target)
    if err != nil {
        return queue.Result{}, err
    }
    report, runner, err := q.prepareConnection(ctx, machine, directory, in.Policy.Batch)
    if err != nil {
        return queue.Result{}, err
    }
    return q.call(ctx, task.RunRef{Target: name, Connection: machine, RemoteDir: report.RemoteDir, Runner: runner, Version: wire.Version}, queue.Command{Action: "list", Limit: in.Limit}, in.Policy.Batch)
}

func (q *Queues) SetPaused(ctx context.Context, in QueuePauseInput) (queue.Result, error) {
    if err := q.services(); err != nil {
        return queue.Result{}, err
    }
    name, machine, directory, _, err := q.target(ctx, in.Target)
    if err != nil {
        return queue.Result{}, err
    }
    report, runner, err := q.prepareConnection(ctx, machine, directory, in.Policy.Batch)
    if err != nil {
        return queue.Result{}, err
    }
    return q.call(ctx, task.RunRef{Target: name, Connection: machine, RemoteDir: report.RemoteDir, Runner: runner, Version: wire.Version}, queue.Command{Action: "pause", Paused: &in.Paused}, in.Policy.Batch)
}

func (q *Queues) Reset(ctx context.Context, in QueueResetInput) (queue.Result, error) {
    if err := q.services(); err != nil {
        return queue.Result{}, err
    }
    name, machine, directory, _, err := q.target(ctx, in.Target)
    if err != nil {
        return queue.Result{}, err
    }
    report, runner, err := q.prepareConnection(ctx, machine, directory, in.Policy.Batch)
    if err != nil {
        return queue.Result{}, err
    }
    return q.call(ctx, task.RunRef{Target: name, Connection: machine, RemoteDir: report.RemoteDir, Runner: runner, Version: wire.Version}, queue.Command{Action: "reset"}, in.Policy.Batch)
}
