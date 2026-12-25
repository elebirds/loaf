package client

import (
    "context"
    "errors"
    "path/filepath"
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
    Enable(context.Context, QueueEnableInput) (queue.Result, error)
    List(context.Context, QueueListInput) (queue.Result, error)
    SetPaused(context.Context, QueuePauseInput) (queue.Result, error)
    Disable(context.Context, *string, CallPolicy) (queue.Result, error)
    Reset(context.Context, QueueResetInput) (queue.Result, error)
}

// QueueEnableInput enables or reconfigures a target queue.
type QueueEnableInput struct {
    Target       *string
    Slots        *int
    GPUs         []string
    GPUsPerSlot  *int
    IdleShutdown *time.Duration
    Policy       CallPolicy
}

// QueueListInput lists active and waiting requests on one target.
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

func queueHostBinding(machine config.Target) string {
    if machine.Cloud == nil {
        return ""
    }
    ref := machine.Cloud.Ref
    return strings.Join([]string{ref.Provider, ref.Product, ref.ID}, ":")
}

func (q *Queues) call(ctx context.Context, ref task.RunRef, request wire.Request, batch bool) (queue.Result, error) {
    if q.Remote == nil {
        return queue.Result{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    if ref.Version != "" && !wire.CompatibleVersion(wire.Version, ref.Version) {
        return queue.Result{}, queueFailure("VERSION_MISMATCH", nil)
    }
    command := request.Queue
    command.HostBinding = queueHostBinding(ref.Connection)
    request.FormatVersion, request.Version, request.Action = wire.FormatVersion, wire.Version, "queue"
    request.Root, request.ProjectID, request.RunID = ref.RemoteDir, ref.ProjectID, ref.ID
    bounded, cancel := context.WithTimeout(ctx, 25*time.Second+time.Duration(request.WaitMillis)*time.Millisecond)
    defer cancel()
    result, err := q.Remote.QueueControl(bounded, ref.Connection, ref.Runner, request, batch)
    if result.Request != nil && (ref.ProjectID != "" && result.Request.ProjectID != ref.ProjectID || ref.ID != "" && result.Request.RunID != ref.ID || command.TargetID != "" && result.Request.TargetID != command.TargetID) {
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
    case "list", "show", "status":
        return result, err
    case "enqueue":
        // Typed rejections can also be returned by adapters. SSH transport
        // failures don't establish whether admission committed.
        var rejected *fault.Error
        if errors.As(err, &rejected) && rejected.Code != "SSH_FAILED" && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
            return result, err
        }
        return result, queueFailure("QUEUE_ENQUEUE_UNCONFIRMED", err)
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
    switch code {
    case "QUEUE_NOT_ENABLED":
        message = "queue_not_enabled"
    case "QUEUE_INVALID_SLOTS":
        message = "queue_invalid_slots"
    case "QUEUE_BAD_SCHEMA":
        message = "queue_bad_schema"
    case "QUEUE_IDENTITY_MISMATCH":
        message = "queue_identity_mismatch"
    }
    f := fault.Wrap(code, message, cause)
    f.Params = map[string]any{"Code": code}
    if code == "QUEUE_ENQUEUE_UNCONFIRMED" {
        f.Message = "queue_submission_unknown"
        f.Hint = "submission_query"
    }
    return f
}

// autoStopBlocker preserves queue-specific diagnostics on the saved binding.
// Even an empty or absent queue still requires the final machine idle check.
func (q *Queues) autoStopBlocker(ctx context.Context, ref task.RunRef, batch bool) *fault.Error {
    status, err := q.queueStatus(ctx, ref, batch)
    params := map[string]any{"Target": ref.Target}
    if err != nil {
        blocked := fault.Wrap("QUEUE_STATUS_UNAVAILABLE", "wait_auto_stop_queue_check", err)
        blocked.Params = params
        return blocked
    }
    if status.Reserved > 0 || status.Queued > 0 {
        return fault.New("QUEUE_NOT_IDLE", "wait_auto_stop_queue_busy", params)
    }
    return nil
}

func (q *Queues) Enable(ctx context.Context, in QueueEnableInput) (queue.Result, error) {
    if in.Slots != nil && (*in.Slots < 1 || *in.Slots > 64) {
        f := fault.Invalid("--slots", "out_of_range", "queue_operation_failed")
        f.Params = map[string]any{"Code": "QUEUE_INVALID_SLOTS"}
        return queue.Result{}, f
    }
    if in.GPUsPerSlot != nil && (*in.GPUsPerSlot < 1 || *in.GPUsPerSlot > 16) {
        f := fault.Invalid("--gpus-per-slot", "out_of_range", "queue_operation_failed")
        f.Params = map[string]any{"Code": "QUEUE_BAD_REQUEST"}
        return queue.Result{}, f
    }
    if in.IdleShutdown != nil && (*in.IdleShutdown < 0 || *in.IdleShutdown > 24*time.Hour) {
        f := fault.Invalid("--idle-shutdown", "out_of_range", "queue_operation_failed")
        f.Params = map[string]any{"Code": "QUEUE_BAD_REQUEST"}
        return queue.Result{}, f
    }
    if in.GPUs != nil && len(in.GPUs) == 0 {
        return queue.Result{}, fault.Invalid("--gpus", "invalid_value", "queue_invalid_slots")
    }
    cmd := queue.Command{
        Action:      "enable",
        Slots:       in.Slots,
        GPUs:        append([]string(nil), in.GPUs...),
        GPUsPerSlot: in.GPUsPerSlot,
    }
    webhookCfg, err := resolveWebhook(q.Projects.Settings.Notify, nil, q.Projects.LookupEnv)
    if err != nil {
        return queue.Result{}, err
    }
    cmd.WebhookURL = webhookCfg.URL
    cmd.WebhookBearer = webhookCfg.BearerToken
    cmd.WebhookAllowInsecureHTTP = webhookCfg.AllowInsecureHTTP
    if in.IdleShutdown != nil {
        ms := in.IdleShutdown.Milliseconds()
        cmd.IdleShutdownMillis = &ms
    }
    return q.control(ctx, in.Target, in.Policy, cmd)
}

// QueueTarget returns an empty ID only when the remote confirms no queue.
func (q *Queues) QueueTarget(ctx context.Context, ref task.RunRef, batch bool) (string, error) {
    status, err := q.queueStatus(ctx, ref, batch)
    return status.TargetID, err
}

func (q *Queues) queueStatus(ctx context.Context, ref task.RunRef, batch bool) (queue.Status, error) {
    result, err := q.call(ctx, ref, wire.Request{Queue: &queue.Command{Action: "status"}}, batch)
    var f *fault.Error
    if errors.As(err, &f) && f.Code == "QUEUE_NOT_ENABLED" {
        return queue.Status{}, nil
    }
    if err != nil {
        return queue.Status{}, err
    }
    if result.Status == nil || result.Status.TargetID == "" {
        return queue.Status{}, queueFailure("QUEUE_RESPONSE_MISMATCH", nil)
    }
    return *result.Status, nil
}

func (q *Queues) Enqueue(ctx context.Context, ref task.RunRef, launch wire.Request, priority *int, batch bool) (execution.View, error) {
    saved := execution.SavedView(ref)
    if err := ctx.Err(); err != nil {
        return saved, err
    }
    // The request can become visible once admission may have crossed SSH.
    // The Coordinator, not this client, records the eventual launch attempt.
    ref.Submission = "uncertain"
    if err := q.Projects.State.SaveRun(ctx, ref); err != nil {
        saved.StateError = "WRITE_FAILED"
        return saved, err
    }
    saved = execution.SavedView(ref)
    launch.Queue = &queue.Command{Action: "enqueue", TargetID: ref.QueueTargetID, Priority: value(priority), CreatedAt: ref.CreatedAt}
    admitted, err := q.call(ctx, ref, launch, batch)
    saved.Queue = admitted.Request
    if err != nil {
        var rejected *fault.Error
        if !errors.As(err, &rejected) || strings.HasSuffix(rejected.Code, "_UNCONFIRMED") || rejected.Code == "QUEUE_RESPONSE_MISMATCH" ||
            (admitted.Request != nil && admitted.Request.State != "canceled") {
            return saved, err
        }
        ref.Submission = "preparing"
    } else {
        if admitted.Request == nil || admitted.Request.State != "queued" {
            return saved, queueFailure("QUEUE_RESPONSE_MISMATCH", nil)
        }
        ref.Submission = "queued"
    }
    saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
    saveErr := q.Projects.State.SaveRun(saveCtx, ref)
    cancel()
    saved = execution.SavedView(ref)
    saved.Queue = admitted.Request
    if saveErr != nil {
        saved.StateError = "WRITE_FAILED"
        return saved, errors.Join(err, saveErr)
    }
    return saved, err
}

// ObserveQueue uses the already prepared control helper and the saved queue
// identity. It does not recheck today's machine alias or wake the Coordinator.
func (q *Queues) ObserveQueue(ctx context.Context, ref task.RunRef, wait time.Duration, batch bool) (*queue.Request, error) {
    if ref.QueueTargetID == "" {
        return nil, fault.At(queueFault("QUEUE_IDENTITY_MISMATCH", nil), "local_state")
    }
    result, err := q.call(ctx, ref, wire.Request{WaitMillis: wait.Milliseconds(), Queue: &queue.Command{Action: "show", TargetID: ref.QueueTargetID}}, batch)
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
    if req.FormatVersion != queue.Version || req.RunID != ref.ID ||
        req.ProjectID != ref.ProjectID || req.TargetID != ref.QueueTargetID {
        return false
    }
    attempted := req.AttemptedAt != nil && !req.AttemptedAt.IsZero()
    switch req.State {
    case "dispatching":
        return req.AttemptedAt == nil || attempted
    case "queued", "canceled":
        return req.AttemptedAt == nil
    case "unconfirmed", "submitted":
        return attempted
    case "completed":
        return attempted || req.AttemptedAt == nil && req.ReasonCode != ""
    default:
        return false
    }
}

// CancelQueuedRun durably cancels a queued/preparing run before dispatch, or returns
// the admitted queue state when the Coordinator already launched it.
func (q *Queues) CancelQueuedRun(ctx context.Context, ref task.RunRef, batch bool) (*queue.Request, error) {
    if ref.QueueTargetID == "" {
        return nil, fault.At(queueFault("QUEUE_IDENTITY_MISMATCH", nil), "local_state")
    }
    cmd := queue.Command{Action: "cancel", TargetID: ref.QueueTargetID, CreatedAt: ref.CreatedAt}
    result, err := q.call(ctx, ref, wire.Request{Queue: &cmd}, batch)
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
    result, err := q.control(ctx, in.Target, in.Policy, queue.Command{Action: "list", Limit: in.Limit})
    for i := range result.Requests {
        r := &result.Requests[i]
        // Labels belong to this client's saved binding. Other clients' runs
        // remain visible by ID even without a local project.
        r.ProjectName, r.JobKey = "", ""
        ref, root, lookupErr := q.Projects.State.LookupRun(r.RunID)
        if lookupErr == nil && ref.ProjectID == r.ProjectID && ref.QueueTargetID == r.TargetID {
            r.ProjectName, r.JobKey = filepath.Base(root), ref.JobKey
        }
    }
    return result, err
}

func (q *Queues) SetPaused(ctx context.Context, in QueuePauseInput) (queue.Result, error) {
    return q.control(ctx, in.Target, in.Policy, queue.Command{Action: "pause", Paused: &in.Paused})
}

func (q *Queues) Disable(ctx context.Context, target *string, policy CallPolicy) (queue.Result, error) {
    return q.control(ctx, target, policy, queue.Command{Action: "disable"})
}

func (q *Queues) Reset(ctx context.Context, in QueueResetInput) (queue.Result, error) {
    return q.control(ctx, in.Target, in.Policy, queue.Command{Action: "reset"})
}

func (q *Queues) control(ctx context.Context, target *string, policy CallPolicy, cmd queue.Command) (queue.Result, error) {
    if err := q.services(); err != nil {
        return queue.Result{}, err
    }
    p := q.Projects
    name, m, err := machine(ctx, value(target), p.CWD, p.State, p.Settings)
    if err != nil {
        return queue.Result{}, err
    }
    report, runner, err := p.Runs.Preflight(ctx, m, m.RemoteBase, policy.Batch)
    if err != nil {
        return queue.Result{}, err
    }
    result, err := q.call(ctx, task.RunRef{Target: name, Connection: m, RemoteDir: report.RemoteDir, Runner: runner, Version: wire.Version}, wire.Request{Queue: &cmd}, policy.Batch)
    result.Target = name
    return result, err
}
