package remote

import (
    "context"
    "database/sql"
    "os"
    "path/filepath"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/queue"
    queuestate "github.com/elebirds/loaf/internal/state/queue"
    remotestate "github.com/elebirds/loaf/internal/state/remote"
    "github.com/elebirds/loaf/internal/wire"
)

func queueFixture(t *testing.T) (string, queuestate.Identity, *queuestate.Store) {
    t.Helper()
    t.Setenv("HOME", t.TempDir())
    directory, err := QueueDirectory()
    if err != nil {
        t.Fatal(err)
    }
    if !strings.HasSuffix(directory, filepath.Join("loaf", "queue-v2")) {
        t.Fatalf("unexpected queue directory %q", directory)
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

func TestQueueFrozenCopyCancellationAndNoStartCleanup(t *testing.T) {
    ctx := context.Background()
    directory, identity, store := queueFixture(t)
    root := managedRoot(t)
    if err := updateCache(root, "project", func(cache string, _ *os.File) error {
        return os.WriteFile(filepath.Join(cache, "input.txt"), []byte("frozen"), 0600)
    }, nil); err != nil {
        t.Fatal(err)
    }
    now := time.Now().UTC()
    request := queue.Request{FormatVersion: 1, ID: "q_example", TargetID: store.TargetID, ProjectID: "project", RunID: "run", CreatedAt: now}
    input := queue.Execution{Version: wire.Version, Root: root, Args: []string{"/bin/sh", "-c", "touch should-not-run"}, Env: map[string]string{"TOKEN": "private"}, Outputs: []string{"outputs"}}
    call := func(command queue.Command) (queue.Result, error) {
        return queueControlAt(ctx, wire.Request{FormatVersion: 1, Version: wire.Version, Queue: &command}, directory, identity, func(string) error { return nil })
    }
    if _, err := call(queue.Command{Action: "prepare", Request: &request, Execution: &input}); err != nil {
        t.Fatal(err)
    }
    e, err := store.Entry(ctx, request.ID)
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
    if _, err = call(queue.Command{Action: "enqueue", ID: request.ID}); err != nil {
        t.Fatal(err)
    }
    if err = updateCache(root, "project", func(cache string, _ *os.File) error {
        return os.WriteFile(filepath.Join(cache, "input.txt"), []byte("newer"), 0600)
    }, nil); err != nil {
        t.Fatal(err)
    }
    frozen, err := os.ReadFile(filepath.Join(dir, "work", "input.txt"))
    if err != nil || string(frozen) != "frozen" {
        t.Fatalf("input=%q err=%v", frozen, err)
    }
    if _, err = call(queue.Command{Action: "cancel", ID: request.ID}); err != nil {
        t.Fatal(err)
    }
    if QueueRunGuard(run, true) == nil || QueueRunGuard(run, false) == nil {
        t.Fatal("canceled request admitted delayed launch/copy")
    }
    before, err := os.ReadDir(dir)
    if err != nil {
        t.Fatal(err)
    }
    cleanReq := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: root, ProjectID: request.ProjectID, RunID: request.RunID}
    preview, err := Clean(ctx, cleanReq, true)
    if err != nil || preview == nil || preview.NoStartAt == nil || preview.CleanedAt != nil {
        t.Fatalf("preview=%+v err=%v", preview, err)
    }
    after, err := os.ReadDir(dir)
    if err != nil || len(before) != len(after) {
        t.Fatalf("preview changed metadata: %v %v", after, err)
    }
    receipt, err := Clean(ctx, cleanReq, false)
    if err != nil || receipt == nil || receipt.NoStartAt == nil || receipt.CleanedAt == nil {
        t.Fatalf("receipt=%+v err=%v", receipt, err)
    }
    if _, err = os.Stat(dir); !os.IsNotExist(err) {
        t.Fatalf("payload remains: %v", err)
    }
    if _, err = Clean(ctx, cleanReq, false); err != nil {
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
    for _, id := range []string{"q_old", "q_live"} {
        _, err := store.Prepare(ctx, queue.Request{FormatVersion: queue.Version, ID: id, TargetID: store.TargetID, ProjectID: "project", RunID: "run_" + id, CreatedAt: time.Now().UTC()}, queue.Execution{Version: wire.Version, Root: root, Args: []string{"command"}})
        if err != nil {
            t.Fatal(err)
        }
    }
    if _, err := store.Cancel(ctx, "q_old"); err != nil {
        t.Fatal(err)
    }
    command := queue.Command{Action: "list", Limit: 1}
    result, err := queueControlAt(ctx, wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Queue: &command}, directory, identity, func(string) error { return nil })
    if err != nil || !result.HasMore || len(result.Requests) != 1 || result.Requests[0].ID != "q_live" {
        t.Fatalf("list lost coverage: %+v %v", result, err)
    }
}

func TestQueuedExecutionCarriesFrozenAdmissionMetadata(t *testing.T) {
    at := time.Now().UTC()
    e := queuestate.Entry{Request: queue.Request{ID: "q_example", ProjectID: "project", RunID: "run", AttemptedAt: &at}, Execution: queue.Execution{Version: wire.Version, Root: "/tmp/project", Args: []string{"command"}}}
    req := queuedExecution(e, "launch")
    if req.QueueRequestID != e.Request.ID || req.AttemptedAt == nil || !req.AttemptedAt.Equal(at) {
        t.Fatalf("missing admission metadata: %+v", req)
    }
    r := &wire.RunRecord{Request: req, Status: "running", SupervisorPID: 123}
    if !queueOutcome(e, r).Accepted {
        t.Fatal("matching accepted identity rejected")
    }
    r.Request.QueueRequestID = "other"
    if queueOutcome(e, r).Accepted {
        t.Fatal("foreign admission accepted as this Run")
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
    missingEntry, err := store.Prepare(ctx, queue.Request{FormatVersion: 1, ID: "q_missing", TargetID: store.TargetID, ProjectID: "project", RunID: "missing_run", CreatedAt: now}, queue.Execution{Version: wire.Version, Root: root, Args: []string{"command"}})
    if err != nil {
        t.Fatal(err)
    }
    if _, err = store.Cancel(ctx, missingEntry.Request.ID); err != nil {
        t.Fatal(err)
    }
    missingReq := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: root, ProjectID: "project", RunID: missingEntry.Request.RunID}
    if receipt, err := Clean(ctx, missingReq, false); err != nil || receipt.NoStartAt == nil || receipt.CleanedAt == nil {
        t.Fatalf("missing not-started payload cannot be cleaned: receipt=%+v err=%v", receipt, err)
    }

    // failCopy leaves phase=copying with no Supervisor/child. Unified Clean reclaims it safely.
    e, err := store.Prepare(ctx, queue.Request{FormatVersion: 1, ID: "q_partial", TargetID: store.TargetID, ProjectID: "project", RunID: "partial", CreatedAt: now}, queue.Execution{Version: wire.Version, Root: root, Args: []string{"command"}})
    if err != nil {
        t.Fatal(err)
    }
    if _, err = store.Cancel(ctx, e.Request.ID); err != nil {
        t.Fatal(err)
    }
    e, err = store.Entry(ctx, e.Request.ID)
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
    if receipt, err := Clean(ctx, partialCleanReq, false); err != nil || receipt.NoStartAt == nil || receipt.CleanedAt == nil {
        t.Fatalf("partial not-started payload cannot be cleaned: receipt=%+v err=%v", receipt, err)
    }
    if _, err = os.Stat(dir); !os.IsNotExist(err) {
        t.Fatalf("partial payload remains: %v", err)
    }
    retained, err := store.Entry(ctx, e.Request.ID)
    if err != nil || retained.Request.State != "canceled" {
        t.Fatal("cleanup erased no-start identity")
    }
}

func TestQueueCancelBeforePrepareDurablyBlocksDelayedCopyAndLaunch(t *testing.T) {
    ctx := context.Background()
    directory, identity, store := queueFixture(t)
    root := managedRoot(t)
    r := queue.Request{FormatVersion: 1, ID: "q_cancel_first", RunID: "r_cancel_first", ProjectID: "project", TargetID: store.TargetID, CreatedAt: time.Now().UTC()}
    req := wire.Request{FormatVersion: 1, Version: wire.Version, Root: root, ProjectID: r.ProjectID, RunID: r.RunID, Queue: &queue.Command{Action: "cancel", ID: r.ID, TargetID: r.TargetID, Request: &r}}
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
            ID:          "q_gpu",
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
        return queueControlAt(ctx, wire.Request{FormatVersion: 1, Version: wire.Version, Queue: &command}, directory, identity, func(string) error { return nil })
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
        qReq := queue.Request{FormatVersion: 1, ID: id, TargetID: store.TargetID, ProjectID: "project", RunID: "run_" + id, CreatedAt: now}
        execSpec := queue.Execution{Version: wire.Version, Root: root, Args: []string{"/bin/true"}}
        if _, err := call(queue.Command{Action: "prepare", Request: &qReq, Execution: &execSpec}); err != nil {
            t.Fatal(err)
        }
        if _, err := store.Admit(ctx, id); err != nil {
            t.Fatal(err)
        }
    }
    reserved, err := store.Reserve(ctx, queue.FIFO{})
    if err != nil || len(reserved) != 2 {
        t.Fatalf("reserved=%+v err=%v", reserved, err)
    }
    e0, err := store.MarkAttempted(ctx, reserved[0].Request.ID)
    if err != nil {
        t.Fatal(err)
    }
    e1, err := store.MarkAttempted(ctx, reserved[1].Request.ID)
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
    qReq := queue.Request{FormatVersion: 1, ID: "q_perm", TargetID: store.TargetID, ProjectID: "project", RunID: "r_perm", CreatedAt: now}
    execSpec := queue.Execution{Version: wire.Version, Root: root, Args: []string{"/bin/true"}}
    if _, err := store.Prepare(ctx, qReq, execSpec); err != nil {
        t.Fatal(err)
    }
    if err := claimQueuedRun(directory, qReq.RunID); err != nil {
        t.Fatal(err)
    }
    if _, err := store.Admit(ctx, qReq.ID); err != nil {
        t.Fatal(err)
    }
    if _, err := store.Reserve(ctx, queue.FIFO{}); err != nil {
        t.Fatal(err)
    }
    e, err := store.MarkAttempted(ctx, qReq.ID)
    if err != nil {
        t.Fatal(err)
    }
    // Run directory was never created -> Handle returns RUN_NOT_FOUND -> terminal failure releases slot.
    outcome, launchErr := (queueRuns{}).Launch(ctx, e)
    if launchErr == nil || !outcome.Terminal || outcome.Code != "RUN_NOT_FOUND" {
        t.Fatalf("expected terminal RUN_NOT_FOUND outcome, got %+v err=%v", outcome, launchErr)
    }
    obsOutcome, obsErr := (queueRuns{}).Observe(ctx, e)
    if obsErr == nil || !obsOutcome.Terminal || obsOutcome.Code != "RUN_NOT_FOUND" {
        t.Fatalf("expected terminal observe RUN_NOT_FOUND outcome, got %+v err=%v", obsOutcome, obsErr)
    }

    // Stale coordinator.pid with mismatched start time must NOT send SIGUSR1 to current process.
    if err := writeQueueFileAtomic(directory, "coordinator.pid", []byte("1 wrong-start wrong-boot\n")); err != nil {
        t.Fatal(err)
    }
    signalCoordinator(directory)
}
