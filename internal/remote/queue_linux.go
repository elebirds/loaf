package remote

import (
    "context"
    "crypto/rand"
    "database/sql"
    "encoding/hex"
    "encoding/json"
    "errors"
    "fmt"
    "io"
    "maps"
    "os"
    "os/exec"
    "os/signal"
    "path/filepath"
    "slices"
    "strconv"
    "strings"
    "syscall"
    "time"

    "github.com/elebirds/loaf/internal/queue"
    "github.com/elebirds/loaf/internal/queue/coordinator"
    queuestate "github.com/elebirds/loaf/internal/state/queue"
    "github.com/elebirds/loaf/internal/webhook"
    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

const coordinatorIdleExit = 5 * time.Minute

type queueWebhookConfig struct {
    URL               string `json:"url,omitempty"`
    Bearer            string `json:"bearer,omitempty"`
    AllowInsecureHTTP bool   `json:"allow_insecure_http,omitempty"`
}

// QueueDirectory is shared across projects and aliases for one remote user.
func QueueDirectory() (string, error) {
    home, err := os.UserHomeDir()
    if err != nil || !filepath.IsAbs(home) {
        return "", errors.New("QUEUE_IDENTITY_MISMATCH")
    }
    namespace := "queue-v2"
    if wire.StableV1(wire.Version) {
        namespace = "queue-stable-v1"
    }
    return filepath.Join(home, ".local", "share", "loaf", namespace), nil
}

func queueIdentity(binding string) (queuestate.Identity, error) {
    host, err := os.Hostname()
    if err != nil || host == "" {
        return queuestate.Identity{}, errors.New("QUEUE_IDENTITY_MISMATCH")
    }
    machine, _ := os.ReadFile("/etc/machine-id")
    hardware, _ := os.ReadFile("/sys/class/dmi/id/product_uuid")
    identity := fmt.Sprintf("uid=%d;host=%s;machine=%s;hardware=%s", os.Geteuid(), host, strings.TrimSpace(string(machine)), strings.TrimSpace(string(hardware)))
    return queuestate.Identity{Host: identity, Binding: binding, Version: wire.Version}, nil
}

// QueueControl handles one explicit admission operation. Mutations are not replayable.
func QueueControl(ctx context.Context, req wire.Request) (queue.Result, error) {
    root, err := QueueDirectory()
    if err != nil {
        return queue.Result{}, err
    }
    binding := ""
    if req.Queue != nil {
        binding = req.Queue.HostBinding
    }
    identity, err := queueIdentity(binding)
    if err != nil {
        return queue.Result{}, err
    }
    return queueControlAt(ctx, req, root, identity, wakeOrStartCoordinator)
}

func queueControlAt(ctx context.Context, req wire.Request, root string, identity queuestate.Identity, start func(string) error) (result queue.Result, err error) {
    defer func() { err = queuestate.ErrorCode(err) }()
    if req.FormatVersion != wire.FormatVersion {
        return result, errors.New("BAD_FORMAT")
    }
    if !wire.CompatibleVersion(wire.Version, req.Version) {
        return result, errors.New("VERSION_MISMATCH")
    }
    if req.Queue == nil {
        return result, errors.New("QUEUE_BAD_REQUEST")
    }
    command := req.Queue
    machineQuery := command.Action == "status" || command.Action == "list"
    runQuery := command.Action == "show" || command.Action == wire.QueueActionListRuns
    write := !machineQuery && !runQuery
    if command.Action == wire.QueueActionListRuns {
        if command.TargetID == "" || !identifier.MatchString(req.ProjectID) || len(req.RunIDs) == 0 || len(req.RunIDs) > 1000 {
            return result, errors.New("QUEUE_BAD_REQUEST")
        }
        for _, id := range req.RunIDs {
            if !identifier.MatchString(id) {
                return result, errors.New("QUEUE_BAD_REQUEST")
            }
        }
    }
    path := filepath.Join(root, "state.sqlite3")
    if command.Action != "enable" && command.Action != "reset" {
        if _, err = os.Lstat(path); errors.Is(err, os.ErrNotExist) {
            return result, errors.New("QUEUE_NOT_ENABLED")
        } else if err != nil {
            return result, err
        }
    }
    var store *queuestate.Store
    if command.Action == "enable" {
        store, err = queuestate.OpenAutoRebind(ctx, path, identity, true)
    } else if command.Action == "reset" {
        store, err = queuestate.OpenForReset(ctx, path, identity)
    } else {
        store, err = queuestate.Open(ctx, path, identity, write)
        if machineQuery && err != nil && err.Error() == "QUEUE_IDENTITY_MISMATCH" {
            store, err = queuestate.OpenAutoRebindIfEmpty(ctx, path, identity)
        }
    }
    if err != nil {
        return result, err
    }
    defer store.Close()
    if command.TargetID != "" && command.TargetID != store.TargetID {
        return result, errors.New("QUEUE_IDENTITY_MISMATCH")
    }
    request := func(e queuestate.Entry) {
        if e.Request.RunID != "" {
            q := e.Request
            result.Request = &q
        }
    }
    switch command.Action {
    case "enable":
        slots := 1
        if command.Slots != nil {
            slots = *command.Slots
        }
        if slots < 1 || slots > 64 {
            return result, errors.New("QUEUE_INVALID_SLOTS")
        }
        gpus := command.GPUs
        if len(gpus) == 0 {
            gpus = detectGPUIDs(ctx)
        }
        if gpus == nil {
            gpus = []string{}
        }
        gpusPerSlot := 1
        if command.GPUsPerSlot != nil {
            gpusPerSlot = *command.GPUsPerSlot
            if gpusPerSlot < 1 {
                return result, errors.New("QUEUE_INVALID_SLOTS")
            }
        } else if len(gpus) > 0 {
            gpusPerSlot = max(1, len(gpus)/slots)
        }
        status, configureErr := store.ConfigureOptions(ctx, slots, gpus, gpusPerSlot, command.IdleShutdownMillis)
        result.Status = &status
        if configureErr != nil {
            return result, configureErr
        }
        if command.WebhookURL != "" {
            allowInsecure := command.WebhookAllowInsecureHTTP || req.WebhookAllowInsecureHTTP
            if err = saveQueueWebhook(root, queueWebhookConfig{
                URL:               command.WebhookURL,
                Bearer:            command.WebhookBearer,
                AllowInsecureHTTP: allowInsecure,
            }); err != nil {
                return result, err
            }
        } else if command.ClearWebhook {
            if rmErr := os.Remove(filepath.Join(root, "webhook.json")); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
                return result, errors.New("QUEUE_WRITE_FAILED")
            }
        }
        if err = start(root); err != nil {
            return result, err
        }
    case "disable":
        activity, err := lockMachineActivity(true)
        if err != nil {
            return result, errors.New("QUEUE_CAPACITY_BUSY")
        }
        defer activity.Close()
        if err := store.Disable(ctx); err != nil {
            return result, err
        }
    case "reset":
        status, resetErr := resetQueue(ctx, root, store, identity)
        result.Status = &status
        if resetErr != nil {
            return result, resetErr
        }
        if rmErr := os.Remove(filepath.Join(root, "webhook.json")); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
            return result, errors.New("QUEUE_WRITE_FAILED")
        }
        if err = start(root); err != nil {
            return result, err
        }
    case "prepare":
        if command.Request == nil || command.Execution == nil || command.Request.RunID != req.RunID || command.Request.ProjectID != req.ProjectID || command.Request.TargetID != store.TargetID || command.Execution.Root != req.Root {
            return result, errors.New("QUEUE_BAD_REQUEST")
        }
        e := *command.Execution
        if req.WebhookAllowInsecureHTTP && !e.WebhookAllowInsecureHTTP {
            e.WebhookAllowInsecureHTTP = true
        }
        if err = validateQueueExecution(*command.Request, e); err != nil {
            return result, err
        }
        activity, err := lockMachineActivity(false)
        if err != nil {
            return result, errors.New("QUEUE_CAPACITY_BUSY")
        }
        defer activity.Close()
        prepared, prepareErr := store.Prepare(ctx, *command.Request, e)
        request(prepared)
        if prepareErr != nil {
            return result, prepareErr
        }
        if prepared.Request.State != "preparing" {
            return result, errors.New("QUEUE_REQUEST_EXISTS")
        }
        if err = claimQueuedRun(root, prepared.Request.RunID); err != nil {
            return result, err
        }
    case "show", "enqueue":
        e, entryErr := store.Run(ctx, req.RunID)
        if entryErr != nil {
            return result, entryErr
        }
        if e.Request.ProjectID != req.ProjectID || e.Execution.Root != req.Root || e.Request.TargetID != command.TargetID {
            return result, errors.New("QUEUE_IDENTITY_MISMATCH")
        }
        request(e)
        if command.Action == "show" {
            break
        }
        runReq := queuedExecution(e, "status")
        dir, pathErr := runPath(runReq)
        if pathErr != nil {
            return result, pathErr
        }
        lock, lockErr := lockProject(e.Execution.Root)
        if lockErr != nil {
            return result, lockErr
        }
        defer lock.Close()
        record, readErr := read(dir)
        if readErr != nil {
            return result, readErr
        }
        if record.Phase != "prepared" || record.SupervisorPID != 0 {
            return result, errors.New("QUEUE_INPUT_NOT_PREPARED")
        }
        admitted, admitErr := store.Admit(ctx, req.RunID)
        request(admitted)
        if admitErr != nil {
            return result, admitErr
        }
        if err = start(root); err != nil {
            return result, err
        }
    case "list":
        entries, more, listErr := store.List(ctx, command.Limit)
        if listErr != nil {
            return result, listErr
        }
        result.Requests = []queue.Request{}
        result.HasMore = more
        for _, e := range entries {
            result.Requests = append(result.Requests, e.Request)
        }
    case wire.QueueActionListRuns:
        result.Requests = []queue.Request{}
        for _, id := range req.RunIDs {
            e, err := store.Run(ctx, id)
            if errors.Is(err, sql.ErrNoRows) {
                continue
            }
            if err != nil {
                return queue.Result{}, err
            }
            if e.Request.ProjectID == req.ProjectID {
                result.Requests = append(result.Requests, e.Request)
            }
        }
        return result, nil
    case "cancel":
        r := command.Request
        if r == nil || r.RunID != req.RunID || r.ProjectID != req.ProjectID || r.TargetID != store.TargetID || r.FormatVersion != queue.Version || r.CreatedAt.IsZero() || !identifier.MatchString(r.RunID) || !identifier.MatchString(r.ProjectID) || !filepath.IsAbs(req.Root) {
            return result, errors.New("QUEUE_BAD_REQUEST")
        }
        if err = claimQueuedRun(root, r.RunID); err != nil {
            return result, err
        }
        e, cancelErr := store.CancelUnprepared(ctx, *r, queue.Execution{Version: wire.Version, Root: req.Root})
        request(e)
        if cancelErr != nil {
            return result, cancelErr
        }
    case "pause":
        if command.Paused == nil {
            return result, errors.New("QUEUE_BAD_REQUEST")
        }
        status, pauseErr := store.SetPaused(ctx, *command.Paused)
        result.Status = &status
        if pauseErr != nil {
            return result, pauseErr
        }
        if !*command.Paused {
            if err = start(root); err != nil {
                return result, err
            }
        }
    case "status":
    default:
        return result, errors.New("QUEUE_BAD_REQUEST")
    }
    status, statusErr := store.Status(ctx)
    if statusErr == nil && command.Action == "status" && status.Slots == 0 {
        return result, errors.New("QUEUE_NOT_ENABLED")
    }
    status.CoordinatorRunning = coordinatorRunning(root)
    // A machine query can revive backlog after reboot. Per-run show never wakes work.
    if machineQuery && statusErr == nil && status.Queued > 0 && !status.Paused && !status.CoordinatorRunning {
        _ = start(root)
        status.CoordinatorRunning = coordinatorRunning(root)
    }
    result.Status = &status
    return result, statusErr
}

func resetQueue(ctx context.Context, root string, store *queuestate.Store, identity queuestate.Identity) (queue.Status, error) {
    // Serialize the liveness check and reset with reservation and launch, not
    // the Coordinator's entire lifetime (it can be alive with stale rows).
    lock, err := queueLock(root, "dispatch.lock", true)
    if errors.Is(err, unix.EWOULDBLOCK) {
        return queue.Status{}, errors.New("QUEUE_CAPACITY_BUSY")
    }
    if err != nil {
        return queue.Status{}, err
    }
    defer lock.Close()
    changed, err := store.HostChanged(ctx, identity)
    if err != nil {
        return queue.Status{}, err
    }
    if !changed {
        rows, err := store.Active(ctx)
        if err != nil {
            return queue.Status{}, err
        }
        for _, e := range rows {
            if err := verifyInactiveRun(e); err != nil {
                return queue.Status{}, err
            }
        }
    }
    return store.Reset(ctx, identity)
}

func verifyInactiveRun(e queuestate.Entry) error {
    dir, err := runPath(queuedExecution(e, "status"))
    if err == nil {
        var r *wire.RunRecord
        r, err = read(dir)
        if err == nil {
            boot, bootErr := readBootID()
            if bootErr != nil {
                return errors.New("QUEUE_CAPACITY_BUSY")
            }
            if !differentBoot(r, boot) && (supervisorProcessAlive(r) ||
                r.ChildPID > 0 && groupAlive(r.ChildPID) ||
                r.SupervisorPID == 0 && !terminal(r.Status) && r.Phase == "starting") {
                return errors.New("QUEUE_CAPACITY_BUSY")
            }
            return nil
        }
    }
    if errors.Is(err, os.ErrNotExist) || err.Error() == "RUN_NOT_FOUND" {
        return nil
    }
    return err
}

// All Loaf projects for this SSH user share this inode, even across custom
// remote roots and before queue enable. No queue state is needed for a transfer.
func lockMachineActivity(exclusive bool) (*os.File, error) {
    home, err := os.UserHomeDir()
    if err != nil || !filepath.IsAbs(home) {
        return nil, errors.New("UNSAFE_PATH")
    }
    f, err := os.OpenFile(home, os.O_RDONLY|unix.O_DIRECTORY, 0)
    if err != nil {
        return nil, err
    }
    mode := unix.LOCK_SH
    if exclusive {
        mode = unix.LOCK_EX
    }
    if err := unix.Flock(int(f.Fd()), mode|unix.LOCK_NB); err != nil {
        f.Close()
        return nil, err
    }
    return f, nil
}

type activityLock struct {
    *os.File
    machine *os.File
}

func (l *activityLock) Close() error {
    defer l.machine.Close()
    return l.File.Close()
}

func (l *activityLock) files() []*os.File { return []*os.File{l.File, l.machine} }

func detectGPUIDs(ctx context.Context) []string {
    probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
    defer cancel()
    out, err := exec.CommandContext(probeCtx, "nvidia-smi", "--query-gpu=index", "--format=csv,noheader").Output()
    if err != nil {
        return nil
    }
    gpus := []string{}
    for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
        id := strings.TrimSpace(line)
        if id != "" {
            gpus = append(gpus, id)
        }
    }
    return gpus
}

func writeQueueFileAtomic(root, name string, data []byte) error {
    var suffix [8]byte
    if _, err := rand.Read(suffix[:]); err != nil {
        return errors.New("QUEUE_WRITE_FAILED")
    }
    tmp := filepath.Join(root, "."+name+"."+hex.EncodeToString(suffix[:])+".tmp")
    file, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY|unix.O_NOFOLLOW, 0600)
    if err != nil {
        return errors.New("QUEUE_WRITE_FAILED")
    }
    cleanup := true
    defer func() {
        if cleanup {
            _ = os.Remove(tmp)
        }
    }()
    if _, err = file.Write(data); err != nil {
        file.Close()
        return errors.New("QUEUE_WRITE_FAILED")
    }
    if err = file.Sync(); err != nil {
        file.Close()
        return errors.New("QUEUE_WRITE_FAILED")
    }
    if err = file.Close(); err != nil {
        return errors.New("QUEUE_WRITE_FAILED")
    }
    if err = os.Rename(tmp, filepath.Join(root, name)); err != nil {
        return errors.New("QUEUE_WRITE_FAILED")
    }
    cleanup = false
    if dir, err := os.Open(root); err == nil {
        _ = dir.Sync()
        dir.Close()
    }
    return nil
}

func saveQueueWebhook(root string, cfg queueWebhookConfig) error {
    data, err := json.Marshal(cfg)
    if err != nil {
        return errors.New("QUEUE_WRITE_FAILED")
    }
    return writeQueueFileAtomic(root, "webhook.json", data)
}

func loadQueueWebhook(root string) queueWebhookConfig {
    f, err := os.OpenFile(filepath.Join(root, "webhook.json"), os.O_RDONLY|unix.O_NOFOLLOW, 0)
    if err != nil {
        return queueWebhookConfig{}
    }
    defer f.Close()
    data, err := io.ReadAll(io.LimitReader(f, 64<<10))
    if err != nil {
        return queueWebhookConfig{}
    }
    var cfg queueWebhookConfig
    _ = json.Unmarshal(data, &cfg)
    return cfg
}

func validateQueueExecution(q queue.Request, e queue.Execution) error {
    if !wire.CompatibleVersion(wire.Version, e.Version) {
        return errors.New("VERSION_MISMATCH")
    }
    if !identifier.MatchString(q.ProjectID) || !identifier.MatchString(q.RunID) || !filepath.IsAbs(e.Root) || filepath.Clean(e.Root) != e.Root || e.Root == "/" {
        return errors.New("QUEUE_BAD_REQUEST")
    }
    home, _ := os.UserHomeDir()
    if e.Root == home {
        return errors.New("UNSAFE_PATH")
    }
    return validateExecution(wire.Request{Action: "launch", Args: e.Args, Setup: e.Setup, Env: e.Env, SharedDirs: e.SharedDirs, Outputs: e.Outputs})
}

func queuedExecution(e queuestate.Entry, action string) wire.Request {
    env := maps.Clone(e.Execution.Env)
    if action == "launch" && len(e.Request.GPUIDs) > 0 {
        if env == nil {
            env = map[string]string{}
        }
        if _, explicit := env["CUDA_VISIBLE_DEVICES"]; !explicit {
            env["CUDA_VISIBLE_DEVICES"] = strings.Join(e.Request.GPUIDs, ",")
        }
    }
    req := wire.Request{
        FormatVersion:            wire.FormatVersion,
        Version:                  e.Execution.Version,
        Action:                   action,
        Root:                     e.Execution.Root,
        ProjectID:                e.Request.ProjectID,
        RunID:                    e.Request.RunID,
        JobKey:                   e.Execution.JobKey,
        Target:                   e.Execution.Target,
        Args:                     slices.Clone(e.Execution.Args),
        Setup:                    e.Execution.Setup,
        Env:                      env,
        SharedDirs:               slices.Clone(e.Execution.SharedDirs),
        Outputs:                  slices.Clone(e.Execution.Outputs),
        MaxRuntimeMillis:         e.Execution.MaxRuntimeMillis,
        AutoStop:                 e.Execution.AutoStop,
        AutoStopDelayMillis:      e.Execution.AutoStopDelayMillis,
        WebhookURL:               e.Execution.WebhookURL,
        WebhookBearer:            e.Execution.WebhookBearer,
        WebhookAllowInsecureHTTP: e.Execution.WebhookAllowInsecureHTTP,
    }
    if action == "launch" {
        req.QueueTargetID = e.Request.TargetID
        req.AttemptedAt = e.Request.AttemptedAt
    }
    return req
}

// releaseQueueSlotBestEffort marks a lost or cleaned queued run completed so its GPU slot is freed.
func releaseQueueSlotBestEffort(runID, reason string) {
    root, err := QueueDirectory()
    if err != nil {
        return
    }
    path := filepath.Join(root, "state.sqlite3")
    if _, err := os.Lstat(path); err != nil {
        return
    }
    identity, err := queueIdentity("")
    if err != nil {
        return
    }
    ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
    defer cancel()
    store, err := queuestate.Open(ctx, path, identity, true)
    if err != nil {
        queueDiagnostic(root, "release_slot_open:"+queuestate.ErrorCode(err).Error())
        return
    }
    if err := store.CompleteByRunID(ctx, runID, reason); err != nil {
        queueDiagnostic(root, "release_slot_complete:"+queuestate.ErrorCode(err).Error())
    }
    store.Close()
    wakeCoordinatorIfPresent()
}

// QueueRunGuard affects only Run IDs already claimed by this queue. An unrelated
// direct Run never acquires queue prerequisites, even on a cloned queue database.
func QueueRunGuard(req wire.Request, launching bool) error {
    root, err := QueueDirectory()
    if err != nil {
        return err
    }
    if _, err = os.Lstat(filepath.Join(root, "claims", req.RunID)); errors.Is(err, os.ErrNotExist) {
        if launching && req.QueueTargetID != "" {
            return errors.New("QUEUE_NO_START")
        }
        return nil
    } else if err != nil {
        return errors.New("QUEUE_UNSAFE_STATE")
    }
    identity, err := queueIdentity("")
    if err != nil {
        return err
    }
    store, err := queuestate.Open(context.Background(), filepath.Join(root, "state.sqlite3"), identity, false)
    if err != nil {
        return queuestate.ErrorCode(err)
    }
    defer store.Close()
    e, err := store.Run(context.Background(), req.RunID)
    if errors.Is(err, sql.ErrNoRows) {
        return errors.New("QUEUE_NO_START")
    }
    if err != nil {
        return queuestate.ErrorCode(err)
    }
    if e.Request.ProjectID != req.ProjectID || e.Execution.Root != req.Root {
        return errors.New("QUEUE_IDENTITY_MISMATCH")
    }
    if launching {
        if e.Request.State != "dispatching" || !e.Attempted {
            return errors.New("QUEUE_NO_START")
        }
        if req.QueueTargetID != e.Request.TargetID || req.AttemptedAt == nil || e.Request.AttemptedAt == nil || !req.AttemptedAt.Equal(*e.Request.AttemptedAt) {
            return errors.New("QUEUE_IDENTITY_MISMATCH")
        }
        expected := queuedExecution(e, "launch")
        if !sameExecution(expected, req) {
            return errors.New("QUEUE_IDENTITY_MISMATCH")
        }
    } else if e.Request.State != "preparing" {
        return errors.New("QUEUE_NO_START")
    }
    return nil
}

func claimQueuedRun(root, id string) error {
    dir := filepath.Join(root, "claims")
    if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
        return errors.New("QUEUE_WRITE_FAILED")
    }
    var stat unix.Stat_t
    if unix.Lstat(dir, &stat) != nil || stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0077 != 0 {
        return errors.New("QUEUE_UNSAFE_STATE")
    }
    file, err := os.OpenFile(filepath.Join(dir, id), os.O_CREATE|os.O_EXCL|os.O_RDWR|unix.O_NOFOLLOW, 0600)
    if errors.Is(err, os.ErrExist) {
        if unix.Lstat(filepath.Join(dir, id), &stat) != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Uid != uint32(os.Geteuid()) || stat.Mode&0077 != 0 {
            return errors.New("QUEUE_UNSAFE_STATE")
        }
        return nil
    }
    if err != nil {
        return errors.New("QUEUE_WRITE_FAILED")
    }
    err = file.Sync()
    file.Close()
    if err != nil {
        return errors.New("QUEUE_WRITE_FAILED")
    }
    for _, name := range []string{dir, root} {
        parent, err := os.Open(name)
        if err != nil {
            return errors.New("QUEUE_WRITE_FAILED")
        }
        err = parent.Sync()
        parent.Close()
        if err != nil {
            return errors.New("QUEUE_WRITE_FAILED")
        }
    }
    return nil
}

// Coordinate is the detached, event-driven single-owner dispatch entrypoint.
// Wakes immediately on SIGUSR1 (enqueue/resume/supervisor exit), checks active
// jobs every 1s, triggers optional --idle-shutdown, and exits after 5m idle.
func Coordinate(root string) error {
    expected, err := QueueDirectory()
    if err != nil || root != expected {
        return errors.New("QUEUE_UNSAFE_STATE")
    }
    identity, err := queueIdentity("")
    if err != nil {
        return err
    }
    ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
    defer cancel()
    // Register SIGUSR1 handler before acquiring coordinator.lock or publishing coordinator.pid
    // so an early wake signal can never trigger Linux's default termination action.
    wakeCh := make(chan os.Signal, 4)
    signal.Notify(wakeCh, syscall.SIGUSR1)
    defer signal.Stop(wakeCh)

    store, err := queuestate.Open(ctx, filepath.Join(root, "state.sqlite3"), identity, true)
    if err != nil {
        return queuestate.ErrorCode(err)
    }
    defer store.Close()
    lock, err := queueOwnerLock(root, true)
    if err != nil {
        return err
    }
    defer lock.Close()

    pidPath := filepath.Join(root, "coordinator.pid")
    if self, selfErr := process(os.Getpid()); selfErr == nil {
        if bootID, bootErr := readBootID(); bootErr == nil {
            _ = writeQueueFileAtomic(root, "coordinator.pid", []byte(fmt.Sprintf("%d %s %s\n", os.Getpid(), self.start, bootID)))
            defer os.Remove(pidPath)
        }
    }

    engine := coordinator.Coordinator{Store: store, Runs: queueRuns{}}
    var idleSince time.Time
    timer := time.NewTimer(time.Second)
    defer timer.Stop()

    for {
        dispatch, lockErr := queueLock(root, "dispatch.lock", true)
        if lockErr == nil {
            err = engine.Tick(ctx)
            dispatch.Close()
        } else if !errors.Is(lockErr, unix.EWOULDBLOCK) {
            err = lockErr
        } else {
            err = nil // A reset is in progress.
        }
        if err != nil && ctx.Err() == nil {
            queueDiagnostic(root, queuestate.ErrorCode(err).Error())
        }
        status, statusErr := store.Status(ctx)
        nextInterval := time.Second
        if statusErr == nil {
            busy := status.Reserved > 0 || (status.Queued > 0 && !status.Paused)
            if busy {
                idleSince = time.Time{}
                nextInterval = time.Second
            } else {
                if idleSince.IsZero() {
                    idleSince = time.Now()
                }
                idleFor := time.Since(idleSince)
                if status.IdleShutdownMillis > 0 && !status.Paused {
                    targetIdle := time.Duration(status.IdleShutdownMillis) * time.Millisecond
                    if idleFor >= targetIdle {
                        if shutdownIdleQueue(ctx, root, engine, idleFor, triggerRemoteShutdown) {
                            return nil
                        }
                        idleSince = time.Time{}
                        idleFor = 0
                    }
                    remaining := targetIdle - idleFor
                    nextInterval = min(5*time.Second, max(200*time.Millisecond, remaining))
                } else {
                    if idleFor >= coordinatorIdleExit {
                        return nil
                    }
                    nextInterval = 5 * time.Second
                }
            }
        }
        if !timer.Stop() {
            select {
            case <-timer.C:
            default:
            }
        }
        timer.Reset(nextInterval)
        select {
        case <-ctx.Done():
            return nil
        case <-wakeCh:
        case <-timer.C:
        }
    }
}

func shutdownIdleQueue(ctx context.Context, root string, engine coordinator.Coordinator, idle time.Duration, shutdown func()) bool {
    lock, err := lockMachineActivity(true)
    if err != nil {
        return false
    }
    defer lock.Close()
    threshold, err := engine.IdleShutdownReady(ctx, idle)
    if err != nil || threshold == 0 {
        return false
    }
    sendIdleShutdownWebhook(root, threshold)
    if ready, err := engine.IdleShutdownReady(ctx, idle); err != nil || ready == 0 {
        return false
    }
    shutdown()
    return true
}

// Fallback shutdown must respect work on the machine even when no local
// client remains to do the cloud queue check.
func queueIdleForAutoStop(ctx context.Context) bool {
    root, err := QueueDirectory()
    if err != nil {
        return false
    }
    path := filepath.Join(root, "state.sqlite3")
    if _, err := os.Lstat(path); err != nil {
        return errors.Is(err, os.ErrNotExist)
    }
    identity, err := queueIdentity("")
    if err != nil {
        return false
    }
    store, err := queuestate.Open(ctx, path, identity, false)
    if err != nil {
        return false
    }
    defer store.Close()
    hasWork, err := store.HasUnfinished(ctx)
    return err == nil && !hasWork
}

func sendIdleShutdownWebhook(root string, idle time.Duration) {
    cfg := loadQueueWebhook(root)
    if cfg.URL == "" {
        return
    }
    ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancel()
    _ = webhook.Send(ctx, nil, webhook.Config{
        URL:               cfg.URL,
        BearerToken:       cfg.Bearer,
        AllowInsecureHTTP: cfg.AllowInsecureHTTP,
    }, webhook.Payload{
        Event:       "queue.idle_shutdown",
        Status:      "idle",
        Reason:      "IDLE_SHUTDOWN_" + idle.String(),
        AutoStopped: true,
        OccurredAt:  time.Now().UTC(),
    })
}

type queueRuns struct{}

func permanentQueueRunError(err error) (string, bool) {
    if err == nil {
        return "", false
    }
    code := err.Error()
    switch code {
    case "RUN_CLEANED", "RUN_NOT_FOUND", "BAD_COMMAND", "BAD_ENV", "UNSAFE_PATH", "PROJECT_MISMATCH", "QUEUE_NO_START", "QUEUE_IDENTITY_MISMATCH", "COPY_FAILED", "START_FAILED":
        return code, true
    }
    return "", false
}

func (queueRuns) Launch(ctx context.Context, e queuestate.Entry) coordinator.Outcome {
    if ctx.Err() != nil {
        return coordinator.Outcome{}
    }
    req := queuedExecution(e, "launch")
    if err := QueueRunGuard(req, true); err != nil {
        if code, permanent := permanentQueueRunError(err); permanent {
            return coordinator.Outcome{Terminal: true, Code: code}
        }
        return coordinator.Outcome{Code: "QUEUE_NO_START"}
    }
    r, err := Handle(req)
    return queueOutcomeWithError(e, r, err)
}

func (queueRuns) Observe(ctx context.Context, e queuestate.Entry) coordinator.Outcome {
    if ctx.Err() != nil {
        return coordinator.Outcome{}
    }
    r, err := Handle(queuedExecution(e, "status"))
    return queueOutcomeWithError(e, r, err)
}

func queueOutcomeWithError(e queuestate.Entry, r *wire.RunRecord, err error) coordinator.Outcome {
    if code, permanent := permanentQueueRunError(err); permanent {
        return coordinator.Outcome{Terminal: true, Code: code}
    }
    return queueOutcome(e, r)
}

func queueOutcome(e queuestate.Entry, r *wire.RunRecord) coordinator.Outcome {
    if r == nil {
        return coordinator.Outcome{}
    }
    if r.Phase == "copying" && wire.Terminal(r.Status) {
        return coordinator.Outcome{Terminal: true, Code: "COPY_FAILED"}
    }
    if r.Request.Root != e.Execution.Root || r.Request.RunID != e.Request.RunID || r.Request.ProjectID != e.Request.ProjectID || r.Request.Version != e.Execution.Version {
        return coordinator.Outcome{Code: "QUEUE_RUN_MISMATCH"}
    }
    if r.Phase == "prepared" && len(r.Request.Args) == 0 {
        return coordinator.Outcome{Code: "QUEUE_DISPATCH_UNCONFIRMED"}
    }
    if !sameExecution(r.Request, queuedExecution(e, "launch")) {
        return coordinator.Outcome{Code: "QUEUE_RUN_MISMATCH"}
    }
    if r.Request.QueueTargetID != e.Request.TargetID || r.Request.AttemptedAt == nil || e.Request.AttemptedAt == nil || !r.Request.AttemptedAt.Equal(*e.Request.AttemptedAt) {
        return coordinator.Outcome{Code: "QUEUE_RUN_MISMATCH"}
    }
    if r.Status == "unknown" {
        return coordinator.Outcome{Code: "QUEUE_EXECUTION_UNCONFIRMED"}
    }
    return coordinator.Outcome{Accepted: r.SupervisorPID > 0 || wire.Terminal(r.Status), Terminal: wire.Terminal(r.Status)}
}

func queueOwnerLock(root string, create bool) (*os.File, error) {
    return queueLock(root, "coordinator.lock", create)
}

func queueLock(root, name string, create bool) (*os.File, error) {
    flags := os.O_RDWR | unix.O_NOFOLLOW | unix.O_NONBLOCK
    if create {
        flags |= os.O_CREATE
    }
    file, err := os.OpenFile(filepath.Join(root, name), flags, 0600)
    if err != nil {
        return nil, err
    }
    var stat unix.Stat_t
    if unix.Fstat(int(file.Fd()), &stat) != nil || stat.Uid != uint32(os.Geteuid()) || stat.Mode&unix.S_IFMT != unix.S_IFREG {
        file.Close()
        return nil, errors.New("QUEUE_UNSAFE_STATE")
    }
    if err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
        file.Close()
        return nil, err
    }
    return file, nil
}

func coordinatorRunning(root string) bool {
    lock, err := queueOwnerLock(root, false)
    if lock != nil {
        lock.Close()
    }
    return errors.Is(err, unix.EWOULDBLOCK)
}

func signalCoordinator(root string) {
    f, err := os.OpenFile(filepath.Join(root, "coordinator.pid"), os.O_RDONLY|unix.O_NOFOLLOW, 0)
    if err != nil {
        return
    }
    defer f.Close()
    data, err := io.ReadAll(io.LimitReader(f, 256))
    if err != nil {
        return
    }
    fields := strings.Fields(string(data))
    if len(fields) != 3 {
        return
    }
    pid, err := strconv.Atoi(fields[0])
    if err != nil || pid <= 1 {
        return
    }
    expectedStart, expectedBoot := fields[1], fields[2]
    currentBoot, err := readBootID()
    if err != nil || currentBoot != expectedBoot {
        return
    }
    if info, err := process(pid); err == nil && info.uid == uint32(os.Geteuid()) && info.start == expectedStart {
        _ = unix.Kill(pid, unix.SIGUSR1)
    }
}

func wakeCoordinatorIfPresent() {
    root, err := QueueDirectory()
    if err != nil {
        return
    }
    if coordinatorRunning(root) {
        signalCoordinator(root)
    }
}

func wakeOrStartCoordinator(root string) error {
    if coordinatorRunning(root) {
        signalCoordinator(root)
        return nil
    }
    exe, err := os.Executable()
    if err != nil {
        return errors.New("QUEUE_COORDINATOR_UNCONFIRMED")
    }
    null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
    if err != nil {
        return errors.New("QUEUE_COORDINATOR_UNCONFIRMED")
    }
    defer null.Close()
    cmd := exec.Command(exe, "__coordinate", root)
    cmd.Stdin = null
    cmd.Stdout = null
    cmd.Stderr = null
    cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
    if err = cmd.Start(); err != nil {
        return errors.New("QUEUE_COORDINATOR_UNCONFIRMED")
    }
    _ = cmd.Process.Release()
    deadline := time.Now().Add(2 * time.Second)
    for time.Now().Before(deadline) {
        if coordinatorRunning(root) {
            signalCoordinator(root)
            return nil
        }
        time.Sleep(10 * time.Millisecond)
    }
    return errors.New("QUEUE_COORDINATOR_UNCONFIRMED")
}

func queueDiagnostic(root, code string) {
    path := filepath.Join(root, "coordinator.log")
    flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND | unix.O_NOFOLLOW
    if info, err := os.Lstat(path); err == nil && info.Size() > 64<<10 {
        flags = os.O_WRONLY | os.O_TRUNC | unix.O_NOFOLLOW
    }
    file, err := os.OpenFile(path, flags, 0600)
    if err != nil {
        return
    }
    defer file.Close()
    fmt.Fprintln(file, time.Now().UTC().Format(time.RFC3339), code)
}
