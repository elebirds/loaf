// Package remote owns Linux execution records and per-run supervision.
package remote

import (
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "io"
    "maps"
    "math"
    "os"
    "os/exec"
    "os/signal"
    "path/filepath"
    "regexp"
    "slices"
    "strconv"
    "strings"
    "syscall"
    "time"

    remotestate "github.com/elebirds/loaf/internal/state/remote"
    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,80}$`)

// Serve reads exactly one request and writes exactly one response.
func Serve(in io.Reader, out io.Writer) int {
    var req wire.Request
    decoder := json.NewDecoder(io.LimitReader(in, 1<<20))
    decoder.DisallowUnknownFields()
    err := decoder.Decode(&req)
    if err == nil {
        var trailing any
        if decoder.Decode(&trailing) != io.EOF {
            err = errors.New("BAD_REQUEST")
        }
    }
    if err != nil {
        err = errors.New("BAD_REQUEST")
    }
    response := wire.Response{FormatVersion: 1, Version: wire.Version}
    if req.DestinationFS != nil && req.Action != "outputs" {
        err = errors.New("BAD_REQUEST")
    }
    if err == nil && req.Action == "queue" {
        ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
        defer cancel()
        result, queueErr := QueueControl(ctx, req)
        response.Queue = &result
        err = queueErr
    } else if err == nil && req.Action == "status-batch" {
        records, tails, batchErr := StatusBatch(req)
        response.Records = records
        response.LogTails = tails
        err = batchErr
    } else if err == nil && req.Action == "machine-health" {
        ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
        defer cancel()
        health, healthErr := MachineHealth(ctx, req)
        response.Health = &health
        err = healthErr
    } else if err == nil && req.Action == "clean" {
        ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
        defer cancel()
        response.Cleanup, err = Clean(ctx, req, false)
    } else if err == nil && req.Action == "inventory" {
        ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
        defer cancel()
        inventory, inventoryErr := Inventory(ctx, req)
        response.Inventory = &inventory
        err = inventoryErr
    } else if err == nil && req.Action == "outputs" {
        ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
        defer cancel()
        selection, selectionErr := Outputs(ctx, req)
        response.Outputs = &selection
        err = selectionErr
    } else if err == nil && (req.Action == "observe" || req.Action == "follow") {
        ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
        defer cancel()
        if req.Action == "follow" {
            if streamErr := Follow(ctx, req, out); streamErr != nil {
                _ = json.NewEncoder(out).Encode(wire.Response{FormatVersion: 1, Version: wire.Version, Error: &wire.Error{Code: streamErr.Error()}})
                return 1
            }
            return 0
        }
        observed, observeErr := Observe(ctx, req)
        response.Record = observed.Record
        response.Log = &observed.Log
        err = observeErr
    } else if err == nil {
        rec, handleErr := Handle(req)
        if rec != nil {
            copyRec := *rec
            stripPrivateRecord(&copyRec)
            response.Record = &copyRec
        }
        err = handleErr
    }
    response.OK = err == nil
    if err != nil {
        response.Error = &wire.Error{Code: err.Error()}
        var pathErr *outputError
        if errors.As(err, &pathErr) {
            response.Error.Path = pathErr.path
        }
    }
    if err := json.NewEncoder(out).Encode(response); err != nil {
        return 1
    }
    if !response.OK {
        return 1
    }
    return 0
}

// Handle is the internal control surface reused by the client execution use cases.
func Handle(req wire.Request) (*wire.RunRecord, error) {
    if req.DestinationFS != nil {
        return nil, errors.New("BAD_REQUEST")
    }
    if req.FormatVersion != wire.FormatVersion {
        return nil, errors.New("BAD_FORMAT")
    }
    if !wire.CompatibleVersion(wire.Version, req.Version) {
        return nil, errors.New("VERSION_MISMATCH")
    }
    if req.Action == "version" {
        return nil, nil
    }
    root, err := resolveSafeRoot(req.Root)
    if err != nil {
        return nil, err
    }
    req.Root = root
    dir, err := runPath(req)
    if err != nil {
        return nil, err
    }
    if req.Action == "status" || req.Action == "stop" || req.Action == "launch" || req.Action == wire.ActionCancelAutoStop {
        if err := cleanedAvailability(req, dir); err != nil {
            return nil, err
        }
    }
    switch req.Action {
    case "launch":
        return launch(req, dir)
    case "status":
        return status(dir)
    case "stop":
        return stop(req, dir)
    case wire.ActionCancelAutoStop:
        return nil, cancelAutoStop(dir)
    default:
        return nil, errors.New("BAD_ACTION")
    }
}

// StatusBatch returns status records and failure tails for multiple runs in one SSH call.
func StatusBatch(req wire.Request) (map[string]*wire.RunRecord, map[string]string, error) {
    if req.FormatVersion != wire.FormatVersion {
        return nil, nil, errors.New("BAD_FORMAT")
    }
    if !wire.CompatibleVersion(wire.Version, req.Version) {
        return nil, nil, errors.New("VERSION_MISMATCH")
    }
    if !identifier.MatchString(req.ProjectID) || len(req.RunIDs) == 0 || len(req.RunIDs) > 1000 {
        return nil, nil, errors.New("BAD_REQUEST")
    }
    root, err := resolveSafeRoot(req.Root)
    if err != nil {
        return nil, nil, err
    }
    state, err := remotestate.Open(root, false)
    if err != nil {
        return nil, nil, err
    }
    if err := state.VerifyProject(req.ProjectID); err != nil {
        state.Close()
        return nil, nil, err
    }
    rawRecords, err := state.Runs(req.RunIDs)
    state.Close()
    if err != nil {
        return nil, nil, err
    }
    records := make(map[string]*wire.RunRecord, len(rawRecords))
    tails := map[string]string{}
    runsDir := filepath.Join(root, "runs")
    for _, id := range req.RunIDs {
        r, ok := rawRecords[id]
        if !ok || r == nil {
            continue
        }
        dir := filepath.Join(runsDir, id)
        evaluated := evaluateLiveStatus(dir, r)
        stripPrivateRecord(evaluated)
        records[id] = evaluated
        if evaluated.Status == "failed" || evaluated.Status == "lost" {
            if tail := readFailureTail(dir); tail != "" {
                tails[id] = tail
            }
        }
    }
    return records, tails, nil
}

// MachineHealth probes free disk space, /root/autodl-tmp availability, and GPU occupancy.
func MachineHealth(ctx context.Context, req wire.Request) (wire.MachineHealth, error) {
    var health wire.MachineHealth
    if req.FormatVersion != wire.FormatVersion {
        return health, errors.New("BAD_FORMAT")
    }
    if !wire.CompatibleVersion(wire.Version, req.Version) {
        return health, errors.New("VERSION_MISMATCH")
    }
    target := req.Root
    home, _ := os.UserHomeDir()
    if target == "" {
        target = home
    } else if strings.HasPrefix(target, "~/") && home != "" {
        target = filepath.Join(home, target[2:])
    }
    health.RemoteDir = target
    if target != "" {
        probe := filepath.Clean(target)
        for {
            var st unix.Statfs_t
            if unix.Statfs(probe, &st) == nil {
                const gib = float64(1 << 30)
                freeBytes := float64(uint64(st.Bavail) * uint64(st.Bsize))
                totalBytes := float64(uint64(st.Blocks) * uint64(st.Bsize))
                health.FreeDiskGB = math.Round(freeBytes/gib*100) / 100
                health.TotalDiskGB = math.Round(totalBytes/gib*100) / 100
                break
            }
            parent := filepath.Dir(probe)
            if parent == probe {
                break
            }
            probe = parent
        }
    }
    if info, err := os.Stat("/root/autodl-tmp"); err == nil && info.IsDir() && unix.Access("/root/autodl-tmp", unix.W_OK) == nil {
        health.HasAutoDLTmp = true
    }
    health.GPUs = probeGPUs(ctx)
    return health, nil
}

func probeGPUs(ctx context.Context) []wire.GPUInfo {
    probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
    defer cancel()
    out, err := exec.CommandContext(probeCtx, "nvidia-smi", "--query-gpu=index,uuid,name,memory.total,memory.used,memory.free,utilization.gpu", "--format=csv,noheader,nounits").Output()
    if err != nil {
        return nil
    }
    procCounts := map[string]int{}
    if procOut, procErr := exec.CommandContext(probeCtx, "nvidia-smi", "--query-compute-apps=gpu_uuid", "--format=csv,noheader").Output(); procErr == nil {
        for _, line := range strings.Split(strings.TrimSpace(string(procOut)), "\n") {
            if uuid := strings.TrimSpace(line); uuid != "" {
                procCounts[uuid]++
            }
        }
    }
    gpus := []wire.GPUInfo{}
    for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
        line = strings.TrimSpace(line)
        if line == "" {
            continue
        }
        parts := strings.Split(line, ",")
        if len(parts) < 7 {
            continue
        }
        idx, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
        uuid := strings.TrimSpace(parts[1])
        memTotal, _ := strconv.Atoi(strings.TrimSpace(parts[3]))
        memUsed, _ := strconv.Atoi(strings.TrimSpace(parts[4]))
        memFree, freeErr := strconv.Atoi(strings.TrimSpace(parts[5]))
        if freeErr != nil && memTotal >= memUsed {
            memFree = memTotal - memUsed
        }
        util, _ := strconv.Atoi(strings.TrimSpace(parts[6]))
        gpus = append(gpus, wire.GPUInfo{
            Index:         idx,
            Name:          strings.TrimSpace(parts[2]),
            MemoryTotalMB: memTotal,
            MemoryUsedMB:  memUsed,
            MemoryFreeMB:  memFree,
            Utilization:   util,
            Processes:     procCounts[uuid],
        })
    }
    return gpus
}

func runPath(req wire.Request) (string, error) {
    if !identifier.MatchString(req.ProjectID) || !identifier.MatchString(req.RunID) {
        return "", errors.New("UNSAFE_PATH")
    }
    root, err := resolveSafeRoot(req.Root)
    if err != nil {
        return "", err
    }
    state, err := remotestate.Open(root, false)
    if err != nil {
        return "", err
    }
    err = state.VerifyProject(req.ProjectID)
    state.Close()
    if err != nil {
        return "", err
    }
    runs := filepath.Join(root, "runs")
    if req.Action != "status" && req.Action != "stop" && req.Action != wire.ActionCancelAutoStop {
        if err := os.MkdirAll(runs, 0700); err != nil {
            return "", errors.New("WRITE_FAILED")
        }
    } else if _, err := os.Lstat(runs); errors.Is(err, os.ErrNotExist) {
        return "", errors.New("RUN_NOT_FOUND")
    }
    info, err := os.Lstat(runs)
    if err != nil || !info.IsDir() {
        return "", errors.New("UNSAFE_PATH")
    }
    dir := filepath.Join(runs, req.RunID)
    if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
        return "", errors.New("UNSAFE_PATH")
    }
    return dir, nil
}

// copyWork runs with the project lock held by its caller. A copied directory is
// not executable until its ready record is atomically committed.
func copyWork(ctx context.Context, req wire.Request, dir string) (*wire.RunRecord, error) {
    if err := cleanedAvailability(req, dir); err != nil {
        return nil, err
    }
    if err := QueueRunGuard(req, false); err != nil {
        return nil, err
    }
    r := &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "starting", Phase: "copying", CreatedAt: time.Now().UTC()}
    state, err := remotestate.Open(req.Root, true)
    if err != nil {
        return nil, err
    }
    err = state.CreateRun(r)
    state.Close()
    if err != nil {
        return nil, err
    }
    if err := os.Mkdir(dir, 0700); err != nil {
        return r, failCopy(dir, r, "COPY_FAILED")
    }
    source := filepath.Join(req.Root, "cache")
    info, err := os.Lstat(source)
    if err != nil || !info.IsDir() {
        return r, failCopy(dir, r, "UNSAFE_SOURCE")
    }
    begin := time.Now()
    if err := copyTreeCoW(ctx, source, filepath.Join(dir, "work")); err != nil {
        return r, failCopy(dir, r, "COPY_FAILED")
    }
    r.CopyMillis = time.Since(begin).Milliseconds()
    r.Phase = "prepared"
    return r, save(dir, r)
}

func failCopy(dir string, r *wire.RunRecord, reason string) error {
    now := time.Now().UTC()
    r.Status = "failed"
    r.Reason = reason
    r.CompletedAt = &now
    if err := save(dir, r); err != nil {
        return err
    }
    if reason == "UNSAFE_SOURCE" {
        return errors.New("UNSAFE_PATH")
    }
    return errors.New(reason)
}

// launch claims a prepared copy once. The cache is no longer consulted here.
func launch(req wire.Request, dir string) (*wire.RunRecord, error) {
    if err := validateExecution(req); err != nil {
        return nil, err
    }
    if _, err := read(dir); err != nil {
        return nil, err
    }
    claim, err := os.OpenFile(filepath.Join(dir, "launch.lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
    if err != nil {
        return nil, errors.New("RUN_NOT_FOUND")
    }
    defer claim.Close()
    if err := unix.Flock(int(claim.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
        return existingStart(req, dir)
    }
    defer unix.Flock(int(claim.Fd()), unix.LOCK_UN)
    if err := preparationAvailability(req); err != nil {
        return nil, err
    }
    r, err := read(dir)
    if err != nil {
        return nil, err
    }
    if r.Phase != "prepared" {
        return existingStart(req, dir)
    }
    if r.Request.Version != req.Version {
        return r, errors.New("RUN_EXISTS")
    }
    activity, err := lockMachineActivity(false)
    if err != nil {
        return r, errors.New("START_FAILED")
    }
    defer activity.Close()
    if err := QueueRunGuard(req, true); err != nil {
        return r, err
    }
    if err := ensureSharedDirs(req.Root, filepath.Join(dir, "work"), req.SharedDirs); err != nil {
        return r, err
    }
    r.Request = req
    r.Phase = "starting"
    if err := save(dir, r); err != nil {
        return r, err
    }
    exe, err := os.Executable()
    if err != nil {
        return r, errors.New("START_FAILED")
    }
    null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
    if err != nil {
        return r, errors.New("START_FAILED")
    }
    defer null.Close()
    cmd := exec.Command(exe, "__supervise", dir)
    cmd.Stdin = null
    cmd.Stdout = null
    cmd.Stderr = null
    cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
    if err := cmd.Start(); err != nil {
        r.Status = "failed"
        r.Reason = "SUPERVISOR_START_FAILED"
        now := time.Now().UTC()
        r.CompletedAt = &now
        _ = save(dir, r)
        return r, errors.New("START_FAILED")
    }
    go func() {
        _ = cmd.Wait()
    }()
    deadline := time.Now().Add(3 * time.Second)
    for time.Now().Before(deadline) {
        r, err = read(dir)
        if err == nil && (r.Status != "starting" || r.SupervisorPID != 0) {
            return r, nil
        }
        time.Sleep(10 * time.Millisecond)
    }
    return r, errors.New("SUBMISSION_UNKNOWN")
}

func existingStart(req wire.Request, dir string) (*wire.RunRecord, error) {
    r, err := status(dir)
    if err != nil && err.Error() == "RUN_NOT_FOUND" {
        return nil, errors.New("SUBMISSION_UNKNOWN")
    }
    if err == nil && r != nil {
        if r.Phase == "copying" {
            if r.Reason == "UNSAFE_SOURCE" {
                return r, errors.New("UNSAFE_PATH")
            }
            return r, errors.New("COPY_FAILED")
        }
        if r.Phase == "prepared" {
            return r, errors.New("SUBMISSION_UNKNOWN")
        }
        if len(r.Request.Args) > 0 && !sameExecution(r.Request, req) {
            return r, errors.New("RUN_EXISTS")
        }
    }
    return r, err
}

func sameExecution(a, b wire.Request) bool {
    return a.Version == b.Version && a.Root == b.Root && a.ProjectID == b.ProjectID && a.RunID == b.RunID &&
        a.JobKey == b.JobKey && a.Name == b.Name && a.Target == b.Target &&
        a.MaxRuntimeMillis == b.MaxRuntimeMillis && a.AutoStopDelayMillis == b.AutoStopDelayMillis &&
        a.Setup == b.Setup && a.AutoStop == b.AutoStop && a.WebhookURL == b.WebhookURL &&
        a.WebhookAllowInsecureHTTP == b.WebhookAllowInsecureHTTP &&
        slices.Equal(a.Args, b.Args) && slices.Equal(a.Outputs, b.Outputs) &&
        slices.Equal(a.SharedDirs, b.SharedDirs) && maps.Equal(a.Env, b.Env)
}

func terminal(s string) bool { return wire.Terminal(s) }

func read(dir string) (*wire.RunRecord, error) {
    state, err := remotestate.Open(filepath.Dir(filepath.Dir(dir)), false)
    if err != nil {
        return nil, err
    }
    defer state.Close()
    r, err := state.Run(filepath.Base(dir))
    if err != nil {
        return nil, err
    }
    if r.Request.Root != filepath.Dir(filepath.Dir(dir)) || r.Request.FormatVersion != wire.FormatVersion || state.VerifyProject(r.Request.ProjectID) != nil {
        return nil, errors.New("BAD_FORMAT")
    }
    return r, nil
}

func save(dir string, r *wire.RunRecord) error {
    state, err := remotestate.Open(filepath.Dir(filepath.Dir(dir)), true)
    if err != nil {
        return err
    }
    defer state.Close()
    return state.SaveRun(r)
}

func status(dir string) (*wire.RunRecord, error) {
    r, err := read(dir)
    if err != nil {
        return nil, err
    }
    return evaluateLiveStatus(dir, r), nil
}

func evaluateLiveStatus(dir string, r *wire.RunRecord) *wire.RunRecord {
    r, loss := checkLiveStatus(dir, r, false)
    if loss == "" {
        return r
    }
    // Serialize loss publication with stop, without blocking status while an
    // orphaned group is draining. An accepted stop owns the terminal result.
    lock, err := cleanupLock(filepath.Join(dir, "control.lock"), true)
    if err != nil {
        // A missing payload cannot contain an in-flight stop's control lock.
        if _, statErr := os.Lstat(dir); !errors.Is(statErr, os.ErrNotExist) {
            return r
        }
    }
    defer closeLock(lock)
    if fresh, err := read(dir); err == nil {
        r, loss = checkLiveStatus(dir, fresh, false)
        if loss != "" {
            markRunLost(dir, r, loss, true)
        }
    }
    return r
}

// checkLiveStatus reports a newly inferred loss separately from retained state.
// A dead supervisor on this boot does not prove its workload is dead.
func checkLiveStatus(dir string, r *wire.RunRecord, ownerKnownFree bool) (*wire.RunRecord, string) {
    if terminal(r.Status) {
        return r, ""
    }
    currentBoot, _ := readBootID()
    if differentBoot(r, currentBoot) {
        return r, "HOST_REBOOTED"
    }
    if r.SupervisorPID == 0 {
        if r.Status != "unknown" {
            r.Reason = "SUBMISSION_UNCONFIRMED"
        }
        return r, ""
    }
    if !ownerKnownFree && supervisorProcessAlive(r) && supervisorOwnsRun(dir) {
        return r, ""
    }
    // The owner may have recorded the child PGID or a terminal result since
    // this snapshot was loaded, immediately before releasing owner.lock.
    fresh, err := read(dir)
    if err != nil {
        r.Status, r.Reason = "unknown", "SUPERVISOR_LOST"
        return r, ""
    }
    r = fresh
    if terminal(r.Status) {
        return r, ""
    }
    if r.ChildPID > 0 && groupAlive(r.ChildPID) {
        r.Status, r.Reason = "unknown", "SUPERVISOR_LOST_CHILD_ALIVE"
        return r, ""
    }
    return r, "SUPERVISOR_LOST"
}

func differentBoot(r *wire.RunRecord, boot string) bool {
    return boot != "" && r.BootID != "" && boot != r.BootID
}

func supervisorProcessAlive(r *wire.RunRecord) bool {
    if r.SupervisorPID <= 1 {
        return false
    }
    identity, err := process(r.SupervisorPID)
    return err == nil && identity.uid == uint32(os.Geteuid()) && identity.start == r.SupervisorStart && identity.live()
}

func supervisorOwnsRun(dir string) bool {
    lock, err := cleanupLock(filepath.Join(dir, "owner.lock"), false)
    closeLock(lock)
    return err != nil && err.Error() == "CLEAN_BUSY"
}

func markRunLost(dir string, r *wire.RunRecord, reason string, persist bool) {
    now := time.Now().UTC()
    if !r.CreatedAt.IsZero() && now.Before(r.CreatedAt) {
        now = r.CreatedAt
    }
    r.Status = "lost"
    r.Reason = reason
    r.CompletedAt = &now
    if !persist {
        return
    }
    root := filepath.Dir(filepath.Dir(dir))
    if state, err := remotestate.Open(root, true); err == nil {
        _ = state.MarkLost(filepath.Base(dir), reason, now)
        state.Close()
    }
    if r.Request.QueueRequestID != "" {
        releaseQueueSlotBestEffort(r.Request.RunID, reason)
    }
}

var readBootID = func() (string, error) {
    data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
    if err != nil {
        return "", err
    }
    id := strings.TrimSpace(string(data))
    if id == "" {
        return "", errors.New("EMPTY_BOOT_ID")
    }
    return id, nil
}

type processInfo struct {
    state, start   string
    group, session int
    uid            uint32
}

func (p processInfo) live() bool { return p.state != "Z" && p.state != "X" }

func process(pid int) (processInfo, error) {
    var owner unix.Stat_t
    if err := unix.Stat(fmt.Sprintf("/proc/%d", pid), &owner); err != nil {
        return processInfo{}, err
    }
    data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
    if err != nil {
        return processInfo{}, err
    }
    end := strings.LastIndex(string(data), ") ")
    if end < 0 {
        return processInfo{}, errors.New("BAD_PROCESS")
    }
    fields := strings.Fields(string(data[end+2:]))
    if len(fields) < 20 {
        return processInfo{}, errors.New("BAD_PROCESS")
    }
    group, groupErr := strconv.Atoi(fields[2])
    session, sessionErr := strconv.Atoi(fields[3])
    if groupErr != nil || sessionErr != nil {
        return processInfo{}, errors.New("BAD_PROCESS")
    }
    return processInfo{fields[0], fields[19], group, session, owner.Uid}, nil
}
