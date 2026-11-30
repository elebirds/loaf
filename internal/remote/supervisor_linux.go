package remote

import (
    "context"
    "errors"
    "fmt"
    "io"
    "os"
    "os/exec"
    "os/signal"
    "path/filepath"
    "strconv"
    "sync"
    "syscall"
    "time"

    "github.com/elebirds/loaf/internal/webhook"
    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

const maxLogFileBytes int64 = 256 << 20 // 256 MiB per file (rotates once to output.log.prev)

type cappedLogWriter struct {
    mu      sync.Mutex
    path    string
    file    *os.File
    written int64
    limit   int64
}

func openCappedLog(path string) (*cappedLogWriter, error) {
    return openCappedLogWithLimit(path, maxLogFileBytes)
}

func openCappedLogWithLimit(path string, limit int64) (*cappedLogWriter, error) {
    if limit <= 0 {
        limit = maxLogFileBytes
    }
    f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
    if err != nil {
        return nil, err
    }
    var size int64
    if info, err := f.Stat(); err == nil {
        size = info.Size()
    }
    return &cappedLogWriter{path: path, file: f, written: size, limit: limit}, nil
}

func (w *cappedLogWriter) Write(p []byte) (int, error) {
    w.mu.Lock()
    defer w.mu.Unlock()
    if w.file == nil {
        return 0, os.ErrClosed
    }
    limit := w.limit
    if limit <= 0 {
        limit = maxLogFileBytes
    }
    if w.written > 0 && w.written+int64(len(p)) > limit {
        _ = w.file.Sync()
        _ = w.file.Close()
        w.file = nil
        _ = os.Rename(w.path, w.path+".prev")
        f, err := os.OpenFile(w.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
        if err != nil {
            return 0, err
        }
        w.file = f
        w.written = 0
    }
    n, err := w.file.Write(p)
    w.written += int64(n)
    return n, err
}

func (w *cappedLogWriter) SyncAndClose() error {
    w.mu.Lock()
    defer w.mu.Unlock()
    if w.file == nil {
        return nil
    }
    syncErr := w.file.Sync()
    closeErr := w.file.Close()
    w.file = nil
    if syncErr != nil {
        return syncErr
    }
    return closeErr
}

// Supervise owns one command until its real exit result has been durably saved.
func Supervise(dir string) error {
    r, err := read(dir)
    if err != nil {
        return err
    }
    expected, err := runPath(r.Request)
    if err != nil || expected != dir {
        return errors.New("UNSAFE_PATH")
    }
    activity, err := lockMachineActivity(false)
    if err != nil {
        return errors.New("START_FAILED")
    }
    defer func() { closeLock(activity) }()
    owner, err := os.OpenFile(filepath.Join(dir, "owner.lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
    if err != nil {
        return err
    }
    defer owner.Close()
    if info, statErr := owner.Stat(); statErr != nil || !info.Mode().IsRegular() {
        return errors.New("UNSAFE_PATH")
    }
    if err := unix.Flock(int(owner.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
        return err
    }
    defer unix.Flock(int(owner.Fd()), unix.LOCK_UN)
    r, err = read(dir)
    if err != nil {
        return err
    }
    if terminal(r.Status) || r.SupervisorPID != 0 {
        return errors.New("ALREADY_OWNED")
    }
    self, err := process(os.Getpid())
    if err != nil {
        return err
    }
    boot, err := readBootID()
    if err != nil {
        return err
    }
    r.SupervisorPID = os.Getpid()
    r.SupervisorStart = self.start
    r.BootID = boot

    sigCh := make(chan os.Signal, 4)
    signal.Notify(sigCh, syscall.SIGUSR1, syscall.SIGTERM, syscall.SIGINT)
    defer signal.Stop(sigCh)

    logWriter, err := openCappedLog(filepath.Join(dir, "output.log"))
    if err != nil {
        return err
    }
    if err := executeRun(dir, r, logWriter, sigCh); err != nil {
        _ = logWriter.SyncAndClose()
        return err
    }
    logErr := logWriter.SyncAndClose()

    lock, err := lockRun(dir)
    if err != nil {
        return err
    }
    if terminal(r.Status) {
        now := time.Now().UTC()
        if !r.CreatedAt.IsZero() && now.Before(r.CreatedAt) {
            now = r.CreatedAt
        }
        r.CompletedAt = &now
    }
    // Keep the token only in memory for the one post-completion delivery.
    bearer := r.Request.WebhookBearer
    r.Request.WebhookBearer = ""
    saveErr := save(dir, r)
    lock.Close()
    if saveErr != nil {
        return saveErr
    }

    if r.Request.QueueRequestID != "" {
        if terminal(r.Status) {
            releaseQueueSlotBestEffort(r.Request.RunID, "")
        } else {
            wakeCoordinatorIfPresent()
        }
    }

    shouldShutdown := r.Request.AutoStop && wire.AutoStopEligible(r.Status, r.Reason)
    if r.Request.WebhookURL != "" {
        sendRunWebhook(dir, r, bearer, shouldShutdown)
    }
    if shouldShutdown {
        activity.Close()
        activity = nil
        runAutoStop(dir, time.Duration(r.Request.AutoStopDelayMillis)*time.Millisecond, triggerRemoteShutdown)
    }
    return logErr
}

var autoStopDelay = 15 * time.Second

const autoStopCanceledFile = "autostop.canceled"

func cancelAutoStop(dir string) error {
    r, err := read(dir)
    if err != nil {
        return err
    }
    if !r.Request.AutoStop || !wire.AutoStopEligible(r.Status, r.Reason) {
        return errors.New("BAD_REQUEST")
    }
    lock, err := lockRun(dir)
    if err != nil {
        return err
    }
    defer lock.Close()
    f, err := os.OpenFile(filepath.Join(dir, autoStopCanceledFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY|unix.O_NOFOLLOW, 0600)
    if errors.Is(err, os.ErrExist) {
        return nil
    }
    if err != nil {
        return errors.New("WRITE_FAILED")
    }
    return f.Close()
}

func autoStopCanceled(dir string) bool {
    _, err := os.Lstat(filepath.Join(dir, autoStopCanceledFile))
    return !errors.Is(err, os.ErrNotExist)
}

func runAutoStop(dir string, delay time.Duration, shutdown func()) {
    if !waitBeforeAutoStop(dir, delay) {
        return
    }
    lock, err := lockMachineActivity(true)
    if err != nil {
        return
    }
    defer lock.Close()
    ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
    defer cancel()
    if queueIdleForAutoStop(ctx) && !autoStopCanceled(dir) {
        shutdown()
    }
}

// waitBeforeAutoStop gives an active observer/puller a short window to notice
// completion and then waits for any active output pull (shared flock on dir) to drain.
func waitBeforeAutoStop(dir string, delayOverride time.Duration) bool {
    delay := autoStopDelay
    if delayOverride > 0 {
        delay = delayOverride
    }
    if delay > 0 {
        time.Sleep(delay)
    }
    deadline := time.Now().Add(30 * time.Minute)
    for !autoStopCanceled(dir) {
        lock, err := lockData(dir, true)
        if err == nil {
            lock.Close()
            return true
        }
        if err.Error() != "CLEAN_BUSY" || !time.Now().Before(deadline) {
            return false
        }
        time.Sleep(250 * time.Millisecond)
    }
    return false
}

func executeRun(dir string, r *wire.RunRecord, logWriter *cappedLogWriter, sigCh <-chan os.Signal) error {
    lock, err := lockRun(dir)
    if err != nil {
        return err
    }
    request, err := readStop(dir)
    if err != nil {
        lock.Close()
        r.Status = "unknown"
        r.Reason = "STOP_REQUEST_INVALID"
        return nil
    }
    if request != nil {
        lock.Close()
        r.Status = "stopped"
        r.Reason = "STOP_BEFORE_START"
        r.ExitCode = nil
        r.Signal = ""
        r.ChildPID = 0
        r.StopGraceMillis = &request.GraceMillis
        return nil
    }
    cmd, pipeReader, pipeWriter, err := startCommand(dir, r, logWriter)
    lock.Close()
    if err != nil || cmd == nil {
        return err
    }
    copyDone := make(chan struct{})
    go func() {
        defer close(copyDone)
        if _, err := io.Copy(logWriter, pipeReader); err != nil {
            // A failed log sink must not break the workload's stdout/stderr.
            _, _ = io.Copy(io.Discard, pipeReader)
        }
        _ = pipeReader.Close()
    }()
    _ = pipeWriter.Close()
    waitErr := waitCommand(dir, r, cmd, sigCh)
    drainTimer := time.NewTimer(500 * time.Millisecond)
    defer drainTimer.Stop()
    select {
    case <-copyDone:
    case <-drainTimer.C:
        _ = pipeReader.Close()
    }
    return waitErr
}

func startCommand(dir string, r *wire.RunRecord, logWriter *cappedLogWriter) (*exec.Cmd, *os.File, *os.File, error) {
    r.Phase = "command"
    r.ExitCode = nil
    r.Signal = ""
    r.ChildPID = 0
    r.Status = "running"
    if err := save(dir, r); err != nil {
        return nil, nil, nil, err
    }
    work := filepath.Join(dir, "work")
    cmd, err := buildCommand(r.Request.Root, work, r.Request)
    if err != nil {
        fmt.Fprintf(logWriter, "%s: %v\n", r.Request.Args[0], err)
        r.Status = "failed"
        r.Reason = "EXEC_FAILED"
        return nil, nil, nil, nil
    }
    pr, pw, err := os.Pipe()
    if err != nil {
        return nil, nil, nil, err
    }
    cmd.Stdout = pw
    cmd.Stderr = pw
    cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
    if err := cmd.Start(); err != nil {
        pr.Close()
        pw.Close()
        // The resolved executable may contain a private PATH override.
        var pathErr *os.PathError
        if errors.As(err, &pathErr) {
            err = pathErr.Err
        }
        fmt.Fprintf(logWriter, "%s: %v\n", r.Request.Args[0], err)
        r.Status = "failed"
        r.Reason = "EXEC_FAILED"
        return nil, nil, nil, nil
    }
    r.ChildPID = cmd.Process.Pid
    if err := save(dir, r); err != nil {
        _ = unix.Kill(-r.ChildPID, unix.SIGKILL)
        _ = cmd.Wait()
        pr.Close()
        pw.Close()
        return nil, nil, nil, err
    }
    return cmd, pr, pw, nil
}

func waitCommand(dir string, r *wire.RunRecord, command *exec.Cmd, sigCh <-chan os.Signal) error {
    done := make(chan error, 1)
    go func() {
        var info unix.Siginfo
        for {
            err := unix.Waitid(unix.P_PID, command.Process.Pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
            if !errors.Is(err, unix.EINTR) {
                done <- err
                return
            }
        }
    }()

    var maxRuntimeCh <-chan time.Time
    if r.Request.MaxRuntimeMillis > 0 {
        maxRuntimeTimer := time.NewTimer(time.Duration(r.Request.MaxRuntimeMillis) * time.Millisecond)
        defer maxRuntimeTimer.Stop()
        maxRuntimeCh = maxRuntimeTimer.C
    }

    stopped := false
    terminatedByHost := false
    killed := false
    var killTimer *time.Timer
    var killCh <-chan time.Time
    var graceDeadline time.Time

    initiateStop := func(grace time.Duration, hostSignal bool) {
        if stopped {
            return
        }
        stopped = true
        terminatedByHost = hostSignal
        ms := grace.Milliseconds()
        r.StopGraceMillis = &ms
        graceDeadline = time.Now().Add(grace)
        _ = unix.Kill(-r.ChildPID, unix.SIGTERM)
        if grace <= 0 {
            _ = unix.Kill(-r.ChildPID, unix.SIGKILL)
            killed = true
            return
        }
        killTimer = time.NewTimer(grace)
        killCh = killTimer.C
    }

    checkSQLiteStop := func() {
        if stopped {
            return
        }
        request, err := readStop(dir)
        if err != nil || request == nil {
            return
        }
        initiateStop(time.Duration(request.GraceMillis)*time.Millisecond, false)
    }

    handleSignal := func(sig os.Signal) {
        if sig == syscall.SIGUSR1 {
            checkSQLiteStop()
        } else {
            initiateStop(5*time.Second, true)
        }
    }

    stopForRuntime := func() {
        // Honor a previously accepted stop even if SIGUSR1 is still pending.
        checkSQLiteStop()
        if !stopped {
            initiateStop(wire.DefaultStopGrace, false)
            r.Reason = "MAX_RUNTIME_EXCEEDED"
        }
    }

    // Check once immediately in case stop raced before signal registration.
    checkSQLiteStop()

    defer func() {
        if killTimer != nil {
            killTimer.Stop()
        }
    }()

    for {
        select {
        case err := <-done:
            if err != nil {
                // No verified PID anchor: do not signal the group after reaping.
                _ = command.Wait()
                r.Status = "unknown"
                r.Reason = "WAIT_FAILED"
                return nil
            }
            goto exited
        case sig := <-sigCh:
            handleSignal(sig)
        case <-killCh:
            killCh = nil
            if !killed {
                _ = unix.Kill(-r.ChildPID, unix.SIGKILL)
                killed = true
            }
        case <-maxRuntimeCh:
            stopForRuntime()
        }
    }

exited:
    // The unreaped leader anchors the group ID. Kill(-pgid, 0) would still
    // see that zombie, so count live descendants before reaping the leader.
    unconfirmed := groupHasOtherMembers(r.ChildPID)
    if unconfirmed {
        if graceDeadline.IsZero() {
            _ = unix.Kill(-r.ChildPID, unix.SIGTERM)
            graceDeadline = time.Now().Add(wire.DefaultStopGrace)
        }
        for unconfirmed && time.Now().Before(graceDeadline) {
            select {
            case sig := <-sigCh:
                handleSignal(sig)
            case <-maxRuntimeCh:
                stopForRuntime()
            case <-time.After(min(50*time.Millisecond, time.Until(graceDeadline))):
                unconfirmed = groupHasOtherMembers(r.ChildPID)
            }
        }
        if unconfirmed && !killed {
            _ = unix.Kill(-r.ChildPID, unix.SIGKILL)
        }
        killEnd := time.Now().Add(5 * time.Second)
        for unconfirmed && time.Now().Before(killEnd) {
            time.Sleep(50 * time.Millisecond)
            unconfirmed = groupHasOtherMembers(r.ChildPID)
        }
    }
    _ = command.Wait()

    if command.ProcessState == nil {
        r.Status = "unknown"
        r.Reason = "WAIT_FAILED"
        return nil
    }
    wait := command.ProcessState.Sys().(syscall.WaitStatus)
    r.Status = "failed"
    if wait.Exited() {
        code := wait.ExitStatus()
        r.ExitCode = &code
        if code == 0 {
            r.Status = "succeeded"
        }
    }
    if wait.Signaled() {
        r.Signal = wait.Signal().String()
    }
    if stopped {
        r.Status = "stopped"
        if terminatedByHost && r.Reason == "" {
            r.Reason = "SUPERVISOR_TERMINATED"
        }
    }
    if unconfirmed {
        r.Status = "unknown"
        r.Reason = "GROUP_TERMINATION_UNCONFIRMED"
    }
    return nil
}

// groupHasOtherMembers is only used during teardown, with pgid still anchored.
func groupHasOtherMembers(pgid int) bool {
    found, err := scanGroup(pgid, pgid, nil)
    return found || err != nil
}

func scanGroup(pgid, skipPID int, match func(processInfo) bool) (bool, error) {
    entries, err := os.ReadDir("/proc")
    if err != nil {
        return false, err
    }
    for _, entry := range entries {
        if !entry.IsDir() {
            continue
        }
        pid, err := strconv.Atoi(entry.Name())
        if err != nil || pid == skipPID {
            continue
        }
        if p, err := process(pid); err == nil && p.group == pgid && p.live() && (match == nil || match(p)) {
            return true, nil
        }
    }
    return false, nil
}

// groupAlive resolves the usual live-leader or missing-group cases without a
// scan. A zombie can still make kill(-pgid, 0) succeed; it cannot use a GPU.
func groupAlive(pgid int) bool {
    if pgid <= 1 {
        return false
    }
    if err := unix.Kill(-pgid, 0); err != nil {
        return !errors.Is(err, unix.ESRCH)
    }
    if p, err := process(pgid); err == nil && p.group == pgid && p.live() {
        return true
    }
    found, err := scanGroup(pgid, 0, nil)
    return found || err != nil
}

func sendRunWebhook(dir string, r *wire.RunRecord, bearer string, autoStopped bool) {
    ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancel()
    tail := ""
    if r.Status == "failed" || r.Status == "lost" {
        tail = readFailureTail(dir)
    }
    cfg := webhook.Config{
        URL:               r.Request.WebhookURL,
        BearerToken:       bearer,
        AllowInsecureHTTP: r.Request.WebhookAllowInsecureHTTP,
    }
    _ = webhook.Send(ctx, nil, cfg, webhook.Payload{
        Event:       "run.completed",
        RunID:       r.Request.RunID,
        JobKey:      r.Request.JobKey,
        Name:        r.Request.Name,
        Target:      r.Request.Target,
        Status:      r.Status,
        ExitCode:    r.ExitCode,
        Reason:      r.Reason,
        LogTail:     tail,
        AutoStopped: autoStopped,
        OccurredAt:  time.Now().UTC(),
    })
}

func runShutdownCandidate(candidate []string) error {
    err := exec.Command(candidate[0], candidate[1:]...).Run()
    if errors.Is(err, syscall.ENOEXEC) {
        return exec.Command("/bin/sh", candidate...).Run()
    }
    return err
}

func triggerRemoteShutdown() {
    for _, candidate := range [][]string{
        {"/usr/bin/shutdown", "-h", "now"},
        {"/sbin/shutdown", "-h", "now"},
        {"/usr/sbin/shutdown", "-h", "now"},
        {"/sbin/poweroff"},
        {"/usr/sbin/poweroff"},
    } {
        if _, err := os.Stat(candidate[0]); err == nil {
            if runShutdownCandidate(candidate) == nil {
                return
            }
        }
    }
    if found, err := exec.LookPath("shutdown"); err == nil {
        _ = runShutdownCandidate([]string{found, "-h", "now"})
    }
}
