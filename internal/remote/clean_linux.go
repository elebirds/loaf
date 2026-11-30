package remote

import (
    "context"
    "errors"
    "os"
    "path/filepath"
    "time"

    remotestate "github.com/elebirds/loaf/internal/state/remote"
    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

func cleanupReceipt(req wire.Request, dir string) (*wire.CleanupReceipt, error) {
    state, err := remotestate.Open(req.Root, false)
    if err != nil {
        return nil, err
    }
    defer state.Close()
    receipt, err := state.Cleanup(req.RunID)
    if err != nil || receipt == nil {
        return receipt, err
    }
    if receipt.Root != req.Root || receipt.ProjectID != req.ProjectID || receipt.RunID != filepath.Base(dir) {
        return nil, errors.New("BAD_FORMAT")
    }
    return receipt, nil
}

func saveCleanup(root string, receipt *wire.CleanupReceipt) error {
    state, err := remotestate.Open(root, true)
    if err != nil {
        return err
    }
    defer state.Close()
    return state.SaveCleanup(receipt)
}

// lockData protects the availability of a run directory, independently of its
// execution/control locks. Output senders share it; cleanup takes it exclusively.
func lockData(dir string, exclusive bool) (*activityLock, error) {
    file, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
    if err != nil {
        if errors.Is(err, os.ErrNotExist) {
            return nil, errors.New("RUN_NOT_FOUND")
        }
        return nil, errors.New("UNSAFE_PATH")
    }
    mode := unix.LOCK_SH
    if exclusive {
        mode = unix.LOCK_EX
    }
    if err := unix.Flock(int(file.Fd()), mode|unix.LOCK_NB); err != nil {
        file.Close()
        if errors.Is(err, unix.EWOULDBLOCK) {
            return nil, errors.New("CLEAN_BUSY")
        }
        return nil, errors.New("CLEAN_UNSAFE")
    }
    activity, err := lockMachineActivity(false)
    if err != nil {
        file.Close()
        if errors.Is(err, unix.EWOULDBLOCK) {
            return nil, errors.New("CLEAN_BUSY")
        }
        return nil, errors.New("CLEAN_UNSAFE")
    }
    return &activityLock{File: file, machine: activity}, nil
}

func cleanupLock(name string, create bool) (*os.File, error) {
    flags := os.O_RDWR | unix.O_NOFOLLOW | unix.O_NONBLOCK
    if create {
        flags |= os.O_CREATE
    }
    file, err := os.OpenFile(name, flags, 0600)
    if !create && errors.Is(err, os.ErrNotExist) {
        return nil, nil
    }
    if err != nil {
        return nil, errors.New("CLEAN_UNSAFE")
    }
    var stat unix.Stat_t
    if unix.Fstat(int(file.Fd()), &stat) != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Uid != uint32(os.Geteuid()) {
        file.Close()
        return nil, errors.New("CLEAN_UNSAFE")
    }
    if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
        file.Close()
        if errors.Is(err, unix.EWOULDBLOCK) {
            return nil, errors.New("CLEAN_BUSY")
        }
        return nil, errors.New("CLEAN_UNSAFE")
    }
    return file, nil
}

func closeLock(lock *os.File) {
    if lock != nil {
        lock.Close()
    }
}

// Clean removes one explicitly identified run payload, handling terminal runs,
// unstarted preparations (via durable no-start fence), and explicit --force.
func Clean(ctx context.Context, req wire.Request, dryRun bool) (*wire.CleanupReceipt, error) {
    if req.FormatVersion != wire.FormatVersion {
        return nil, errors.New("BAD_FORMAT")
    }
    if !wire.CompatibleVersion(wire.Version, req.Version) {
        return nil, errors.New("VERSION_MISMATCH")
    }
    root, err := resolveSafeRoot(req.Root)
    if err != nil {
        return nil, err
    }
    req.Root = root
    var projectLock *activityLock
    acquireProjectLock := func() error {
        if dryRun || projectLock != nil {
            return nil
        }
        lock, err := lockProject(root)
        if err != nil {
            if err.Error() == "PROJECT_BUSY" {
                return errors.New("CLEAN_BUSY")
            }
            return errors.New("CLEAN_UNSAFE")
        }
        projectLock = lock
        return nil
    }
    defer func() {
        if projectLock != nil {
            projectLock.Close()
        }
    }()

    // If project hasn't even been initialized remotely yet, an unstarted preparation
    // cannot have launched; dryRun succeeds and execute initializes under the project lock.
    if _, err := os.Lstat(remotestate.Path(root)); errors.Is(err, os.ErrNotExist) {
        if !identifier.MatchString(req.ProjectID) || !identifier.MatchString(req.RunID) {
            return nil, errors.New("UNSAFE_PATH")
        }
        if entries, readErr := os.ReadDir(root); readErr == nil && len(entries) > 0 {
            return nil, errors.New("PROJECT_UNOWNED")
        }
        if dryRun {
            now := time.Now().UTC()
            return &wire.CleanupReceipt{
                FormatVersion: 1,
                Version:       req.Version,
                Root:          root,
                ProjectID:     req.ProjectID,
                RunID:         req.RunID,
                NoStartAt:     &now,
                Forced:        req.Force,
            }, nil
        }
        if _, err := initProject(root, req.ProjectID); err != nil {
            if err.Error() == "PROJECT_BUSY" {
                return nil, errors.New("CLEAN_BUSY")
            }
            return nil, err
        }
        if err := acquireProjectLock(); err != nil {
            return nil, err
        }
    }

    req.Action = "status"
    dir, err := runPath(req)
    if err != nil {
        if err.Error() == "RUN_NOT_FOUND" {
            if dryRun {
                return cleanNoStartFence(req, root, true)
            }
            if err := acquireProjectLock(); err != nil {
                return nil, err
            }
            dir, err = runPath(req)
            if err != nil {
                if err.Error() == "RUN_NOT_FOUND" {
                    // Project exists, runs/ doesn't exist yet -> durable no-start fence.
                    return cleanNoStartFence(req, root, false)
                }
                return nil, err
            }
        } else {
            return nil, err
        }
    }
    for _, name := range []string{filepath.Dir(dir), remotestate.Path(root)} {
        var stat unix.Stat_t
        if unix.Lstat(name, &stat) != nil || stat.Uid != uint32(os.Geteuid()) {
            return nil, errors.New("CLEAN_UNSAFE")
        }
    }
    receipt, err := cleanupReceipt(req, dir)
    if err != nil {
        return nil, err
    }
    // Validate any existing record format/version before creating claim or lock metadata.
    if receipt == nil {
        if record, readErr := read(dir); readErr != nil {
            if readErr.Error() != "RUN_NOT_FOUND" {
                return nil, readErr
            }
        } else if record.Request.FormatVersion != wire.FormatVersion || record.Request.Root != root || record.Request.RunID != req.RunID || record.Request.ProjectID != req.ProjectID {
            return nil, errors.New("BAD_FORMAT")
        }
    }
    if err := acquireProjectLock(); err != nil {
        return nil, err
    }
    claim, err := cleanupLock(filepath.Join(filepath.Dir(dir), "."+req.RunID+".claim"), !dryRun)
    if err != nil {
        return receipt, err
    }
    defer closeLock(claim)

    receipt, err = cleanupReceipt(req, dir)
    if err != nil {
        return nil, err
    }
    dataLock, err := lockData(dir, true)
    if err != nil {
        if err.Error() != "RUN_NOT_FOUND" {
            return receipt, err
        }
        if receipt != nil {
            if receipt.CleanedAt != nil || dryRun {
                return receipt, nil
            }
            releaseQueueSlotBestEffort(req.RunID, "RUN_CLEANED")
            now := time.Now().UTC()
            receipt.CleanedAt = &now
            return receipt, saveCleanup(root, receipt)
        }
        // Directory never created (e.g. failed before copyWork) -> durable no-start fence.
        return cleanNoStartFence(req, root, dryRun)
    }
    defer dataLock.Close()

    if receipt != nil && receipt.CleanedAt != nil {
        return receipt, errors.New("CLEAN_UNSAFE")
    }
    var stat unix.Stat_t
    if unix.Fstat(int(dataLock.Fd()), &stat) != nil || stat.Uid != uint32(os.Geteuid()) {
        return receipt, errors.New("CLEAN_UNSAFE")
    }
    if receipt != nil && (receipt.Inode != stat.Ino || receipt.Device != uint64(stat.Dev)) {
        return receipt, errors.New("CLEAN_UNSAFE")
    }
    if receipt == nil {
        owner, err := cleanupLock(filepath.Join(dir, "owner.lock"), false)
        if err != nil {
            return nil, err
        }
        defer closeLock(owner)
        launchLock, err := cleanupLock(filepath.Join(dir, "launch.lock"), !dryRun)
        if err != nil {
            return nil, err
        }
        defer closeLock(launchLock)
        control, err := cleanupLock(filepath.Join(dir, "control.lock"), !dryRun)
        if err != nil {
            return nil, err
        }
        defer closeLock(control)

        record, err := read(dir)
        if err != nil {
            if !req.Force {
                return nil, err
            }
            now := time.Now().UTC()
            receipt = &wire.CleanupReceipt{
                FormatVersion: 1,
                Version:       req.Version,
                Root:          root,
                ProjectID:     req.ProjectID,
                RunID:         req.RunID,
                Forced:        true,
                Device:        uint64(stat.Dev),
                Inode:         stat.Ino,
                NoStartAt:     &now,
            }
        } else {
            if record.Request.FormatVersion != wire.FormatVersion || record.Request.Root != root || record.Request.RunID != req.RunID || record.Request.ProjectID != req.ProjectID {
                return nil, errors.New("BAD_FORMAT")
            }
            var dbStat unix.Stat_t
            if unix.Lstat(remotestate.Path(root), &dbStat) != nil || dbStat.Uid != uint32(os.Geteuid()) {
                return nil, errors.New("CLEAN_UNSAFE")
            }
            currentBoot, bootErr := readBootID()
            if bootErr != nil {
                return nil, errors.New("CLEAN_UNSAFE")
            }
            if !differentBoot(record, currentBoot) &&
                (supervisorProcessAlive(record) || record.ChildPID > 0 && groupAlive(record.ChildPID)) {
                return nil, errors.New("CLEAN_BUSY")
            }
            // Re-evaluate live boot_id/supervisor liveness before refusing cleanup.
            // Preview stays strictly read-only, and owner.lock is already held by Clean.
            record, loss := checkLiveStatus(dir, record, true)
            if loss != "" {
                markRunLost(dir, record, loss, !dryRun)
            }
            summary := wire.Summary(record)
            unstarted := (record.Phase == "copying" || record.Phase == "prepared") && record.SupervisorPID == 0 && record.ChildPID == 0
            if !summary.Valid() && !unstarted && !req.Force {
                return nil, errors.New("CLEAN_NOT_TERMINAL")
            }
            now := time.Now().UTC()
            receipt = &wire.CleanupReceipt{
                FormatVersion: 1,
                Version:       req.Version,
                Root:          root,
                ProjectID:     req.ProjectID,
                RunID:         req.RunID,
                Summary:       summary,
                Forced:        req.Force,
                Device:        uint64(stat.Dev),
                Inode:         stat.Ino,
            }
            if unstarted && !summary.Valid() {
                receipt.NoStartAt = &now
            }
        }
    }
    if dryRun || receipt.CleanedAt != nil {
        return receipt, nil
    }
    if ctx.Err() != nil {
        return receipt, errors.New("CLEAN_UNCONFIRMED")
    }
    if err := saveCleanup(root, receipt); err != nil {
        return receipt, err
    }
    dirRoot, err := os.OpenRoot(dir)
    if err != nil {
        return receipt, errors.New("CLEAN_UNCONFIRMED")
    }
    defer dirRoot.Close()
    if err := removeRunTree(ctx, dirRoot, "."); err != nil {
        return receipt, errors.New("CLEAN_UNCONFIRMED")
    }
    if err := os.Remove(dir); err != nil {
        return receipt, errors.New("CLEAN_UNCONFIRMED")
    }
    if parent, err := os.Open(filepath.Dir(dir)); err == nil {
        _ = parent.Sync()
        parent.Close()
    }
    releaseQueueSlotBestEffort(req.RunID, "RUN_CLEANED")
    now := time.Now().UTC()
    receipt.CleanedAt = &now
    return receipt, saveCleanup(root, receipt)
}

func cleanNoStartFence(req wire.Request, root string, dryRun bool) (*wire.CleanupReceipt, error) {
    state, err := remotestate.Open(root, false)
    if err != nil {
        return nil, err
    }
    existing, err := state.Cleanup(req.RunID)
    state.Close()
    if err != nil {
        return nil, err
    }
    if existing != nil {
        if !dryRun && existing.CleanedAt == nil {
            now := time.Now().UTC()
            existing.CleanedAt = &now
            if err := saveCleanup(root, existing); err != nil {
                return existing, err
            }
            releaseQueueSlotBestEffort(req.RunID, "RUN_CLEANED")
        }
        return existing, nil
    }
    now := time.Now().UTC()
    receipt := &wire.CleanupReceipt{
        FormatVersion: 1,
        Version:       req.Version,
        Root:          root,
        ProjectID:     req.ProjectID,
        RunID:         req.RunID,
        NoStartAt:     &now,
        Forced:        req.Force,
    }
    if dryRun {
        return receipt, nil
    }
    receipt.CleanedAt = &now
    if err := saveCleanup(root, receipt); err != nil {
        return receipt, err
    }
    releaseQueueSlotBestEffort(req.RunID, "RUN_CLEANED")
    return receipt, nil
}

func removeRunTree(ctx context.Context, root *os.Root, name string) error {
    if ctx.Err() != nil {
        return ctx.Err()
    }
    info, err := root.Lstat(name)
    if errors.Is(err, os.ErrNotExist) {
        return nil
    }
    if err != nil {
        return err
    }
    if info.IsDir() {
        file, err := root.OpenFile(name, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
        if err != nil {
            return err
        }
        entries, err := file.Readdirnames(-1)
        file.Close()
        if err != nil {
            return err
        }
        for _, entry := range entries {
            if err := removeRunTree(ctx, root, filepath.Join(name, entry)); err != nil {
                return err
            }
        }
    }
    if name == "." {
        return nil
    }
    if ctx.Err() != nil {
        return ctx.Err()
    }
    return root.Remove(name)
}

func preparationAvailability(req wire.Request) error {
    state, err := remotestate.Open(req.Root, false)
    if err != nil {
        if errors.Is(err, os.ErrNotExist) {
            return nil
        }
        return err
    }
    receipt, err := state.Cleanup(req.RunID)
    state.Close()
    if err != nil {
        return err
    }
    if receipt != nil {
        if receipt.CleanedAt != nil {
            return errors.New("RUN_CLEANED")
        }
        return errors.New("CLEAN_UNCONFIRMED")
    }
    return nil
}

func cleanedAvailability(req wire.Request, dir string) error {
    return preparationAvailability(req)
}
