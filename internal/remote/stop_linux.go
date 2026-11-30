package remote

import (
    "errors"
    "os"
    "path/filepath"
    "time"

    remotestate "github.com/elebirds/loaf/internal/state/remote"
    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

type stopRequest struct {
    FormatVersion int   `json:"format_version"`
    GraceMillis   int64 `json:"grace_millis"`
}

// lockRun serializes stop acceptance, phase admission, and final publication.
// It is separate from owner.lock, which the supervisor holds for its lifetime.
func lockRun(dir string) (*os.File, error) {
    f, err := os.OpenFile(filepath.Join(dir, "control.lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
    if err != nil {
        if errors.Is(err, os.ErrNotExist) {
            return nil, errors.New("RUN_NOT_FOUND")
        }
        return nil, errors.New("WRITE_FAILED")
    }
    info, err := f.Stat()
    if err != nil || !info.Mode().IsRegular() {
        f.Close()
        return nil, errors.New("BAD_FORMAT")
    }
    for {
        err = unix.Flock(int(f.Fd()), unix.LOCK_EX)
        if !errors.Is(err, unix.EINTR) {
            break
        }
    }
    if err != nil {
        f.Close()
        return nil, errors.New("WRITE_FAILED")
    }
    return f, nil
}

func readStop(dir string) (*stopRequest, error) {
    state, err := remotestate.Open(filepath.Dir(filepath.Dir(dir)), false)
    if err != nil {
        return nil, err
    }
    defer state.Close()
    grace, err := state.Stop(filepath.Base(dir))
    if err != nil || grace == nil {
        return nil, err
    }
    return &stopRequest{wire.FormatVersion, *grace}, nil
}

func stop(req wire.Request, dir string) (*wire.RunRecord, error) {
    grace := wire.DefaultStopGrace
    if req.GraceMillis != nil {
        if *req.GraceMillis < 0 || *req.GraceMillis > wire.MaxStopGrace.Milliseconds() {
            return nil, errors.New("BAD_REQUEST")
        }
        grace = time.Duration(*req.GraceMillis) * time.Millisecond
    }
    if _, err := read(dir); err != nil {
        return nil, err
    }
    lock, err := lockRun(dir)
    if err != nil {
        return nil, err
    }
    defer lock.Close()
    r, err := read(dir)
    if err != nil {
        return r, err
    }
    r, loss := checkLiveStatus(dir, r, false)
    if loss != "" {
        markRunLost(dir, r, loss, true)
    }
    if terminal(r.Status) {
        return r, nil
    }
    orphan := r.Status == "unknown" && r.Reason == "SUPERVISOR_LOST_CHILD_ALIVE"
    beforeStart := r.SupervisorPID == 0 && r.ChildPID == 0 && (r.Phase == "starting" || r.Phase == "prepared")
    if !orphan && !beforeStart && (r.Status == "unknown" || r.SupervisorPID == 0) {
        return r, errors.New("STOP_UNCONFIRMED")
    }
    if orphan {
        boot, err := readBootID()
        if err != nil || boot == "" || boot != r.BootID || supervisorProcessAlive(r) {
            return r, errors.New("STOP_UNCONFIRMED")
        }
        owner, err := cleanupLock(filepath.Join(dir, "owner.lock"), true)
        if err != nil {
            return r, errors.New("STOP_UNCONFIRMED")
        }
        defer owner.Close()
        if groupAlive(r.ChildPID) && !orphanGroupOwned(r) {
            return r, errors.New("STOP_UNCONFIRMED")
        }
    }
    existing, err := readStop(dir)
    if err != nil {
        return r, err
    }
    if existing == nil {
        existing = &stopRequest{wire.FormatVersion, grace.Milliseconds()}
        state, err := remotestate.Open(filepath.Dir(filepath.Dir(dir)), true)
        if err != nil {
            return r, err
        }
        err = state.AcceptStop(req.RunID, existing.GraceMillis)
        state.Close()
        if err != nil {
            return r, err
        }
    }
    r.StopGraceMillis = &existing.GraceMillis
    if orphan {
        return stopOrphanGroup(dir, r, time.Duration(existing.GraceMillis)*time.Millisecond)
    }
    // An unowned starting Run sees the persisted policy before starting a child.
    // A live supervisor is woken immediately instead of waiting for a poll tick.
    if r.SupervisorPID > 0 {
        _ = unix.Kill(r.SupervisorPID, unix.SIGUSR1)
    }
    return r, nil
}

// The detached Supervisor starts a session and puts its workload in a separate
// group within that session. Check session and UID, not just a reusable PGID.
func orphanGroupOwned(r *wire.RunRecord) bool {
    if leader, err := process(r.SupervisorPID); err == nil && leader.start != r.SupervisorStart {
        return false
    }
    matches := func(p processInfo) bool { return p.session == r.SupervisorPID && p.uid == uint32(os.Geteuid()) }
    if leader, err := process(r.ChildPID); err == nil && leader.live() && leader.group == r.ChildPID {
        return matches(leader)
    }
    found, err := scanGroup(r.ChildPID, 0, matches)
    return err == nil && found
}

func stopOrphanGroup(dir string, r *wire.RunRecord, grace time.Duration) (*wire.RunRecord, error) {
    signalGroup := func(sig unix.Signal) bool {
        if !groupAlive(r.ChildPID) {
            return true
        }
        if !orphanGroupOwned(r) {
            return false
        }
        err := unix.Kill(-r.ChildPID, sig)
        return err == nil || errors.Is(err, unix.ESRCH)
    }
    if !signalGroup(unix.SIGTERM) {
        return r, errors.New("STOP_UNCONFIRMED")
    }
    if !waitGroupExit(r.ChildPID, grace) && (!signalGroup(unix.SIGKILL) || !waitGroupExit(r.ChildPID, 5*time.Second)) {
        return r, errors.New("STOP_UNCONFIRMED")
    }
    stopped := *r
    now := time.Now().UTC()
    if now.Before(r.CreatedAt) {
        now = r.CreatedAt
    }
    stopped.Status, stopped.Reason = "stopped", "USER_STOPPED"
    stopped.ExitCode, stopped.Signal, stopped.CompletedAt = nil, "", &now
    stopped.Request.WebhookBearer = ""
    if err := save(dir, &stopped); err != nil {
        return r, err
    }
    if r.Request.QueueRequestID != "" {
        releaseQueueSlotBestEffort(r.Request.RunID, stopped.Reason)
    }
    return &stopped, nil
}

func waitGroupExit(pgid int, budget time.Duration) bool {
    deadline := time.Now().Add(budget)
    for groupAlive(pgid) {
        remaining := time.Until(deadline)
        if remaining <= 0 {
            return false
        }
        time.Sleep(min(50*time.Millisecond, remaining))
    }
    return true
}
