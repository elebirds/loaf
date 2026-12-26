package client

import (
    "context"
    "encoding/json"
    "errors"
    "maps"
    "os"
    "path/filepath"
    "slices"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/queue"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
    queuestate "github.com/elebirds/loaf/internal/state/queue"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

type queueCheck struct{ targets []string }

func (c *queueCheck) Check(_ context.Context, target config.Target, directory string, _ bool) (ssh.Report, error) {
    c.targets = append(c.targets, target.Destination)
    return ssh.Report{RemoteDir: directory, OS: "Linux", Arch: "x86_64", Writable: true}, nil
}

type queueTransfer struct {
    order     *[]string
    snapshots map[string][]byte
    err       error
    onSync    func()
}

func (s *queueTransfer) Sync(_ context.Context, _ config.Target, _ string, root string, input ssh.SyncInput, _ bool) (ssh.Transfer, error) {
    *s.order = append(*s.order, "sync")
    if s.onSync != nil {
        s.onSync()
    }
    if s.err != nil {
        return ssh.Transfer{}, s.err
    }
    data, err := os.ReadFile(filepath.Join(root, "input.txt"))
    if err != nil {
        return ssh.Transfer{}, err
    }
    s.snapshots[input.RunID] = slices.Clone(data)
    return ssh.Transfer{}, nil
}

func (*queueTransfer) Upload(context.Context, config.Target, string, string, ssh.UploadInput, bool) (ssh.Transfer, error) {
    panic("unexpected upload")
}

type queueRemote struct {
    store       *queuestate.Store
    order       *[]string
    transfer    *queueTransfer
    loseEnqueue bool
    targets     []string
    onShow      func()
    onEnqueue   func(wire.Request) error
    enabled     *queue.Command
}

func (r *queueRemote) QueueControl(ctx context.Context, target config.Target, _ string, req wire.Request, _ bool) (queue.Result, error) {
    r.targets = append(r.targets, target.Destination)
    c := req.Queue
    admission := queue.Request{FormatVersion: queue.Version, TargetID: c.TargetID, ProjectID: req.ProjectID, RunID: req.RunID, Priority: c.Priority, CreatedAt: c.CreatedAt}
    *r.order = append(*r.order, c.Action)
    var result queue.Result
    var err error
    switch c.Action {
    case "status":
    case "enable":
        r.enabled = c
    case "enqueue":
        if _, ok := r.transfer.snapshots[req.RunID]; !ok {
            return result, errors.New("input not transferred")
        }
        if r.onEnqueue != nil {
            if err := r.onEnqueue(req); err != nil {
                return result, err
            }
        }
        req.Queue, req.Action = nil, "launch"
        e, eErr := r.store.Enqueue(ctx, admission, req)
        result.Request = &e.Request
        err = eErr
        if r.loseEnqueue {
            result.Request = nil
            return result, errors.New("confirmation lost")
        }
    case "show":
        if r.onShow != nil {
            r.onShow()
        }
        e, eErr := r.store.Run(ctx, req.RunID)
        result.Request = &e.Request
        err = eErr
    case "cancel":
        e, eErr := r.store.Cancel(ctx, admission, req)
        result.Request = &e.Request
        err = eErr
    case "list":
        entries, more, eErr := r.store.List(ctx, c.Limit)
        err = eErr
        result.HasMore = more
        for _, e := range entries {
            result.Requests = append(result.Requests, e.Request)
        }
    default:
        return result, errors.New("unexpected action")
    }
    status, statusErr := r.store.Status(ctx)
    result.Status = &status
    if err == nil {
        err = statusErr
    }
    return result, err
}

func TestQueuedEnvOverridesArePrivateAndQueueReadsUseFrozenBinding(t *testing.T) {
    q, remote, _, _, _ := queueClientFixture(t)
    c := q.Projects
    base := RunInput{Env: []string{"TOKEN=private-overridden", "VALUE=contains=equals", "TOKEN=private-final", "EMPTY="}}
    previewInput := base
    previewInput.DryRun = true
    preview, err := c.Run(t.Context(), previewInput, nil)
    if err != nil || preview.Preview == nil || !slices.Equal(preview.Preview.EnvironmentKeys, []string{"EMPTY", "TOKEN", "VALUE"}) {
        t.Fatalf("queued preview: %+v %v", preview.Preview, err)
    }
    refs := []task.RunRef{}
    public := []any{preview.Preview}
    for range 2 {
        got, err := c.Run(t.Context(), base, nil)
        if err != nil || got.Run == nil {
            t.Fatalf("queued run: %+v %v", got, err)
        }
        stored, err := remote.store.Run(t.Context(), got.Run.ID)
        if err != nil || !maps.Equal(stored.Execution.Env, map[string]string{"TOKEN": "private-final", "VALUE": "contains=equals", "EMPTY": ""}) {
            t.Fatal("queue did not freeze the effective private execution environment", err)
        }
        refs = append(refs, got.Run.Ref)
        public = append(public, got.Run)
    }
    c.Settings.Targets["lab"] = config.Target{Destination: "replacement-host"}
    for _, ref := range refs {
        result, err := q.ObserveQueue(t.Context(), ref, 0, true)
        if err != nil || result.RunID != ref.ID || remote.targets[len(remote.targets)-1] != "original-host" {
            t.Fatalf("admission read: %+v %v, targets=%v", result, err, remote.targets)
        }
        public = append(public, result)
    }
    encoded, err := json.Marshal(public)
    if err != nil {
        t.Fatal(err)
    }
    for _, secret := range []string{"not-public", "private-overridden", "private-final", "contains=equals"} {
        if strings.Contains(string(encoded), secret) {
            t.Fatal("private environment appeared in queue or preview JSON")
        }
    }
}

func queueClientFixture(t *testing.T) (*Queues, *queueRemote, *queueTransfer, *queueCheck, string) {
    t.Helper()
    root := t.TempDir()
    if err := os.WriteFile(filepath.Join(root, "loaf.toml"), []byte("[run]\ncommand='python3 train.py'\n[run.env]\nTOKEN='not-public'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(root, "input.txt"), []byte("original"), 0600); err != nil {
        t.Fatal(err)
    }
    settings := config.Global{Targets: map[string]config.Target{"lab": {Destination: "original-host", RemoteBase: "/remote/projects"}}}
    state := local.New(t.TempDir())
    t.Cleanup(func() { state.Close() })
    canonical, err := filepath.EvalSymlinks(root)
    if err != nil {
        t.Fatal(err)
    }
    if _, err := state.Select(t.Context(), canonical, "lab"); err != nil {
        t.Fatal(err)
    }
    order := []string{}
    transfer := &queueTransfer{order: &order, snapshots: map[string][]byte{}}
    checker := &queueCheck{}
    runs := &execution.Service{Index: state, Observations: state, Check: checker, Runner: func(context.Context, config.Target, string, bool) (string, error) { return "/runner", nil }, Send: transfer}
    project := &Projects{Config: config.New(t.TempDir(), "", ""), State: state, Settings: settings, Runs: runs, CWD: root}
    store, err := queuestate.Open(context.Background(), filepath.Join(t.TempDir(), "queue", "state.sqlite3"), queuestate.Identity{Host: "fixture"}, true)
    if err != nil {
        t.Fatal(err)
    }
    if _, err := store.ConfigureOptions(t.Context(), 1, nil, 0, nil); err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { store.Close() })
    remote := &queueRemote{store: store, order: &order, transfer: transfer}
    return NewQueueService(project, remote), remote, transfer, checker, root
}

func TestQueueSubmitFreezesInputAndMarksQueued(t *testing.T) {
    q, remote, transfer, _, root := queueClientFixture(t)
    ctx := context.Background()
    remote.onEnqueue = func(req wire.Request) error {
        ref, err := q.Projects.State.Run(req.ProjectID, req.RunID)
        if err != nil || ref.Submission != "uncertain" || ref.AttemptedAt != nil || ref.ID != req.RunID {
            t.Fatalf("admission crossed SSH before the uncertain locator was saved: %+v %v", ref, err)
        }
        return nil
    }
    result, err := q.Projects.Run(ctx, RunInput{JobKey: new("sweep/pilot-1"), Priority: new(-3), MaxRuntime: new("90s")}, nil)
    if err != nil {
        t.Fatal(err)
    }
    if result.Run == nil || result.Run.Queue == nil || result.Run.Queue.State != "queued" || result.Run.Queue.Priority != -3 || result.Run.Submission != "queued" {
        t.Fatalf("admission status unexpected: %+v", result)
    }
    if !slices.Equal(*remote.order, []string{"status", "sync", "enqueue"}) {
        t.Fatalf("unsafe order: %v", *remote.order)
    }
    os.WriteFile(filepath.Join(root, "input.txt"), []byte("changed"), 0600)
    if string(transfer.snapshots[result.Run.ID]) != "original" {
        t.Fatal("queued input changed with local edit")
    }
    saved, err := q.Projects.State.Run(result.Run.Queue.ProjectID, result.Run.ID)
    if err != nil || saved.Submission != "queued" || saved.AttemptedAt != nil {
        t.Fatalf("queued Run state unexpected: %+v %v", saved, err)
    }
    if saved.ID != result.Run.Queue.RunID {
        t.Fatal("Run locator lost its frozen queue identity")
    }
    prepared, err := remote.store.Run(ctx, saved.ID)
    if err != nil || prepared.Execution.JobKey != "sweep/pilot-1" || prepared.Execution.Target != "lab" || prepared.Execution.MaxRuntimeMillis != 90000 || prepared.Execution.AutoStop {
        t.Fatalf("queued execution lost its run identity or limits: %+v %v", prepared.Execution, err)
    }
    runs, err := q.Projects.State.Runs(result.Run.Queue.ProjectID)
    if err != nil || len(runs) != 1 || runs[0].ID != saved.ID {
        t.Fatalf("queued run not visible in Runs(): %+v %v", runs, err)
    }
    data, _ := json.Marshal(result)
    if strings.Contains(string(data), "not-public") || strings.Contains(string(data), "TOKEN") {
        t.Fatalf("execution environment leaked: %s", data)
    }
}

func TestQueueRejectsDeviceOverrideBeforeSync(t *testing.T) {
    q, _, transfer, _, _ := queueClientFixture(t)
    result, err := q.Projects.Run(t.Context(), RunInput{Env: []string{"CUDA_VISIBLE_DEVICES=0"}}, nil)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "BAD_CONFIG" || len(transfer.snapshots) != 0 || result.Run != nil {
        t.Fatal(err, result)
    }
}

func TestQueueEnableUsesUserNotificationSettings(t *testing.T) {
    q, remote, _, checker, _ := queueClientFixture(t)
    ctx := t.Context()
    for _, value := range []int{-1, 0, 17} {
        if _, err := q.Enable(ctx, QueueEnableInput{Slots: new(1), GPUsPerSlot: &value}); err == nil {
            t.Fatalf("accepted gpus-per-slot=%d", value)
        }
    }
    if len(checker.targets) != 0 {
        t.Fatalf("invalid capacity reached SSH: %v", checker.targets)
    }
    enabled, err := q.Enable(ctx, QueueEnableInput{Slots: new(1), IdleShutdown: new(time.Duration(0))})
    if err != nil || enabled.Status == nil {
        t.Fatal(enabled, err)
    }
    cmd := remote.enabled
    if cmd == nil || cmd.GPUsPerSlot != nil || cmd.IdleShutdownMillis == nil || *cmd.IdleShutdownMillis != 0 {
        t.Fatalf("omission or explicit 0s changed meaning: %+v", cmd)
    }
    q.Projects.Settings.Notify = config.NotifySettings{Webhook: "https://example.invalid/hook", BearerEnv: "UNSET_TOKEN"}
    q.Projects.LookupEnv = func(string) (string, bool) {
        return "token", true
    }
    enabled, err = q.Enable(ctx, QueueEnableInput{Slots: new(1), GPUsPerSlot: new(2)})
    if err != nil || enabled.Status == nil {
        t.Fatal(enabled, err)
    }
    cmd = remote.enabled
    if cmd == nil || cmd.WebhookURL != "https://example.invalid/hook" || cmd.WebhookBearer != "token" || cmd.IdleShutdownMillis != nil ||
        cmd.GPUsPerSlot == nil || *cmd.GPUsPerSlot != 2 {
        t.Fatalf("notification/explicit GPU width not sent independently: %+v", cmd)
    }
}

func TestQueueListPreservesBoundedCoverage(t *testing.T) {
    q, _, _, _, root := queueClientFixture(t)
    ctx := context.Background()
    first, err := q.Projects.Run(ctx, RunInput{}, nil)
    if err != nil {
        t.Fatal(err)
    }
    second, err := q.Projects.Run(ctx, RunInput{JobKey: new("pilot")}, nil)
    if err != nil {
        t.Fatal(err)
    }
    if _, err = q.CancelQueuedRun(ctx, first.Run.Ref, true); err != nil {
        t.Fatal(err)
    }
    result, err := q.List(ctx, QueueListInput{Limit: 1})
    if err != nil || result.HasMore || len(result.Requests) != 1 || result.Requests[0].RunID != second.Run.Queue.RunID {
        t.Fatalf("list lost live work or coverage: %+v %v", result, err)
    }
    row := result.Requests[0]
    if result.Target != "lab" || row.JobKey != "pilot" || row.ProjectName != filepath.Base(root) {
        t.Fatal(result)
    }
    q.Projects.State = local.New(t.TempDir())
    other, err := q.List(ctx, QueueListInput{Limit: 1, Target: new("lab")})
    if err != nil || len(other.Requests) != 1 || other.Requests[0].ProjectName != "" || other.Requests[0].JobKey != "" {
        t.Fatal(other, err)
    }
}

func TestQueueLostAdmissionConfirmationRecoversOriginalBinding(t *testing.T) {
    q, remote, transfer, _, _ := queueClientFixture(t)
    ctx := context.Background()
    remote.loseEnqueue = true
    result, err := q.Projects.Run(ctx, RunInput{}, nil)
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "QUEUE_ENQUEUE_UNCONFIRMED" || failure.Hint != "submission_query" || result.Run == nil || result.Run.Reason == "NOT_SUBMITTED" || result.Run.Ref.QueueTargetID == "" || result.Run.Submission != "uncertain" {
        t.Fatalf("lost identity: %+v %v", result, err)
    }
    ref := result.Run.Ref
    saved, _, err := q.Projects.State.LookupRun(ref.ID)
    if err != nil || !saved.Visible() || saved.Submission != "uncertain" || saved.AttemptedAt != nil {
        t.Fatalf("unconfirmed admission vanished from wait: %+v %v", saved, err)
    }
    q.Projects.Settings.Targets = map[string]config.Target{"other": {Destination: "wrong-host", RemoteBase: "/other"}}
    recovered, err := q.ObserveQueue(ctx, result.Run.Ref, 0, true)
    if err != nil || recovered.State != "queued" || recovered.RunID != result.Run.ID {
        t.Fatalf("did not recover original request: %+v %v", recovered, err)
    }
    history, err := q.Projects.PS(ctx, PSInput{})
    if err != nil || len(history.History.Runs) != 1 || history.History.Runs[0].Submission != "uncertain" || history.History.Runs[0].Status != "unknown" || history.History.Runs[0].ID != ref.ID {
        t.Fatalf("status did not expose the original uncertain admission: %+v %v", history.History, err)
    }
    if remote.targets[len(remote.targets)-1] != "original-host" {
        t.Fatal("historical request redirected through current aliases")
    }
    count := 0
    for _, action := range *remote.order {
        if action == "enqueue" {
            count++
        }
    }
    if count != 1 || len(transfer.snapshots) != 1 {
        t.Fatal("recovery replayed admission or input transfer")
    }
}

func TestQueueInterruptedSyncLeavesNoRemoteWork(t *testing.T) {
    q, remote, transfer, _, _ := queueClientFixture(t)
    ctx, cancel := context.WithCancel(t.Context())
    defer cancel()
    transfer.err = context.Canceled
    transfer.onSync = cancel
    result, err := q.Projects.Run(ctx, RunInput{}, nil)
    if !errors.Is(err, context.Canceled) || fault.Stage(err) != "sync" || result.Run == nil || result.Run.Ref.QueueTargetID == "" || result.Run.Submission != "not_submitted" || result.Run.Reason != "NOT_SUBMITTED" {
        t.Fatalf("missing prepare identity: %+v %v", result, err)
    }
    if busy, err := remote.store.HasUnfinished(t.Context()); err != nil || busy || slices.Contains(*remote.order, "enqueue") {
        t.Fatal("failed source was admitted")
    }
    ref := result.Run.Ref
    listed, err := q.Projects.State.Runs(ref.ProjectID)
    if err != nil || len(listed) != 0 {
        t.Fatalf("interrupted preparation in local history: %+v %v", listed, err)
    }
    history, err := q.Projects.PS(t.Context(), PSInput{})
    if err != nil || len(history.History.Runs) != 0 {
        t.Fatalf("interrupted preparation in status: %+v %v", history.History, err)
    }
    waited, err := q.Projects.Wait(t.Context(), WaitInput{ID: ref.ID, Timeout: new(time.Second)})
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "RUN_NOT_FOUND" || waited.ID != "" {
        t.Fatalf("interrupted preparation polluted wait: %+v %v", waited, err)
    }
    canceled, err := q.CancelQueuedRun(t.Context(), ref, true)
    if err != nil || canceled.State != "canceled" {
        t.Fatalf("preparation cannot be canceled: %+v %v", canceled, err)
    }
}

func TestPriorityRequiresQueueBeforeSync(t *testing.T) {
    q, remote, _, _, _ := queueClientFixture(t)
    q.Remote = stopQueueProbe(func(config.Target, string, wire.Request) (queue.Result, error) {
        return queue.Result{}, &ssh.RemoteError{Code: "QUEUE_NOT_ENABLED"}
    })
    got, err := q.Projects.Run(t.Context(), RunInput{Priority: new(0)}, nil)
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Message != "run_priority_requires_queue" || got.Run != nil || len(*remote.order) != 0 {
        t.Fatal(got, err, *remote.order)
    }
}

func TestQueueEnqueueOnlyRollsBackOnDefiniteRejection(t *testing.T) {
    for _, tc := range []struct {
        name    string
        failure error
        want    string
    }{
        {"remote_rejection", &ssh.RemoteError{Code: "QUEUE_INPUT_NOT_PREPARED"}, "preparing"},
        {"typed_rejection", fault.New("QUEUE_INPUT_NOT_PREPARED", "queue_operation_failed", nil), "preparing"},
        {"remote_unconfirmed", &ssh.RemoteError{Code: "QUEUE_COORDINATOR_UNCONFIRMED"}, "uncertain"},
        {"transport_unconfirmed", fault.New("SSH_FAILED", "ssh_failed", nil), "uncertain"},
    } {
        t.Run(tc.name, func(t *testing.T) {
            q, remote, _, _, _ := queueClientFixture(t)
            remote.onEnqueue = func(wire.Request) error { return tc.failure }
            result, err := q.Projects.Run(t.Context(), RunInput{}, nil)
            if !errors.Is(err, tc.failure) || result.Run == nil || result.Run.Submission != tc.want {
                t.Fatalf("enqueue outcome: %+v %v, want %q", result.Run, err, tc.want)
            }
            saved, err := q.Projects.State.Run(result.Run.Ref.ProjectID, result.Run.ID)
            if err != nil || saved.Submission != tc.want || saved.AttemptedAt != nil {
                t.Fatalf("enqueue state: %+v %v, want %q", saved, err, tc.want)
            }
        })
    }
}

func TestQueueCloudIdentityIsIndependentOfLocalAccountAliases(t *testing.T) {
    ctx := context.Background()
    original := config.Target{Cloud: &cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "old-alias", ID: "instance-1"}}}
    alias := config.Target{Cloud: &cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "new-alias", ID: "instance-1"}}}
    clone := config.Target{Cloud: &cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "old-alias", ID: "instance-2"}}}
    if queueHostBinding(original) != queueHostBinding(alias) {
        t.Fatal("local account aliases split machine identity")
    }
    path := filepath.Join(t.TempDir(), "queue", "state.sqlite3")
    first, err := queuestate.Open(ctx, path, queuestate.Identity{Host: "same-host-uid", Binding: queueHostBinding(original)}, true)
    if err != nil {
        t.Fatal(err)
    }
    defer first.Close()
    same, err := queuestate.Open(ctx, path, queuestate.Identity{Host: "same-host-uid", Binding: queueHostBinding(alias)}, false)
    if err != nil {
        t.Fatal(err)
    }
    defer same.Close()
    if first.TargetID != same.TargetID {
        t.Fatal("same instance split capacity ledger")
    }
    if _, err = queuestate.Open(ctx, path, queuestate.Identity{Host: "same-host-uid", Binding: queueHostBinding(clone)}, true); err == nil {
        t.Fatal("cloned instance inherited donor ledger")
    }
}

func TestQueueRunCanBeObservedDirectlyWithoutQueueShow(t *testing.T) {
    for _, phase := range []string{"prepared", "running", "unknown"} {
        t.Run(phase, func(t *testing.T) {
            q, remote, _, _, _ := queueClientFixture(t)
            ctx := context.Background()
            result, err := q.Projects.Run(ctx, RunInput{}, nil)
            if err != nil {
                t.Fatal(err)
            }
            ref, err := q.Projects.State.Run(result.Run.Queue.ProjectID, result.Run.ID)
            if err != nil {
                t.Fatal(err)
            }
            e, err := remote.store.Run(ctx, result.Run.Queue.RunID)
            if err != nil {
                t.Fatal(err)
            }
            record := &wire.RunRecord{FormatVersion: 1, Request: wire.Request{FormatVersion: 1, Version: wire.Version, Root: ref.RemoteDir, ProjectID: ref.ProjectID, RunID: ref.ID}, Status: "starting", Phase: "prepared", CreatedAt: ref.CreatedAt}
            if phase != "prepared" {
                selected, err := remote.store.Reserve(ctx)
                if err != nil || len(selected) != 1 {
                    t.Fatal(err)
                }
                e, err = remote.store.MarkAttempted(ctx, result.Run.Queue.RunID)
                if err != nil {
                    t.Fatal(err)
                }
                if _, err = remote.store.Confirm(ctx, result.Run.Queue.RunID, false); err != nil {
                    t.Fatal(err)
                }
                record.Request.QueueTargetID = e.Request.TargetID
                record.Request.AttemptedAt = e.Request.AttemptedAt
                record.Request.Args = e.Execution.Args
                record.Request.Env = e.Execution.Env
                record.Request.Outputs = e.Execution.Outputs
                record.Status = phase
                record.Phase = "command"
                record.SupervisorPID = 123
                record.SupervisorStart = "12345"
                record.BootID = "boot"
                if phase == "unknown" {
                    record.Reason = "SUPERVISOR_LOST"
                }
            }
            q.Projects.Runs.Remote = remoteStub{observe: func(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error) {
                return wire.Observation{Record: record}, nil
            }}
            observed, err := q.Projects.Runs.Observe(ctx, ref, 0, 0, true)
            if err != nil || observed.QueryError != "" {
                t.Fatalf("valid queue-owned Run not observable: %+v %v", observed, err)
            }
            saved, err := q.Projects.State.Run(ref.ProjectID, ref.ID)
            if err != nil {
                t.Fatal(err)
            }
            if phase == "prepared" {
                if saved.Submission != "queued" || saved.AttemptedAt != nil || observed.Phase != "prepared" {
                    t.Fatalf("input preparation was treated as acceptance: %+v %+v", saved, observed)
                }
            } else {
                if saved.Submission != "submitted" || observed.Submission != "submitted" || saved.AttemptedAt == nil || !saved.AttemptedAt.Equal(*e.Request.AttemptedAt) || observed.Status != phase {
                    t.Fatalf("verified admission lost: %+v %+v", saved, observed)
                }
            }
        })
    }
}

func TestRunWaitHandlesQueueCancellation(t *testing.T) {
    // 1. Canceled before start returns Reason="QUEUE_CANCELED".
    t.Run("queue_canceled", func(t *testing.T) {
        q, remote, _, _, _ := queueClientFixture(t)
        ctx := context.Background()
        remote.onShow = func() {
            entries, _, _ := remote.store.List(ctx, 10)
            if len(entries) > 0 {
                _, _ = remote.store.Cancel(ctx, entries[0].Request, entries[0].Execution)
            }
        }
        in := RunInput{Wait: true, JobKey: new("cancel")}
        res, err := q.Projects.Run(ctx, in, nil)
        if err != nil || res.Run == nil || res.Run.Status != "stopped" || res.Run.Reason != "QUEUE_CANCELED" {
            t.Fatalf("expected QUEUE_CANCELED, got res=%+v err=%v", res.Run, err)
        }
        calls := len(remote.targets)
        duplicate, err := q.Projects.Run(ctx, in, nil)
        if err == nil || duplicate.Run == nil || duplicate.Run.ID != res.Run.ID || !duplicate.Run.QueueCanceled() || len(remote.targets) != calls {
            t.Fatalf("key conflict did not preserve the local cancellation: %+v %v", duplicate, err)
        }
    })

    // 2. Context cancellation while waiting in queue returns OBSERVATION_CANCELED.
    t.Run("observation_canceled", func(t *testing.T) {
        q, remote, _, _, _ := queueClientFixture(t)
        ctx, cancel := context.WithCancel(context.Background())
        defer cancel()
        remote.onShow = func() { cancel() }
        _, err := q.Projects.Run(ctx, RunInput{Wait: true}, nil)
        var f *fault.Error
        if !errors.As(err, &f) || f.Code != "OBSERVATION_CANCELED" {
            t.Fatalf("expected OBSERVATION_CANCELED, got %v", err)
        }
    })

}

func TestQueuedLogsSnapshotDoesNotAddARunObservation(t *testing.T) {
    q, remote, _, _, _ := queueClientFixture(t)
    result, err := q.Projects.Run(t.Context(), RunInput{}, nil)
    if err != nil {
        t.Fatal(err)
    }
    // No Run observer is configured: a queued snapshot may only read admission.
    logs, err := q.Projects.Logs(t.Context(), LogsInput{ID: result.Run.ID}, LogsFeedback{})
    if err != nil || logs.View.Status != "queued" || logs.View.Queue == nil || logs.View.Queue.State != "queued" ||
        logs.View.Log != nil || !slices.Equal((*remote.order)[len(*remote.order)-1:], []string{"show"}) {
        t.Fatalf("logs did not report queue state: %+v %v", logs.View, err)
    }
    obs, err := q.Projects.State.RunObservation(result.Run.Ref.ProjectID, result.Run.ID)
    if err != nil || obs.Last != nil || obs.Failure != nil {
        t.Fatalf("queue-only logs overwrote execution facts: %+v %v", obs, err)
    }
}

func TestQueuedLogsFollowWaitsForDispatchOrCancellation(t *testing.T) {
    for _, final := range []string{"submitted", "canceled", "interrupted"} {
        t.Run(final, func(t *testing.T) {
            ctx, cancel := context.WithCancel(t.Context())
            defer cancel()
            q, remote, _, _, _ := queueClientFixture(t)
            result, err := q.Projects.Run(ctx, RunInput{}, nil)
            if err != nil {
                t.Fatal(err)
            }
            id := result.Run.ID
            shows, follows, ends := 0, 0, 0
            remote.onShow = func() {
                shows++
                if shows != 1 {
                    return
                }
                switch final {
                case "submitted":
                    if entries, err := remote.store.Reserve(ctx); err != nil || len(entries) != 1 {
                        t.Fatal(entries, err)
                    }
                    if _, err := remote.store.MarkAttempted(ctx, id); err != nil {
                        t.Fatal(err)
                    }
                    if _, err := remote.store.Confirm(ctx, id, false); err != nil {
                        t.Fatal(err)
                    }
                case "canceled":
                    if _, err := q.CancelQueuedRun(ctx, result.Run.Ref, true); err != nil {
                        t.Fatal(err)
                    }
                case "interrupted":
                    cancel()
                }
            }
            q.Projects.Runs.Remote = remoteStub{follow: func(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool, _ func(wire.LogEvent) error) error {
                follows++
                if shows != 1 || req.WaitMillis != 0 {
                    t.Fatalf("logs -f must wait for dispatch and follow without a duration cap: shows=%d wait=%d", shows, req.WaitMillis)
                }
                return nil
            }}
            logs, err := q.Projects.Logs(ctx, LogsInput{ID: result.Run.ID, Follow: true}, LogsFeedback{Emit: func(v execution.View, kind string) error {
                if kind != "end" || final != "canceled" || v.Status != "stopped" || v.Reason != "QUEUE_CANCELED" {
                    t.Fatalf("unexpected follow event %q: %+v", kind, v)
                }
                ends++
                return nil
            }})
            switch final {
            case "submitted":
                if err != nil || follows != 1 {
                    t.Fatal(follows, err)
                }
            case "canceled":
                if err != nil || follows != 0 || ends != 1 || logs.View.Status != "stopped" || logs.View.Reason != "QUEUE_CANCELED" {
                    t.Fatal(follows, ends, logs.View, err)
                }
            case "interrupted":
                var stopped *fault.Error
                if follows != 0 || !errors.As(err, &stopped) || stopped.Code != "OBSERVATION_CANCELED" {
                    t.Fatal(follows, err)
                }
            }
        })
    }
}
