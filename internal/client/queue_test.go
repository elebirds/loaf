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
    *r.order = append(*r.order, c.Action)
    var result queue.Result
    var err error
    switch c.Action {
    case "status":
    case "enable":
        r.enabled = c
    case "prepare":
        e, eErr := r.store.Prepare(ctx, *c.Request, *c.Execution)
        result.Request = &e.Request
        err = eErr
    case "enqueue":
        if _, ok := r.transfer.snapshots[req.RunID]; !ok {
            return result, errors.New("input not transferred")
        }
        if r.onEnqueue != nil {
            if err := r.onEnqueue(req); err != nil {
                return result, err
            }
        }
        e, eErr := r.store.Admit(ctx, c.ID)
        result.Request = &e.Request
        err = eErr
        if r.loseEnqueue {
            result.Request = nil
            return result, errors.New("confirmation lost")
        }
    case "show":
        e, eErr := r.store.Entry(ctx, c.ID)
        result.Request = &e.Request
        err = eErr
        if r.onShow != nil {
            r.onShow()
        }
    case "cancel":
        var e queuestate.Entry
        var eErr error
        if c.Request != nil {
            e, eErr = r.store.CancelUnprepared(ctx, *c.Request, queue.Execution{Version: wire.Version, Root: req.Root})
        } else {
            e, eErr = r.store.Cancel(ctx, c.ID)
        }
        result.Request = &e.Request
        err = eErr
    case "list":
        entries, more, eErr := r.store.List(ctx, c.Limit)
        err = eErr
        result.HasMore = more
        for _, e := range entries {
            result.Requests = append(result.Requests, e.Request)
        }
    case wire.QueueActionListRuns:
        if c.TargetID == "" || c.TargetID != r.store.TargetID {
            return result, errors.New("unbound queue list")
        }
        for _, id := range req.RunIDs {
            e, eErr := r.store.Run(ctx, id)
            if eErr != nil {
                return result, eErr
            }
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
    base := RunInput{Queue: new(true), Env: []string{"TOKEN=private-overridden", "VALUE=contains=equals", "TOKEN=private-final", "EMPTY="}}
    previewInput := base
    previewInput.DryRun = true
    preview, err := c.Run(t.Context(), previewInput, RunFeedback{})
    if err != nil || preview.Preview == nil || !slices.Equal(preview.Preview.EnvironmentKeys, []string{"EMPTY", "TOKEN", "VALUE"}) {
        t.Fatalf("queued preview: %+v %v", preview.Preview, err)
    }
    refs := []task.RunRef{}
    public := []any{preview.Preview}
    for range 2 {
        got, err := c.Run(t.Context(), base, RunFeedback{})
        if err != nil || got.Run == nil {
            t.Fatalf("queued run: %+v %v", got, err)
        }
        stored, err := remote.store.Entry(t.Context(), got.Run.QueueRequestID)
        if err != nil || !maps.Equal(stored.Execution.Env, map[string]string{"TOKEN": "private-final", "VALUE": "contains=equals", "EMPTY": ""}) {
            t.Fatal("queue did not freeze the effective private execution environment", err)
        }
        refs = append(refs, got.Run.Ref)
        public = append(public, got.Run)
    }
    c.Settings.Targets["lab"] = config.Target{Destination: "replacement-host"}
    order := len(*remote.order)
    result, err := q.ListQueue(t.Context(), refs, true)
    if err != nil || len(result) != 2 || !slices.Equal((*remote.order)[order:], []string{wire.QueueActionListRuns}) ||
        remote.targets[len(remote.targets)-1] != "original-host" {
        t.Fatalf("batch admission read: %+v %v, calls=%v, targets=%v", result, err, *remote.order, remote.targets)
    }
    public = append(public, result)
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
    if err := os.WriteFile(filepath.Join(root, "loaf.toml"), []byte("target='lab'\n[run]\ncommand='python3 train.py'\n[run.env]\nTOKEN='not-public'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(root, "input.txt"), []byte("original"), 0600); err != nil {
        t.Fatal(err)
    }
    settings := config.Global{Targets: map[string]config.Target{"lab": {Destination: "original-host", RemoteBase: "/remote/projects"}}}
    state := local.New(t.TempDir())
    t.Cleanup(func() { state.Close() })
    order := []string{}
    transfer := &queueTransfer{order: &order, snapshots: map[string][]byte{}}
    checker := &queueCheck{}
    runs := &execution.Service{Index: state, Metadata: state, Observations: state, Check: checker, Runner: func(context.Context, config.Target, string, bool) (string, error) { return "/runner", nil }, Send: transfer}
    project := &Projects{Config: config.New(t.TempDir(), "", ""), State: state, Settings: settings, Runs: runs, CWD: root}
    store, err := queuestate.Open(context.Background(), filepath.Join(t.TempDir(), "queue", "state.sqlite3"), queuestate.Identity{Host: "fixture"}, true)
    if err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { store.Close() })
    remote := &queueRemote{store: store, order: &order, transfer: transfer}
    return NewQueueService(project, remote), remote, transfer, checker, root
}

func submitQueuedForTest(ctx context.Context, q *Queues, in RunInput) (RunResult, error) {
    yes := true
    zero := "0s"
    in.Queue = &yes
    if in.Wait == nil {
        in.Wait = &zero
    }
    return q.Projects.Run(ctx, in, RunFeedback{})
}

func TestQueueSubmitFreezesInputAndMarksQueued(t *testing.T) {
    q, remote, transfer, _, root := queueClientFixture(t)
    ctx := context.Background()
    remote.onEnqueue = func(req wire.Request) error {
        ref, err := q.Projects.State.Run(req.ProjectID, req.RunID)
        if err != nil || ref.Submission != "uncertain" || ref.AttemptedAt != nil || ref.QueueRequestID != req.Queue.ID {
            t.Fatalf("admission crossed SSH before the uncertain locator was saved: %+v %v", ref, err)
        }
        return nil
    }
    result, err := submitQueuedForTest(ctx, q, RunInput{Name: "Pilot 1", JobKey: new("sweep/pilot-1"), MaxRuntime: new("90s")})
    if err != nil {
        t.Fatal(err)
    }
    if result.Run == nil || result.Run.Queue == nil || result.Run.Queue.State != "queued" || result.Run.Submission != "queued" {
        t.Fatalf("admission status unexpected: %+v", result)
    }
    if !slices.Equal(*remote.order, []string{"status", "prepare", "sync", "enqueue"}) {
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
    if saved.QueueRequestID != result.Run.Queue.ID {
        t.Fatal("Run locator lost its frozen queue identity")
    }
    prepared, err := remote.store.Run(ctx, saved.ID)
    if err != nil || prepared.Execution.JobKey != "sweep/pilot-1" || prepared.Execution.Name != "Pilot 1" ||
        prepared.Execution.Target != "lab" || prepared.Execution.MaxRuntimeMillis != 90000 || prepared.Execution.AutoStop {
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

func TestQueueEnablePreservesOmittedValuesAndClearsAnExplicitEmptyWebhook(t *testing.T) {
    q, remote, _, checker, _ := queueClientFixture(t)
    ctx := t.Context()
    for _, value := range []int{-1, 0, 17} {
        if _, err := q.Enable(ctx, QueueEnableInput{Slots: 1, GPUsPerSlot: &value}); err == nil {
            t.Fatalf("accepted gpus-per-slot=%d", value)
        }
    }
    if len(checker.targets) != 0 {
        t.Fatalf("invalid capacity reached SSH: %v", checker.targets)
    }
    if _, err := q.Enable(ctx, QueueEnableInput{Slots: 1, IdleShutdown: new(time.Duration(0))}); err != nil {
        t.Fatal(err)
    }
    cmd := remote.enabled
    if cmd == nil || cmd.GPUsPerSlot != nil || cmd.ClearWebhook || cmd.IdleShutdownMillis == nil || *cmd.IdleShutdownMillis != 0 {
        t.Fatalf("omission or explicit 0s changed meaning: %+v", cmd)
    }
    q.Projects.Settings.Notify = config.NotifySettings{Webhook: "https://example.invalid/hook", BearerEnv: "UNSET_TOKEN"}
    q.Projects.LookupEnv = func(string) (string, bool) {
        t.Error("explicit webhook clear looked up the old bearer")
        return "", false
    }
    if _, err := q.Enable(ctx, QueueEnableInput{Slots: 1, GPUsPerSlot: new(2), Webhook: new("  ")}); err != nil {
        t.Fatal(err)
    }
    cmd = remote.enabled
    if cmd == nil || !cmd.ClearWebhook || cmd.WebhookURL != "" || cmd.WebhookBearer != "" || cmd.IdleShutdownMillis != nil ||
        cmd.GPUsPerSlot == nil || *cmd.GPUsPerSlot != 2 {
        t.Fatalf("clear/explicit GPU width not sent independently: %+v", cmd)
    }
}

func TestQueueListPreservesBoundedCoverage(t *testing.T) {
    q, _, _, _, _ := queueClientFixture(t)
    ctx := context.Background()
    first, err := submitQueuedForTest(ctx, q, RunInput{})
    if err != nil {
        t.Fatal(err)
    }
    second, err := submitQueuedForTest(ctx, q, RunInput{})
    if err != nil {
        t.Fatal(err)
    }
    if _, err = q.CancelQueuedRun(ctx, first.Run.Ref, true); err != nil {
        t.Fatal(err)
    }
    result, err := q.List(ctx, QueueListInput{Limit: 1})
    if err != nil || !result.HasMore || len(result.Requests) != 1 || result.Requests[0].ID != second.Run.Queue.ID {
        t.Fatalf("list lost live work or coverage: %+v %v", result, err)
    }
}

func TestQueueLostAdmissionConfirmationRecoversOriginalBinding(t *testing.T) {
    q, remote, transfer, _, _ := queueClientFixture(t)
    ctx := context.Background()
    remote.loseEnqueue = true
    result, err := submitQueuedForTest(ctx, q, RunInput{Tags: []string{"sweep"}})
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "QUEUE_ENQUEUE_UNCONFIRMED" || result.Run == nil || result.Run.QueueRequestID == "" || result.Run.Submission != "uncertain" {
        t.Fatalf("lost identity: %+v %v", result, err)
    }
    ref := result.Run.Ref
    refs, err := q.Projects.Runs.Freeze(ref.ProjectID, nil, []string{"sweep"})
    if err != nil || len(refs) != 1 || refs[0].ID != ref.ID || refs[0].Submission != "uncertain" || refs[0].AttemptedAt != nil {
        t.Fatalf("unconfirmed admission vanished from tag wait: %+v %v", refs, err)
    }
    q.Projects.Settings.Targets = map[string]config.Target{"other": {Destination: "wrong-host", RemoteBase: "/other"}}
    recovered, err := q.ObserveQueue(ctx, result.Run.Ref, true)
    if err != nil || recovered.State != "queued" || recovered.RunID != result.Run.ID {
        t.Fatalf("did not recover original request: %+v %v", recovered, err)
    }
    history, err := q.Projects.PS(ctx, PSInput{})
    if err != nil || len(history.History.Runs) != 1 || history.History.Runs[0].Status != "queued" || history.History.Runs[0].ID != ref.ID {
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

func TestQueueInterruptedSyncKeepsPreparingRequestHiddenButCancelable(t *testing.T) {
    q, remote, transfer, _, _ := queueClientFixture(t)
    ctx, cancel := context.WithCancel(t.Context())
    defer cancel()
    transfer.err = context.Canceled
    transfer.onSync = cancel
    result, err := submitQueuedForTest(ctx, q, RunInput{Tags: []string{"interrupted"}})
    if !errors.Is(err, context.Canceled) || result.Run == nil || result.Run.QueueRequestID == "" || result.Run.Submission != "preparing" {
        t.Fatalf("missing prepare identity: %+v %v", result, err)
    }
    if slices.Contains(*remote.order, "enqueue") {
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
    waited, err := q.Projects.Wait(t.Context(), WaitInput{Tags: []string{"interrupted"}, Timeout: time.Second}, nil)
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Message != "wait_selection" || waited.Selected != 0 {
        t.Fatalf("interrupted preparation polluted tag wait: %+v %v", waited, err)
    }
    canceled, err := q.CancelQueuedRun(t.Context(), ref, true)
    if err != nil || canceled.State != "canceled" {
        t.Fatalf("preparation cannot be canceled: %+v %v", canceled, err)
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
            result, err := submitQueuedForTest(t.Context(), q, RunInput{})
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

func TestQueueDryRunDoesNotRequireRemoteOrWriteState(t *testing.T) {
    q, _, _, _, _ := queueClientFixture(t)
    q.Remote = nil
    q.Projects.Runs = nil
    result, err := submitQueuedForTest(context.Background(), q, RunInput{DryRun: true})
    if err != nil || result.Preview == nil || result.Run != nil {
        t.Fatalf("preview=%+v error=%v", result, err)
    }
    if _, err = os.Stat(q.Projects.State.Path); !os.IsNotExist(err) {
        t.Fatalf("preview wrote state: %v", err)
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

type queuedRunObserver struct{ record *wire.RunRecord }

func (r queuedRunObserver) Control(context.Context, config.Target, string, wire.Request, bool) (*wire.RunRecord, error) {
    return r.record, nil
}
func (r queuedRunObserver) Observe(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error) {
    return wire.Observation{Record: r.record}, nil
}
func (r queuedRunObserver) Follow(context.Context, config.Target, string, wire.Request, bool, func(wire.LogEvent) error) error {
    return nil
}

func TestQueueRunCanBeObservedDirectlyWithoutQueueShow(t *testing.T) {
    for _, phase := range []string{"prepared", "running", "unknown"} {
        t.Run(phase, func(t *testing.T) {
            q, remote, _, _, _ := queueClientFixture(t)
            ctx := context.Background()
            result, err := submitQueuedForTest(ctx, q, RunInput{})
            if err != nil {
                t.Fatal(err)
            }
            ref, err := q.Projects.State.Run(result.Run.Queue.ProjectID, result.Run.ID)
            if err != nil {
                t.Fatal(err)
            }
            e, err := remote.store.Entry(ctx, result.Run.Queue.ID)
            if err != nil {
                t.Fatal(err)
            }
            record := &wire.RunRecord{FormatVersion: 1, Request: wire.Request{FormatVersion: 1, Version: wire.Version, Root: ref.RemoteDir, ProjectID: ref.ProjectID, RunID: ref.ID}, Status: "starting", Phase: "prepared", CreatedAt: ref.CreatedAt}
            if phase != "prepared" {
                selected, err := remote.store.Reserve(ctx)
                if err != nil || len(selected) != 1 {
                    t.Fatal(err)
                }
                e, err = remote.store.MarkAttempted(ctx, result.Run.Queue.ID)
                if err != nil {
                    t.Fatal(err)
                }
                if _, err = remote.store.Confirm(ctx, result.Run.Queue.ID, false); err != nil {
                    t.Fatal(err)
                }
                record.Request.QueueRequestID = e.Request.ID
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
            q.Projects.Runs.Remote = queuedRunObserver{record: record}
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

func TestRunQueuedWithLogFeedbackMatchesObserveLifecycleContracts(t *testing.T) {
    // 1. Canceled before start returns Reason="QUEUE_CANCELED".
    t.Run("queue_canceled", func(t *testing.T) {
        q, remote, _, _, _ := queueClientFixture(t)
        ctx := context.Background()
        yes := true
        wait := "5s"
        remote.onShow = func() {
            entries, _, _ := remote.store.List(ctx, 10)
            if len(entries) > 0 {
                _, _ = remote.store.Cancel(ctx, entries[0].Request.ID)
            }
        }
        // First show returns queued, onShow cancels it, next show sees canceled!
        // Even simpler: cancel right before show returns by checking inside onShow on 1st call.
        res, err := q.Projects.Run(ctx, RunInput{Queue: &yes, Wait: &wait}, RunFeedback{
            Log: func(execution.View, string) error { return nil },
        })
        if err != nil || res.Run == nil || res.Run.Status != "stopped" || res.Run.Reason != "QUEUE_CANCELED" {
            t.Fatalf("expected QUEUE_CANCELED, got res=%+v err=%v", res.Run, err)
        }
    })

    // 2. Context cancellation while waiting in queue returns OBSERVATION_CANCELED.
    t.Run("observation_canceled", func(t *testing.T) {
        q, remote, _, _, _ := queueClientFixture(t)
        ctx, cancel := context.WithCancel(context.Background())
        defer cancel()
        yes := true
        wait := "10s"
        remote.onShow = func() { cancel() }
        _, err := q.Projects.Run(ctx, RunInput{Queue: &yes, Wait: &wait}, RunFeedback{
            Log: func(execution.View, string) error { return nil },
        })
        var f *fault.Error
        if !errors.As(err, &f) || f.Code != "OBSERVATION_CANCELED" {
            t.Fatalf("expected OBSERVATION_CANCELED, got %v", err)
        }
    })

    t.Run("waits_past_dispatch_attempt_before_following_unconfirmed", func(t *testing.T) {
        q, remote, _, _, _ := queueClientFixture(t)
        ctx := context.Background()
        yes := true
        wait := "5s"
        shows, follows := 0, 0
        q.Projects.Runs.Remote = queuedRunObserverFollow{onFollow: func(req wire.Request) {
            follows++
            if shows != 3 || req.WaitMillis <= 0 {
                t.Fatalf("Follow started before dispatch settled or lost its observation budget: shows=%d wait=%d", shows, req.WaitMillis)
            }
        }}
        remote.onShow = func() {
            shows++
            switch shows {
            case 1:
                entries, err := remote.store.Reserve(ctx)
                if err != nil || len(entries) != 1 {
                    t.Fatal(entries, err)
                }
                if _, err := remote.store.MarkAttempted(ctx, entries[0].Request.ID); err != nil {
                    t.Fatal(err)
                }
            case 2:
                entries, err := remote.store.Active(ctx)
                if err != nil || len(entries) != 1 {
                    t.Fatal(entries, err)
                }
                if _, err := remote.store.Unconfirmed(ctx, entries[0].Request.ID, "QUEUE_DISPATCH_UNCONFIRMED"); err != nil {
                    t.Fatal(err)
                }
            }
        }
        _, err := q.Projects.Run(ctx, RunInput{Queue: &yes, Wait: &wait}, RunFeedback{
            Log: func(execution.View, string) error { return nil },
        })
        if err != nil || follows != 1 {
            t.Fatalf("expected one Follow after unconfirmed dispatch: follows=%d err=%v", follows, err)
        }
    })
}

type queuedRunObserverFollow struct {
    onFollow func(wire.Request)
}

func (r queuedRunObserverFollow) Control(context.Context, config.Target, string, wire.Request, bool) (*wire.RunRecord, error) {
    return nil, nil
}
func (r queuedRunObserverFollow) Observe(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error) {
    return wire.Observation{}, nil
}
func (r queuedRunObserverFollow) Follow(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool, _ func(wire.LogEvent) error) error {
    if r.onFollow != nil {
        r.onFollow(req)
    }
    return nil
}

func TestQueuedLogsSnapshotDoesNotAddARunObservation(t *testing.T) {
    q, remote, _, _, _ := queueClientFixture(t)
    result, err := submitQueuedForTest(t.Context(), q, RunInput{})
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
            result, err := submitQueuedForTest(ctx, q, RunInput{})
            if err != nil {
                t.Fatal(err)
            }
            id := result.Run.QueueRequestID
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
                    if _, err := remote.store.Cancel(ctx, id); err != nil {
                        t.Fatal(err)
                    }
                case "interrupted":
                    cancel()
                }
            }
            q.Projects.Runs.Remote = queuedRunObserverFollow{onFollow: func(req wire.Request) {
                follows++
                if shows < 2 || req.WaitMillis != 0 {
                    t.Fatalf("logs -f must wait for dispatch and follow without a duration cap: shows=%d wait=%d", shows, req.WaitMillis)
                }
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
