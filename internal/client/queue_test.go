package client

import (
    "context"
    "encoding/json"
    "errors"
    "os"
    "path/filepath"
    "slices"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/queue"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
    queuestate "github.com/elebirds/loaf/internal/state/queue"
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
}

func (s *queueTransfer) Sync(_ context.Context, _ config.Target, _ string, root string, input ssh.SyncInput, _ bool) (ssh.Transfer, error) {
    *s.order = append(*s.order, "sync")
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
}

func (r *queueRemote) QueueControl(ctx context.Context, target config.Target, _ string, req wire.Request, _ bool) (queue.Result, error) {
    r.targets = append(r.targets, target.Destination)
    c := req.Queue
    *r.order = append(*r.order, c.Action)
    var result queue.Result
    var err error
    switch c.Action {
    case "status":
    case "prepare":
        e, eErr := r.store.Prepare(ctx, *c.Request, *c.Execution)
        result.Request = &e.Request
        err = eErr
    case "enqueue":
        if _, ok := r.transfer.snapshots[req.RunID]; !ok {
            return result, errors.New("input not transferred")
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
    order := []string{}
    transfer := &queueTransfer{order: &order, snapshots: map[string][]byte{}}
    checker := &queueCheck{}
    runs := &execution.Service{Index: state, Metadata: state, Check: checker, Runner: func(context.Context, config.Target, string, bool) (string, error) { return "/runner", nil }, Send: transfer}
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
    result, err := submitQueuedForTest(ctx, q, RunInput{})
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
    runs, err := q.Projects.State.Runs(result.Run.Queue.ProjectID)
    if err != nil || len(runs) != 1 || runs[0].ID != saved.ID {
        t.Fatalf("queued run not visible in Runs(): %+v %v", runs, err)
    }
    data, _ := json.Marshal(result)
    if strings.Contains(string(data), "not-public") || strings.Contains(string(data), "TOKEN") {
        t.Fatalf("execution environment leaked: %s", data)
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
    result, err := submitQueuedForTest(ctx, q, RunInput{})
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "QUEUE_ENQUEUE_UNCONFIRMED" || result.Run == nil || result.Run.QueueRequestID == "" {
        t.Fatalf("lost identity: %+v %v", result, err)
    }
    q.Projects.Settings.Targets = map[string]config.Target{"other": {Destination: "wrong-host", RemoteBase: "/other"}}
    recovered, err := q.ObserveQueue(ctx, result.Run.Ref, true)
    if err != nil || recovered.State != "queued" || recovered.RunID != result.Run.ID {
        t.Fatalf("did not recover original request: %+v %v", recovered, err)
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

func TestQueueSyncFailureKeepsPreparingRequestCancelable(t *testing.T) {
    q, remote, transfer, _, _ := queueClientFixture(t)
    transfer.err = errors.New("copy failed")
    result, err := submitQueuedForTest(context.Background(), q, RunInput{})
    if err == nil || result.Run == nil || result.Run.QueueRequestID == "" {
        t.Fatalf("missing prepare identity: %+v %v", result, err)
    }
    if slices.Contains(*remote.order, "enqueue") {
        t.Fatal("failed source was admitted")
    }
    canceled, err := q.CancelQueuedRun(context.Background(), result.Run.Ref, true)
    if err != nil || canceled.State != "canceled" {
        t.Fatalf("preparation cannot be canceled: %+v %v", canceled, err)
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
                selected, err := remote.store.Reserve(ctx, queue.FIFO{})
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

    // 3. Unconfirmed state with AttemptedAt != nil breaks into Follow instead of spinning forever.
    t.Run("breaks_on_attempted_unconfirmed", func(t *testing.T) {
        q, remote, _, _, _ := queueClientFixture(t)
        ctx := context.Background()
        yes := true
        wait := "5s"
        followed := false
        q.Projects.Runs.Remote = queuedRunObserverFollow{onFollow: func() { followed = true }}
        remote.onShow = func() {
            entries, _, _ := remote.store.List(ctx, 10)
            if len(entries) > 0 && entries[0].Request.State == "queued" {
                _, _ = remote.store.Reserve(ctx, queue.FIFO{})
                _, _ = remote.store.MarkAttempted(ctx, entries[0].Request.ID)
            }
        }
        _, err := q.Projects.Run(ctx, RunInput{Queue: &yes, Wait: &wait}, RunFeedback{
            Log: func(execution.View, string) error { return nil },
        })
        if err != nil || !followed {
            t.Fatalf("expected Follow to run once AttemptedAt is set (even in unconfirmed/dispatching): followed=%v err=%v", followed, err)
        }
    })
}

type queuedRunObserverFollow struct {
    onFollow func()
}

func (r queuedRunObserverFollow) Control(context.Context, config.Target, string, wire.Request, bool) (*wire.RunRecord, error) {
    return nil, nil
}
func (r queuedRunObserverFollow) Observe(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error) {
    return wire.Observation{}, nil
}
func (r queuedRunObserverFollow) Follow(context.Context, config.Target, string, wire.Request, bool, func(wire.LogEvent) error) error {
    if r.onFollow != nil {
        r.onFollow()
    }
    return nil
}
