package remote

import (
    "context"
    "database/sql"
    "errors"
    "io"
    "os"
    "path/filepath"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/queue"
    "github.com/elebirds/loaf/internal/queue/coordinator"
    queuestate "github.com/elebirds/loaf/internal/state/queue"
    remotestate "github.com/elebirds/loaf/internal/state/remote"
    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

func queueFixture(t *testing.T) (string, queuestate.Identity, *queuestate.Store) {
    t.Helper()
    t.Setenv("HOME", t.TempDir())
    directory, err := QueueDirectory()
    if err != nil {
        t.Fatal(err)
    }
    identity, err := queueIdentity("")
    if err != nil {
        t.Fatal(err)
    }
    store, err := queuestate.Open(context.Background(), filepath.Join(directory, "state.sqlite3"), identity, true)
    if err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { store.Close() })
    return directory, identity, store
}

func TestIdleShutdownRequiresNoPreparationsOrProjectActivity(t *testing.T) {
    root, _, store := queueFixture(t)
    ctx := t.Context()
    if _, err := store.ConfigureOptions(ctx, 1, nil, 0, new(int64(1000))); err != nil {
        t.Fatal(err)
    }
    engine := coordinator.Coordinator{Store: store}
    calls := 0
    attempt := func() bool {
        return shutdownIdleQueue(ctx, root, engine, time.Second, func() {
            calls++
            activity, err := lockMachineActivity(false)
            closeLock(activity)
            if !errors.Is(err, unix.EWOULDBLOCK) {
                t.Fatalf("new transfer could start while issuing shutdown: %v", err)
            }
        })
    }
    q := queue.Request{FormatVersion: queue.Version, TargetID: store.TargetID,
        ProjectID: "queued-project", RunID: "r_upload", CreatedAt: time.Now().UTC()}
    if _, err := store.Prepare(ctx, q, queue.Execution{Version: wire.Version, Root: "/queued-project"}); err != nil {
        t.Fatal(err)
    }
    if attempt() || calls != 0 {
        t.Fatal("shutdown while a queue request was still preparing")
    }
    if _, err := store.Cancel(ctx, q.RunID); err != nil {
        t.Fatal(err)
    }
    // A direct project outside the queue's project roots is also protected.
    for _, tc := range []struct {
        name string
        lock func() (io.Closer, error)
    }{
        {"sync", func() (io.Closer, error) { return lockProject(t.TempDir()) }},
        {"pull", func() (io.Closer, error) { return lockData(t.TempDir(), false) }},
    } {
        t.Run(tc.name, func(t *testing.T) {
            lock, err := tc.lock()
            if err != nil {
                t.Fatal(err)
            }
            defer lock.Close()
            if attempt() || calls != 0 {
                t.Fatal("shutdown interrupted a transfer")
            }
        })
    }
    if !attempt() || calls != 1 {
        t.Fatal("idle queue cannot shut down after the locks drain")
    }
}

func TestSameHostResetDoesNotRaceWithDispatchOrCancelBacklog(t *testing.T) {
    root, identity, store := queueFixture(t)
    ctx := t.Context()
    q := queue.Request{FormatVersion: queue.Version, TargetID: store.TargetID,
        ProjectID: "project", RunID: "r_backlog", CreatedAt: time.Now().UTC()}
    if _, err := store.Prepare(ctx, q, queue.Execution{Version: wire.Version, Root: "/project"}); err != nil {
        t.Fatal(err)
    }
    if _, err := store.Admit(ctx, q.RunID); err != nil {
        t.Fatal(err)
    }
    starts := 0
    reset := func() (queue.Result, error) {
        return queueControlAt(ctx, wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Queue: &queue.Command{Action: "reset"}},
            root, identity, func(string) error { starts++; return nil })
    }
    dispatch, err := queueLock(root, "dispatch.lock", true)
    if err != nil {
        t.Fatal(err)
    }
    _, err = reset()
    dispatch.Close()
    expectCode(t, err, "QUEUE_CAPACITY_BUSY")
    if result, err := reset(); err != nil || result.Status == nil || result.Status.Queued != 1 || starts != 1 {
        t.Fatalf("same-host reset lost queued work: %+v starts=%d err=%v", result.Status, starts, err)
    }
}

func TestQueueFrozenCopyCancellationAndNoStartCleanup(t *testing.T) {
    ctx := context.Background()
    directory, identity, store := queueFixture(t)
    root := managedRoot(t)
    if err := updateCache(root, "project", func(cache string, _ *activityLock) error {
        return os.WriteFile(filepath.Join(cache, "input.txt"), []byte("frozen"), 0600)
    }, nil); err != nil {
        t.Fatal(err)
    }
    now := time.Now().UTC()
    request := queue.Request{FormatVersion: 1, TargetID: store.TargetID, ProjectID: "project", RunID: "run", CreatedAt: now}
    input := queue.Execution{Version: wire.Version, Root: root, Args: []string{"/bin/sh", "-c", "touch should-not-run"}, Env: map[string]string{"TOKEN": "private"}, Outputs: []string{"outputs"}}
    call := func(command queue.Command) (queue.Result, error) {
        command.TargetID = request.TargetID
        return queueControlAt(ctx, wire.Request{FormatVersion: 1, Version: wire.Version, Root: root, ProjectID: request.ProjectID, RunID: request.RunID, Queue: &command}, directory, identity, func(string) error { return nil })
    }
    if _, err := call(queue.Command{Action: "prepare", Request: &request, Execution: &input}); err != nil {
        t.Fatal(err)
    }
    e, err := store.Run(ctx, request.RunID)
    if err != nil {
        t.Fatal(err)
    }
    run := queuedExecution(e, "launch")
    if err = QueueRunGuard(run, false); err != nil {
        t.Fatal(err)
    }
    lock, err := lockProject(root)
    if err != nil {
        t.Fatal(err)
    }
    dir, err := runPath(run)
    if err != nil {
        t.Fatal(err)
    }
    _, err = copyWork(ctx, run, dir)
    lock.Close()
    if err != nil {
        t.Fatal(err)
    }
    foreign := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: root, ProjectID: "other", RunID: request.RunID, Queue: &queue.Command{Action: "enqueue", TargetID: store.TargetID}}
    _, err = queueControlAt(ctx, foreign, directory, identity, func(string) error { t.Fatal("dispatched foreign run"); return nil })
    expectCode(t, err, "QUEUE_IDENTITY_MISMATCH")
    if _, err = call(queue.Command{Action: "enqueue"}); err != nil {
        t.Fatal(err)
    }
    if err = updateCache(root, "project", func(cache string, _ *activityLock) error {
        return os.WriteFile(filepath.Join(cache, "input.txt"), []byte("newer"), 0600)
    }, nil); err != nil {
        t.Fatal(err)
    }
    frozen, err := os.ReadFile(filepath.Join(dir, "work", "input.txt"))
    if err != nil || string(frozen) != "frozen" {
        t.Fatalf("input=%q err=%v", frozen, err)
    }
    if _, err = call(queue.Command{Action: "cancel", Request: &request}); err != nil {
        t.Fatal(err)
    }
    if QueueRunGuard(run, true) == nil || QueueRunGuard(run, false) == nil {
        t.Fatal("canceled request admitted delayed launch/copy")
    }
    cleanReq := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: root, ProjectID: request.ProjectID, RunID: request.RunID}
    receipt, err := Clean(ctx, cleanReq)
    if err != nil || receipt == nil || receipt.NoStartAt == nil || receipt.CleanedAt == nil {
        t.Fatalf("receipt=%+v err=%v", receipt, err)
    }
    if _, err = os.Stat(dir); !os.IsNotExist(err) {
        t.Fatalf("payload remains: %v", err)
    }
    if _, err = Clean(ctx, cleanReq); err != nil {
        t.Fatal(err)
    }
    if QueueRunGuard(run, true) == nil {
        t.Fatal("cleanup removed no-start protection")
    }
}

func TestUnrelatedDirectRunDoesNotDependOnQueueIdentity(t *testing.T) {
    _, _, store := queueFixture(t)
    // Construct the actual clone counterexample: a copied database with an old
    // owner must reject its queued Run while not imposing queue on new direct work.
    database, err := sql.Open("sqlite", store.Path)
    if err != nil {
        t.Fatal(err)
    }
    _, err = database.Exec("UPDATE queue_owner SET host_identity='donor'")
    database.Close()
    if err != nil {
        t.Fatal(err)
    }
    if err = QueueRunGuard(wire.Request{RunID: "new-direct-run"}, true); err != nil {
        t.Fatalf("direct Run acquired queue prerequisite: %v", err)
    }
}

func TestQueueControlRejectsProtocolBeforeOpeningStorage(t *testing.T) {
    directory := filepath.Join(t.TempDir(), "not-created")
    for _, req := range []wire.Request{{FormatVersion: 99, Version: wire.Version, Queue: &queue.Command{Action: "enable"}}, {FormatVersion: 1, Version: "other", Queue: &queue.Command{Action: "enable"}}} {
        if _, err := queueControlAt(context.Background(), req, directory, queuestate.Identity{Host: "host"}, func(string) error { return nil }); err == nil {
            t.Fatal("foreign protocol accepted")
        }
    }
    if _, err := os.Stat(directory); !os.IsNotExist(err) {
        t.Fatalf("invalid request created storage: %v", err)
    }
}

func TestQueueListReturnsCoverageWithoutHidingLiveWork(t *testing.T) {
    ctx := context.Background()
    directory, identity, store := queueFixture(t)
    root := managedRoot(t)
    for _, id := range []string{"r_old", "r_live"} {
        _, err := store.Prepare(ctx, queue.Request{FormatVersion: queue.Version, TargetID: store.TargetID, ProjectID: "project", RunID: id, CreatedAt: time.Now().UTC()}, queue.Execution{Version: wire.Version, Root: root, Args: []string{"command"}})
        if err != nil {
            t.Fatal(err)
        }
    }
    if _, err := store.Cancel(ctx, "r_old"); err != nil {
        t.Fatal(err)
    }
    command := queue.Command{Action: "list", Limit: 1}
    result, err := queueControlAt(ctx, wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Queue: &command}, directory, identity, func(string) error { return nil })
    if err != nil || !result.HasMore || len(result.Requests) != 1 || result.Requests[0].RunID != "r_live" {
        t.Fatalf("list lost coverage: %+v %v", result, err)
    }
}

func TestQueuedExecutionCarriesFrozenAdmissionMetadata(t *testing.T) {
    at := time.Now().UTC()
    e := queuestate.Entry{
        Request: queue.Request{TargetID: "target", ProjectID: "project", RunID: "run", AttemptedAt: &at},
        Execution: queue.Execution{
            Version: wire.Version, Root: "/tmp/project", Args: []string{"command"},
            JobKey: "batch/2", Target: "gpu", MaxRuntimeMillis: 7200000,
            AutoStop: true, AutoStopDelayMillis: 60000, WebhookBearer: "test-bearer",
        },
    }
    req := queuedExecution(e, "launch")
    if req.QueueTargetID != e.Request.TargetID || req.AttemptedAt == nil || !req.AttemptedAt.Equal(at) {
        t.Fatalf("missing admission metadata: %+v", req)
    }
    if req.JobKey != e.Execution.JobKey || req.Target != e.Execution.Target ||
        req.MaxRuntimeMillis != e.Execution.MaxRuntimeMillis || !req.AutoStop || req.AutoStopDelayMillis != e.Execution.AutoStopDelayMillis {
        t.Fatalf("missing frozen execution fields: %+v", req)
    }
    r := &wire.RunRecord{Request: req, Status: "running", SupervisorPID: 123}
    if !queueOutcome(e, r).Accepted {
        t.Fatal("matching accepted identity rejected")
    }
    r.Status = "succeeded"
    r.Request.WebhookBearer = ""
    if outcome := queueOutcome(e, r); !outcome.Accepted || !outcome.Terminal {
        t.Fatalf("Supervisor's scrub of a terminal bearer broke queue completion: %+v", outcome)
    }
    r.Request.QueueTargetID = "other"
    if queueOutcome(e, r).Accepted {
        t.Fatal("foreign admission accepted as this Run")
    }
}

func TestQueueDirectorySeparatesFormalV1FromDevelopment(t *testing.T) {
    home := t.TempDir()
    t.Setenv("HOME", home)
    original := wire.Version
    t.Cleanup(func() { wire.Version = original })
    for version, namespace := range map[string]string{
        "dev": "queue-v2", "v1.0.0-rc.2": "queue-v2", "v1.0.0": "queue-stable-v1", "v1.2.1+build": "queue-stable-v1",
    } {
        wire.Version = version
        got, err := QueueDirectory()
        if want := filepath.Join(home, ".local", "share", "loaf", namespace); err != nil || got != want {
            t.Fatalf("%s: directory = %q, want %q, err = %v", version, got, want, err)
        }
    }
}

func TestQueueEnableKeepsIdleShutdownAndWebhookIndependent(t *testing.T) {
    directory, identity, _ := queueFixture(t)
    call := func(command queue.Command) queue.Result {
        t.Helper()
        command.Action = "enable"
        command.GPUs = []string{"0"}
        res, err := queueControlAt(t.Context(), wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Queue: &command}, directory, identity, func(string) error { return nil })
        if err != nil {
            t.Fatal(err)
        }
        return res
    }
    file := filepath.Join(directory, "webhook.json")
    const url = "https://example.invalid/idle"
    call(queue.Command{WebhookURL: url, WebhookBearer: "keep-me", IdleShutdownMillis: new(int64(60000))})
    res := call(queue.Command{IdleShutdownMillis: new(int64(0))})
    if cfg := loadQueueWebhook(directory); cfg.URL != url || cfg.Bearer != "keep-me" || res.Status.IdleShutdownMillis != 0 {
        t.Fatalf("disabling shutdown changed webhook or left shutdown enabled: %+v %+v", cfg, res.Status)
    }
    call(queue.Command{IdleShutdownMillis: new(int64(45000))})
    for range 2 { // Explicit clear also succeeds if the file is already absent.
        res = call(queue.Command{ClearWebhook: true})
        if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) || res.Status.IdleShutdownMillis != 45000 {
            t.Fatalf("clearing webhook did not remove it or changed shutdown policy: %+v %v", res.Status, err)
        }
    }
}

func TestQueueEnableDerivesGPUsPerSlot(t *testing.T) {
    for _, tc := range []struct {
        name     string
        gpus     []string
        slots    int
        explicit *int
        detected bool
        want     int
        wantErr  string
    }{
        {name: "all_detected_gpus_for_one_slot", slots: 1, detected: true, want: 4},
        {name: "two_per_slot", gpus: []string{"0", "1", "2", "3"}, slots: 2, want: 2},
        {name: "one_per_slot", gpus: []string{"0", "1", "2", "3"}, slots: 4, want: 1},
        {name: "oversubscribed", gpus: []string{"0", "1"}, slots: 4, want: 1},
        {name: "cpu_only", slots: 2, want: 1},
        {name: "explicit_override", gpus: []string{"0", "1", "2", "3"}, slots: 1, explicit: new(2), want: 2},
        {name: "impossible_width", gpus: []string{"0", "1"}, slots: 1, explicit: new(3), wantErr: "QUEUE_INVALID_SLOTS"},
        {name: "zero_slots", gpus: []string{"0", "1"}, slots: 0, wantErr: "QUEUE_INVALID_SLOTS"},
    } {
        t.Run(tc.name, func(t *testing.T) {
            dir, identity, _ := queueFixture(t)
            bin := t.TempDir()
            t.Setenv("PATH", bin)
            if tc.detected {
                if err := os.WriteFile(filepath.Join(bin, "nvidia-smi"), []byte("#!/bin/sh\nprintf '0\\n1\\n2\\n3\\n'\n"), 0700); err != nil {
                    t.Fatal(err)
                }
            }
            cmd := queue.Command{Action: "enable", Slots: &tc.slots, GPUs: tc.gpus, GPUsPerSlot: tc.explicit}
            res, err := queueControlAt(t.Context(), wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Queue: &cmd}, dir, identity, func(string) error { return nil })
            if tc.wantErr != "" {
                if err == nil || err.Error() != tc.wantErr {
                    t.Fatalf("enable error = %v, want %q", err, tc.wantErr)
                }
            } else if err != nil || res.Status.GPUsPerSlot != tc.want || res.Status.Slots != tc.slots {
                t.Fatalf("enable: status=%+v, err=%v; want %d GPUs per slot", res.Status, err, tc.want)
            }
        })
    }
}

func TestQueueStatusAndListRebindAnIdleCloneButShowDoesNot(t *testing.T) {
    for _, action := range []string{"status", "list"} {
        t.Run(action, func(t *testing.T) {
            dir, donor, store := queueFixture(t)
            clone := donor
            clone.Host += "-clone"
            r := queue.Request{FormatVersion: queue.Version, RunID: "r_donor", ProjectID: "project", TargetID: store.TargetID, CreatedAt: time.Now().UTC()}
            if _, err := store.Prepare(t.Context(), r, queue.Execution{Version: wire.Version, Root: "/project", Args: []string{"true"}}); err != nil {
                t.Fatal(err)
            }
            call := func(a string) (queue.Result, error) {
                cmd := queue.Command{Action: a, Limit: 10, TargetID: store.TargetID}
                return queueControlAt(t.Context(), wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, RunID: r.RunID, ProjectID: r.ProjectID, Root: "/project", Queue: &cmd}, dir, clone, func(string) error {
                    t.Fatal("clone query woke Coordinator")
                    return nil
                })
            }
            if _, err := call(action); err == nil || err.Error() != "QUEUE_IDENTITY_MISMATCH" {
                t.Fatalf("query adopted unfinished donor work: %v", err)
            }
            if _, err := store.Cancel(t.Context(), r.RunID); err != nil {
                t.Fatal(err)
            }
            if _, err := call("show"); err == nil || err.Error() != "QUEUE_IDENTITY_MISMATCH" {
                t.Fatalf("per-run show adopted an idle clone: %v", err)
            }
            res, err := call(action)
            if err != nil || res.Status == nil || res.Status.TargetID != store.TargetID {
                t.Fatalf("idle clone was not adopted with the same ledger identity: %+v %v", res, err)
            }
            res, err = call("show")
            if err != nil || res.Request == nil || res.Request.State != "canceled" {
                t.Fatalf("history lost after clone rebind: %+v %v", res, err)
            }
        })
    }
}

func TestQueueMachineQueriesWakeBacklogButNotPausedOrPerRunQueries(t *testing.T) {
    for _, action := range []string{"status", "list"} {
        t.Run(action, func(t *testing.T) {
            dir, identity, store := queueFixture(t)
            ctx := t.Context()
            r := queue.Request{FormatVersion: queue.Version, RunID: "r_backlog", ProjectID: "project", TargetID: store.TargetID, CreatedAt: time.Now().UTC()}
            if _, err := store.Prepare(ctx, r, queue.Execution{Version: wire.Version, Root: "/project", Args: []string{"true"}}); err != nil {
                t.Fatal(err)
            }
            if _, err := store.Admit(ctx, r.RunID); err != nil {
                t.Fatal(err)
            }
            starts := 0
            start := func(root string) error {
                starts++
                if starts == 1 { // A failed wake must not turn a successful status read into an error.
                    return errors.New("QUEUE_COORDINATOR_UNCONFIRMED")
                }
                lock, err := queueOwnerLock(root, true)
                if err == nil {
                    t.Cleanup(func() { lock.Close() })
                }
                return err
            }
            call := func(a string) queue.Status {
                t.Helper()
                cmd := queue.Command{Action: a, Limit: 10, TargetID: store.TargetID}
                result, err := queueControlAt(ctx, wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, RunID: r.RunID, ProjectID: r.ProjectID, Root: "/project", Queue: &cmd}, dir, identity, start)
                if err != nil || result.Status == nil || result.Status.Queued != 1 {
                    t.Fatalf("%s: %+v %v", a, result, err)
                }
                return *result.Status
            }
            if call("show").CoordinatorRunning || starts != 0 {
                t.Fatal("show woke backlog")
            }
            if _, err := store.SetPaused(ctx, true); err != nil {
                t.Fatal(err)
            }
            if call(action).CoordinatorRunning || starts != 0 {
                t.Fatal("observation woke paused backlog")
            }
            if _, err := store.SetPaused(ctx, false); err != nil {
                t.Fatal(err)
            }
            if call(action).CoordinatorRunning || starts != 1 {
                t.Fatalf("did not attempt to wake backlog: starts=%d", starts)
            }
            if !call(action).CoordinatorRunning || starts != 2 {
                t.Fatalf("status did not reflect successful wake: starts=%d", starts)
            }
            if !call(action).CoordinatorRunning || starts != 2 {
                t.Fatalf("existing Coordinator was restarted: starts=%d", starts)
            }
        })
    }
}

func TestQueueListRunsNeverWakesOrAdoptsAndChecksFrozenIdentity(t *testing.T) {
    dir, donor, store := queueFixture(t)
    ctx := t.Context()
    now := time.Now().UTC()
    for _, name := range []string{"project", "other"} {
        req := queue.Request{FormatVersion: queue.Version, RunID: "r_" + name, ProjectID: name, TargetID: store.TargetID, CreatedAt: now}
        if _, err := store.Prepare(ctx, req, queue.Execution{Version: wire.Version, Root: "/project", Args: []string{"true"}}); err != nil {
            t.Fatal(err)
        }
        if _, err := store.Admit(ctx, req.RunID); err != nil {
            t.Fatal(err)
        }
    }
    request := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, ProjectID: "project",
        RunIDs: []string{"r_project", "r_missing", "r_other"}, Queue: &queue.Command{Action: wire.QueueActionListRuns, TargetID: store.TargetID}}
    read := func(identity queuestate.Identity) (queue.Result, error) {
        return queueControlAt(ctx, request, dir, identity, func(string) error {
            t.Fatal("per-run batch read woke the Coordinator")
            return nil
        })
    }
    result, err := read(donor)
    if err != nil || len(result.Requests) != 1 || result.Requests[0].RunID != "r_project" || result.Requests[0].State != "queued" {
        t.Fatalf("batch read: %+v %v", result, err)
    }
    request.Queue.TargetID = "wrong-ledger"
    _, err = read(donor)
    expectCode(t, err, "QUEUE_IDENTITY_MISMATCH")
    request.Queue.TargetID = store.TargetID
    for _, id := range []string{"r_project", "r_other"} {
        if _, err := store.Cancel(ctx, id); err != nil {
            t.Fatal(err)
        }
    }
    clone := donor
    clone.Host += "-clone"
    _, err = read(clone)
    expectCode(t, err, "QUEUE_IDENTITY_MISMATCH")
    if _, err := read(donor); err != nil {
        t.Fatalf("original ledger changed: %v", err)
    }
}

func TestQueuePreparationRejectsOverlappingOutputsBeforeSync(t *testing.T) {
    q := queue.Request{RunID: "r_sample", ProjectID: "project"}
    spec := queue.Execution{Version: wire.Version, Root: t.TempDir(), Args: []string{"/bin/true"}, SharedDirs: []string{"outputs"}}
    for _, outputs := range [][]string{nil, {"outputs/metrics.json"}} {
        spec.Outputs = outputs
        if err := validateQueueExecution(q, spec); err == nil || err.Error() != "UNSAFE_PATH" {
            t.Fatalf("accepted overlap with outputs %v: %v", outputs, err)
        }
    }
    spec.Outputs = []string{"results/metrics.json"}
    if err := validateQueueExecution(q, spec); err != nil {
        t.Fatalf("rejected disjoint explicit outputs: %v", err)
    }
}

func TestQueueCanceledPreparationReclaimsMissingAndPartialCopies(t *testing.T) {
    ctx := context.Background()
    _, _, store := queueFixture(t)
    root := t.TempDir()
    if _, err := initProject(root, "project"); err != nil {
        t.Fatal(err)
    }
    now := time.Now().UTC()
    missingEntry, err := store.Prepare(ctx, queue.Request{FormatVersion: 1, TargetID: store.TargetID, ProjectID: "project", RunID: "missing_run", CreatedAt: now}, queue.Execution{Version: wire.Version, Root: root, Args: []string{"command"}})
    if err != nil {
        t.Fatal(err)
    }
    if _, err = store.Cancel(ctx, missingEntry.Request.RunID); err != nil {
        t.Fatal(err)
    }
    missingReq := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: root, ProjectID: "project", RunID: missingEntry.Request.RunID}
    if receipt, err := Clean(ctx, missingReq); err != nil || receipt.NoStartAt == nil || receipt.CleanedAt == nil {
        t.Fatalf("missing not-started payload cannot be cleaned: receipt=%+v err=%v", receipt, err)
    }

    // failCopy leaves phase=copying with no Supervisor/child. Unified Clean reclaims it safely.
    e, err := store.Prepare(ctx, queue.Request{FormatVersion: 1, TargetID: store.TargetID, ProjectID: "project", RunID: "partial", CreatedAt: now}, queue.Execution{Version: wire.Version, Root: root, Args: []string{"command"}})
    if err != nil {
        t.Fatal(err)
    }
    if _, err = store.Cancel(ctx, e.Request.RunID); err != nil {
        t.Fatal(err)
    }
    e, err = store.Run(ctx, e.Request.RunID)
    if err != nil {
        t.Fatal(err)
    }
    dir := filepath.Join(root, "runs", e.Request.RunID)
    if err = os.MkdirAll(filepath.Join(dir, "work"), 0700); err != nil {
        t.Fatal(err)
    }
    if err = os.WriteFile(filepath.Join(dir, "work", "partial.txt"), []byte("partial"), 0600); err != nil {
        t.Fatal(err)
    }
    state, err := remotestate.Open(root, true)
    if err != nil {
        t.Fatal(err)
    }
    req := queuedExecution(e, "launch")
    if err = state.CreateRun(&wire.RunRecord{FormatVersion: 1, Request: req, Status: "failed", Phase: "copying", CreatedAt: now, Reason: "COPY_FAILED"}); err != nil {
        t.Fatal(err)
    }
    state.Close()
    partialCleanReq := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: root, ProjectID: "project", RunID: e.Request.RunID}
    if receipt, err := Clean(ctx, partialCleanReq); err != nil || receipt.NoStartAt == nil || receipt.CleanedAt == nil {
        t.Fatalf("partial not-started payload cannot be cleaned: receipt=%+v err=%v", receipt, err)
    }
    if _, err = os.Stat(dir); !os.IsNotExist(err) {
        t.Fatalf("partial payload remains: %v", err)
    }
    retained, err := store.Run(ctx, e.Request.RunID)
    if err != nil || retained.Request.State != "canceled" {
        t.Fatal("cleanup erased no-start identity")
    }
}

func TestQueueCancelBeforePrepareDurablyBlocksDelayedCopyAndLaunch(t *testing.T) {
    ctx := context.Background()
    directory, identity, store := queueFixture(t)
    root := managedRoot(t)
    r := queue.Request{FormatVersion: 1, RunID: "r_cancel_first", ProjectID: "project", TargetID: store.TargetID, CreatedAt: time.Now().UTC()}
    req := wire.Request{FormatVersion: 1, Version: wire.Version, Root: root, ProjectID: r.ProjectID, RunID: r.RunID, Queue: &queue.Command{Action: "cancel", TargetID: r.TargetID, Request: &r}}
    result, err := queueControlAt(ctx, req, directory, identity, func(string) error { t.Fatal("cancel started Coordinator"); return nil })
    if err != nil || result.Request == nil || result.Request.State != "canceled" {
        t.Fatal(result, err)
    }
    for _, launching := range []bool{false, true} {
        if err = QueueRunGuard(wire.Request{Root: root, ProjectID: r.ProjectID, RunID: r.RunID}, launching); err == nil {
            t.Fatal("delayed queue side effect allowed", launching)
        }
    }
    req.Queue = &queue.Command{Action: "prepare", TargetID: r.TargetID, Request: &r, Execution: &queue.Execution{Version: wire.Version, Root: root, Args: []string{"/bin/true"}, Outputs: []string{}}}
    if _, err = queueControlAt(ctx, req, directory, identity, func(string) error { return nil }); err == nil {
        t.Fatal("late preparation replaced no-start tombstone")
    }
}

func TestQueuedExecutionInjectsCUDAVisibleDevicesFromGPUIDs(t *testing.T) {
    at := time.Now().UTC()
    baseEnv := map[string]string{"FOO": "bar"}
    e := queuestate.Entry{
        Request: queue.Request{
            ProjectID:   "project",
            RunID:       "run_gpu",
            AttemptedAt: &at,
            GPUIDs:      []string{"2", "3"},
        },
        Execution: queue.Execution{
            Version: wire.Version,
            Root:    "/tmp/project",
            Args:    []string{"python", "train.py"},
            Env:     baseEnv,
        },
    }

    launchReq := queuedExecution(e, "launch")
    if launchReq.Env["CUDA_VISIBLE_DEVICES"] != "2,3" || launchReq.Env["FOO"] != "bar" {
        t.Fatalf("launch env=%+v want CUDA_VISIBLE_DEVICES=2,3", launchReq.Env)
    }
    // Original Execution.Env map must not be mutated.
    if _, mutated := baseEnv["CUDA_VISIBLE_DEVICES"]; mutated {
        t.Fatal("queuedExecution mutated caller Execution.Env")
    }

    // Non-launch actions (e.g. status) do not inject CUDA_VISIBLE_DEVICES.
    statusReq := queuedExecution(e, "status")
    if _, injected := statusReq.Env["CUDA_VISIBLE_DEVICES"]; injected {
        t.Fatalf("status request should not inject CUDA_VISIBLE_DEVICES: %+v", statusReq.Env)
    }

    // Explicit user CUDA_VISIBLE_DEVICES is preserved untouched.
    e.Execution.Env = map[string]string{"CUDA_VISIBLE_DEVICES": "0"}
    explicitReq := queuedExecution(e, "launch")
    if explicitReq.Env["CUDA_VISIBLE_DEVICES"] != "0" {
        t.Fatalf("overwrote explicit CUDA_VISIBLE_DEVICES: %+v", explicitReq.Env)
    }

    // Nil Execution.Env still allocates map and injects CUDA_VISIBLE_DEVICES.
    e.Execution.Env = nil
    nilEnvReq := queuedExecution(e, "launch")
    if nilEnvReq.Env["CUDA_VISIBLE_DEVICES"] != "2,3" {
        t.Fatalf("failed to inject into nil env: %+v", nilEnvReq.Env)
    }
}

func TestQueueEnableGPUAllocationGuardAndReset(t *testing.T) {
    ctx := context.Background()
    directory, identity, store := queueFixture(t)
    root := managedRoot(t)
    call := func(command queue.Command) (queue.Result, error) {
        req := wire.Request{FormatVersion: 1, Version: wire.Version, Queue: &command}
        if command.Request != nil {
            req.ProjectID, req.RunID, req.Root = command.Request.ProjectID, command.Request.RunID, root
            command.TargetID = command.Request.TargetID
        }
        return queueControlAt(ctx, req, directory, identity, func(string) error { return nil })
    }
    slots, gpusPerSlot := 2, 2
    idleMs := int64(60000)
    res, err := call(queue.Command{
        Action:             "enable",
        Slots:              &slots,
        GPUs:               []string{"0", "1", "2", "3"},
        GPUsPerSlot:        &gpusPerSlot,
        IdleShutdownMillis: &idleMs,
        WebhookURL:         "https://example.invalid/hook",
        WebhookBearer:      "tok",
    })
    if err != nil || res.Status == nil || res.Status.Slots != 2 || res.Status.GPUsPerSlot != 2 || len(res.Status.GPUs) != 4 || res.Status.IdleShutdownMillis != idleMs {
        t.Fatalf("enable failed: res=%+v err=%v", res, err)
    }
    if cfg := loadQueueWebhook(directory); cfg.URL != "https://example.invalid/hook" || cfg.Bearer != "tok" {
        t.Fatalf("webhook config not saved: %+v", cfg)
    }

    // Prepare & admit 2 jobs, reserve them, verify disjoint CUDA_VISIBLE_DEVICES and QueueRunGuard acceptance.
    now := time.Now().UTC()
    for _, id := range []string{"q1", "q2"} {
        qReq := queue.Request{FormatVersion: 1, TargetID: store.TargetID, ProjectID: "project", RunID: id, CreatedAt: now}
        execSpec := queue.Execution{Version: wire.Version, Root: root, Args: []string{"/bin/true"}}
        if _, err := call(queue.Command{Action: "prepare", Request: &qReq, Execution: &execSpec}); err != nil {
            t.Fatal(err)
        }
        if _, err := store.Admit(ctx, id); err != nil {
            t.Fatal(err)
        }
    }
    reserved, err := store.Reserve(ctx)
    if err != nil || len(reserved) != 2 {
        t.Fatalf("reserved=%+v err=%v", reserved, err)
    }
    e0, err := store.MarkAttempted(ctx, reserved[0].Request.RunID)
    if err != nil {
        t.Fatal(err)
    }
    e1, err := store.MarkAttempted(ctx, reserved[1].Request.RunID)
    if err != nil {
        t.Fatal(err)
    }
    req0 := queuedExecution(e0, "launch")
    req1 := queuedExecution(e1, "launch")
    if req0.Env["CUDA_VISIBLE_DEVICES"] != "0,1" || req1.Env["CUDA_VISIBLE_DEVICES"] != "2,3" {
        t.Fatalf("unexpected GPU slices: req0=%v req1=%v", req0.Env, req1.Env)
    }
    if err := QueueRunGuard(req0, true); err != nil {
        t.Fatalf("QueueRunGuard rejected valid GPU-injected launch: %v", err)
    }

    // Reset clears stale reservations and removes saved webhook.json.
    resetRes, err := call(queue.Command{Action: "reset"})
    if err != nil || resetRes.Status == nil || resetRes.Status.Reserved != 0 {
        t.Fatalf("reset failed: %+v err=%v", resetRes, err)
    }
    if cfg := loadQueueWebhook(directory); cfg.URL != "" {
        t.Fatalf("reset did not remove webhook.json: %+v", cfg)
    }

    // Re-enabling on a CPU host (no nvidia-smi) clears stale GPUs and persists AllowInsecureHTTP.
    t.Setenv("PATH", filepath.Join(t.TempDir(), "empty-bin"))
    slots1 := 1
    cpuRes, err := call(queue.Command{
        Action:                   "enable",
        Slots:                    &slots1,
        WebhookURL:               "http://10.0.0.5/hook",
        WebhookAllowInsecureHTTP: true,
    })
    if err != nil || cpuRes.Status == nil || len(cpuRes.Status.GPUs) != 0 {
        t.Fatalf("CPU enable did not clear stale GPUs: res=%+v err=%v", cpuRes, err)
    }
    if cfg := loadQueueWebhook(directory); cfg.URL != "http://10.0.0.5/hook" || !cfg.AllowInsecureHTTP {
        t.Fatalf("webhook AllowInsecureHTTP not persisted: %+v", cfg)
    }
}

func TestQueueRunsPermanentRejectionReturnsTerminalAndSignalIgnoresStalePID(t *testing.T) {
    ctx := context.Background()
    directory, _, store := queueFixture(t)
    root := managedRoot(t)
    now := time.Now().UTC()
    qReq := queue.Request{FormatVersion: 1, TargetID: store.TargetID, ProjectID: "project", RunID: "r_perm", CreatedAt: now}
    execSpec := queue.Execution{Version: wire.Version, Root: root, Args: []string{"/bin/true"}}
    if _, err := store.Prepare(ctx, qReq, execSpec); err != nil {
        t.Fatal(err)
    }
    if err := claimQueuedRun(directory, qReq.RunID); err != nil {
        t.Fatal(err)
    }
    if _, err := store.Admit(ctx, qReq.RunID); err != nil {
        t.Fatal(err)
    }
    if _, err := store.Reserve(ctx); err != nil {
        t.Fatal(err)
    }
    e, err := store.MarkAttempted(ctx, qReq.RunID)
    if err != nil {
        t.Fatal(err)
    }
    // Run directory was never created -> Handle returns RUN_NOT_FOUND -> terminal failure releases slot.
    outcome := (queueRuns{}).Launch(ctx, e)
    if !outcome.Terminal || outcome.Code != "RUN_NOT_FOUND" {
        t.Fatalf("expected terminal RUN_NOT_FOUND outcome, got %+v", outcome)
    }
    obsOutcome := (queueRuns{}).Observe(ctx, e)
    if !obsOutcome.Terminal || obsOutcome.Code != "RUN_NOT_FOUND" {
        t.Fatalf("expected terminal observe RUN_NOT_FOUND outcome, got %+v", obsOutcome)
    }

    // Stale coordinator.pid with mismatched start time must NOT send SIGUSR1 to current process.
    if err := writeQueueFileAtomic(directory, "coordinator.pid", []byte("1 wrong-start wrong-boot\n")); err != nil {
        t.Fatal(err)
    }
    signalCoordinator(directory)
}

func TestCheckShutdownRequiresEligibleRunSameBootAndIdleMachine(t *testing.T) {
    t.Setenv("HOME", t.TempDir())
    dir, r := supervisorFixture(t, wire.Request{})
    req := r.Request
    req.Action = wire.ActionCheckShutdown
    _, err := Handle(req)
    expectCode(t, err, "RUN_NOT_ELIGIBLE")
    r.Status, r.BootID, r.CompletedAt = "succeeded", "old-boot", new(time.Now().UTC())
    if err := seedRecord(dir, r); err != nil {
        t.Fatal(err)
    }
    _, err = Handle(req)
    expectCode(t, err, "RUN_BOOT_CHANGED")
    r.BootID, err = readBootID()
    if err != nil {
        t.Fatal(err)
    }
    if err := seedRecord(dir, r); err != nil {
        t.Fatal(err)
    }
    lock, err := lockMachineActivity(false)
    if err != nil {
        t.Fatal(err)
    }
    idle := wire.Request{Action: wire.ActionCheckIdle, Version: wire.Version, FormatVersion: wire.FormatVersion}
    _, err = Handle(idle)
    expectCode(t, err, "MACHINE_NOT_IDLE")
    _, err = Handle(req)
    lock.Close()
    expectCode(t, err, "MACHINE_NOT_IDLE")
    if _, err := Handle(idle); err != nil {
        t.Fatal(err)
    }
    if saved, err := Handle(req); err != nil || saved.Status != "succeeded" {
        t.Fatal(saved, err)
    }
    _, _, store := queueFixture(t)
    if _, err := store.ConfigureOptions(t.Context(), 1, nil, 0, nil); err != nil {
        t.Fatal(err)
    }
    q := queue.Request{FormatVersion: queue.Version, TargetID: store.TargetID, ProjectID: "another", RunID: "r_other", CreatedAt: time.Now().UTC()}
    if _, err := store.Prepare(t.Context(), q, queue.Execution{Version: wire.Version, Root: "/another"}); err != nil {
        t.Fatal(err)
    }
    _, err = Handle(req)
    expectCode(t, err, "MACHINE_NOT_IDLE")
    _, err = Handle(idle)
    expectCode(t, err, "MACHINE_NOT_IDLE")
}

func TestQueueDisableRequiresIdleAndKeepsHistory(t *testing.T) {
    root, identity, store := queueFixture(t)
    ctx := t.Context()
    if _, err := store.ConfigureOptions(ctx, 1, nil, 1, new(int64(60000))); err != nil {
        t.Fatal(err)
    }
    disable := func() error {
        _, err := queueControlAt(ctx, wire.Request{Version: wire.Version, FormatVersion: wire.FormatVersion, Queue: &queue.Command{Action: "disable"}}, root, identity, nil)
        return err
    }
    r := queue.Request{FormatVersion: queue.Version, RunID: "r_hold", ProjectID: "project", TargetID: store.TargetID, CreatedAt: time.Now().UTC()}
    e := queue.Execution{Version: wire.Version, Root: "/project", Args: []string{"true"}}
    if _, err := store.Prepare(ctx, r, e); err != nil {
        t.Fatal(err)
    }
    if err := disable(); err == nil || err.Error() != "QUEUE_CAPACITY_BUSY" {
        t.Fatal("disabled during preparation", err)
    }
    if _, err := store.Cancel(ctx, r.RunID); err != nil {
        t.Fatal(err)
    }
    if err := disable(); err != nil {
        t.Fatal(err)
    }
    if s, err := store.Status(ctx); err != nil || s.Slots != 0 || s.IdleShutdownMillis != 0 {
        t.Fatal(s, err)
    }
    if row, err := store.Run(ctx, r.RunID); err != nil || row.Request.State != "canceled" {
        t.Fatal(row, err)
    }
    if _, err := store.SetPaused(ctx, true); err == nil || err.Error() != "QUEUE_NOT_ENABLED" {
        t.Fatal("paused a disabled queue", err)
    }
    if queuestate.ErrorCode(os.ErrNotExist).Error() == "QUEUE_NOT_ENABLED" {
        t.Fatal("a missing file during a queue operation cannot authorize direct execution")
    }
    r.RunID = "r_new"
    if _, err := store.Prepare(ctx, r, e); err == nil || err.Error() != "QUEUE_NOT_ENABLED" {
        t.Fatal("stale admission", err)
    }
    if _, err := store.ConfigureOptions(ctx, 1, nil, 1, nil); err != nil {
        t.Fatal(err)
    }
    if _, err := store.Prepare(ctx, r, e); err != nil {
        t.Fatal(err)
    }
}
