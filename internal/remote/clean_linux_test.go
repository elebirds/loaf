package remote

import (
    "context"
    "encoding/json"
    "errors"
    "os"
    "os/exec"
    "path/filepath"
    "reflect"
    "strings"
    "syscall"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/wire"
)

func cleanFixture(t *testing.T) (wire.Request, string) {
    t.Helper()
    req, work := outputFixture(t)
    record, err := read(filepath.Dir(work))
    if err != nil {
        t.Fatal(err)
    }
    record.Status, record.Phase = "failed", "command"
    record.CreatedAt = time.Now().UTC().Add(-time.Minute)
    completed := time.Now().UTC()
    record.CompletedAt, record.ExitCode = &completed, new(7)
    if err := seedRecord(filepath.Dir(work), record); err != nil {
        t.Fatal(err)
    }
    return req, filepath.Dir(work)
}

func treeContents(t *testing.T, root string) map[string]string {
    t.Helper()
    result := map[string]string{}
    err := filepath.WalkDir(root, func(name string, entry os.DirEntry, err error) error {
        if err != nil {
            return err
        }
        rel, _ := filepath.Rel(root, name)
        // SQLite reader slots are volatile shared memory, not control state.
        if strings.HasSuffix(name, "state.sqlite3-shm") {
            return nil
        }
        if entry.Type().IsRegular() {
            data, err := os.ReadFile(name)
            if err != nil {
                return err
            }
            result[rel] = string(data)
        } else if entry.Type()&os.ModeSymlink != 0 {
            result[rel], err = os.Readlink(name)
            return err
        } else {
            result[rel] = entry.Type().String()
        }
        return nil
    })
    if err != nil {
        t.Fatal(err)
    }
    return result
}

func TestCleanRemovesPayloadAndRetainsIDReceipt(t *testing.T) {
    req, dir := cleanFixture(t)
    writeSource(t, wire.ProjectStateDir(req.Root), "cache/source", "cache")
    writeSource(t, wire.ProjectStateDir(req.Root), "runs/other/work/sentinel", "other")
    outside := t.TempDir()
    writeSource(t, outside, "sentinel", "outside")
    if err := os.Symlink(outside, filepath.Join(dir, "work/escape")); err != nil {
        t.Fatal(err)
    }
    receipt, err := Clean(context.Background(), req)
    if err != nil || receipt.CleanedAt == nil || *receipt.Summary.ExitCode != 7 {
        t.Fatal(receipt, err)
    }
    for _, name := range []string{"work", "output.log"} {
        if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
            t.Fatal("retained payload", name, err)
        }
    }
    for _, name := range []string{filepath.Join(wire.ProjectStateDir(req.Root), "cache/source"), filepath.Join(wire.ProjectStateDir(req.Root), "runs/other/work/sentinel"), filepath.Join(outside, "sentinel")} {
        if _, err := os.Stat(name); err != nil {
            t.Fatal("deleted outside scope", name, err)
        }
    }
    if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("retained cleaned run directory", err)
    }
    bytes, _ := json.Marshal(receipt)
    if strings.Contains(string(bytes), "SECRET") || strings.Contains(string(bytes), "must-not-leak") {
        t.Fatal(string(bytes))
    }
    again, err := Clean(context.Background(), req)
    if err != nil || !again.CleanedAt.Equal(*receipt.CleanedAt) {
        t.Fatal(again, err)
    }
    req.Args = []string{"/bin/sh", "-c", "touch should-not-run"}
    req.Action = "launch"
    _, err = Handle(req)
    expectCode(t, err, "RUN_CLEANED")
    req.Action = "start"
    _, err = Handle(req)
    expectCode(t, err, "BAD_ACTION")
    _, err = Outputs(context.Background(), req)
    expectCode(t, err, "RUN_CLEANED")
}

func TestCleanRefusesUnknownFormatsActiveAndHeldLifetimes(t *testing.T) {
    for _, outcome := range []string{"running", "starting", "unknown"} {
        t.Run(outcome, func(t *testing.T) {
            req, dir := cleanFixture(t)
            r, _ := read(dir)
            r.Status = outcome
            seedRecord(dir, r)
            _, err := Clean(context.Background(), req)
            expectCode(t, err, "CLEAN_NOT_TERMINAL")
            if _, err := os.Stat(filepath.Join(dir, "work")); err != nil {
                t.Fatal(err)
            }
        })
    }
    req, dir := cleanFixture(t)
    owner, err := cleanupLock(filepath.Join(dir, "owner.lock"), true)
    if err != nil {
        t.Fatal(err)
    }
    _, err = Clean(context.Background(), req)
    expectCode(t, err, "CLEAN_BUSY")
    owner.Close()
    mismatch, _ := json.Marshal(wire.RunRecord{FormatVersion: 1, Request: wire.Request{FormatVersion: 1, Version: wire.Version, ProjectID: "other"}})
    for _, text := range []string{`{"format_version":99}`, string(mismatch)} {
        req, _ := cleanFixture(t)
        testUnknownRecord(t, req.Root, req.RunID, text)
        before := treeContents(t, wire.ProjectStateDir(req.Root))
        _, err := Clean(context.Background(), req)
        expectCode(t, err, "BAD_FORMAT")
        if !reflect.DeepEqual(before, treeContents(t, wire.ProjectStateDir(req.Root))) {
            t.Fatal("changed unknown record or created metadata")
        }
    }
}

func TestCleanRefusesConcurrentDataTransferAndUnsafeRunLinks(t *testing.T) {
    req, dir := cleanFixture(t)
    transfer, err := lockData(dir, false)
    if err != nil {
        t.Fatal(err)
    }
    _, err = Clean(context.Background(), req)
    expectCode(t, err, "CLEAN_BUSY")
    if _, err := Outputs(context.Background(), req); err != nil {
        t.Fatal("shared transfer lock should allow inspection", err)
    }
    transfer.Close()
    moved := dir + "-outside"
    if err := os.Rename(dir, moved); err != nil {
        t.Fatal(err)
    }
    if err := os.Symlink(moved, dir); err != nil {
        t.Fatal(err)
    }
    _, err = Clean(context.Background(), req)
    expectCode(t, err, "UNSAFE_PATH")
    if _, err := os.Stat(filepath.Join(moved, "work")); err != nil {
        t.Fatal(err)
    }
}

type cancelOnCheck struct {
    context.Context
    cancel context.CancelFunc
    checks int
}

func (c *cancelOnCheck) Err() error {
    c.checks++
    if c.checks == 12 {
        c.cancel()
    }
    return c.Context.Err()
}

func TestCleanCancellationLeavesRetryableReceiptAndProtectedID(t *testing.T) {
    req, dir := cleanFixture(t)
    for n := 0; n < 60; n++ {
        writeSource(t, dir, filepath.Join("work/bulk", time.Unix(int64(n), 0).Format("150405")), "payload")
    }
    parent, cancel := context.WithCancel(context.Background())
    defer cancel()
    ctx := &cancelOnCheck{Context: parent, cancel: cancel}
    receipt, err := Clean(ctx, req)
    expectCode(t, err, "CLEAN_UNCONFIRMED")
    if receipt == nil || receipt.CleanedAt != nil {
        t.Fatal(receipt)
    }
    saved, err := cleanupReceipt(req, dir)
    if err != nil || saved == nil || saved.CleanedAt != nil {
        t.Fatal(saved, err)
    }
    req.Args, req.Action = []string{"/bin/true"}, "launch"
    _, err = Handle(req)
    expectCode(t, err, "CLEAN_UNCONFIRMED")
    complete, err := Clean(context.Background(), req)
    if err != nil || complete.CleanedAt == nil {
        t.Fatal(complete, err)
    }
    if _, err := os.Stat(filepath.Join(dir, "work")); !errors.Is(err, os.ErrNotExist) {
        t.Fatal(err)
    }
}

func TestCleanReceiptFormatAndReplacedDirectoryStayUntouched(t *testing.T) {
    req, dir := cleanFixture(t)
    testSQL(t, req.Root, "UPDATE runs SET cleanup_root=?, cleanup_project_id=?, cleanup_summary='invalid summary', cleanup_device='1', cleanup_inode='1' WHERE run_id=?", req.Root, req.ProjectID, req.RunID)
    _, err := Clean(context.Background(), req)
    expectCode(t, err, "BAD_FORMAT")
    testSQL(t, req.Root, "UPDATE runs SET cleanup_summary='{}' WHERE run_id=?", req.RunID)
    _, err = Clean(context.Background(), req)
    expectCode(t, err, "BAD_FORMAT")
    testSQL(t, req.Root, "UPDATE runs SET no_start_at=?, cleanup_inode='0' WHERE run_id=?", time.Now().UTC().Format(time.RFC3339Nano), req.RunID)
    _, err = Clean(context.Background(), req)
    expectCode(t, err, "CLEAN_UNSAFE")
    if _, err := os.Stat(filepath.Join(dir, "work")); err != nil {
        t.Fatal(err)
    }
}

func TestCurrentVersionGateRejectsMismatchedRecordsWithoutMutation(t *testing.T) {
    req, dir := cleanFixture(t)
    record, err := read(dir)
    if err != nil {
        t.Fatal(err)
    }
    record.Request.Version = "different-version"
    if err := seedRecord(dir, record); err != nil {
        t.Fatal(err)
    }
    before := treeContents(t, wire.ProjectStateDir(req.Root))
    for _, action := range []string{"status", "stop", "launch"} {
        req.Action = action
        req.Args = []string{"/bin/true"}
        _, err := Handle(req)
        expectCode(t, err, "VERSION_MISMATCH")
        if !reflect.DeepEqual(before, treeContents(t, wire.ProjectStateDir(req.Root))) {
            t.Fatal("mutated mismatched task", action)
        }
    }
    _, err = Clean(context.Background(), req)
    expectCode(t, err, "VERSION_MISMATCH")
    if !reflect.DeepEqual(before, treeContents(t, wire.ProjectStateDir(req.Root))) {
        t.Fatal("cleanup mutated mismatched task")
    }
}

func TestCleanUnstartedFenceAndBootIDPIDReuseSafety(t *testing.T) {
    ctx := context.Background()

    t.Run("unstarted_prepared_writes_no_start_fence", func(t *testing.T) {
        root := managedRoot(t)
        writeSource(t, wire.ProjectStateDir(root), "cache/train.py", "print(1)")
        req := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Action: "launch", Root: root, ProjectID: "project", RunID: "unstarted"}
        dir, err := runPath(req)
        if err != nil {
            t.Fatal(err)
        }
        if _, err := copyWork(ctx, req, dir); err != nil {
            t.Fatal(err)
        }
        receipt, err := Clean(ctx, req)
        if err != nil || receipt == nil || receipt.NoStartAt == nil || receipt.CleanedAt == nil {
            t.Fatalf("receipt=%+v err=%v", receipt, err)
        }
        if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
            t.Fatalf("unstarted payload not removed: %v", err)
        }
        req.Args = []string{"/bin/true"}
        _, err = Handle(req)
        expectCode(t, err, "RUN_CLEANED")
    })

    t.Run("missing_and_unowned_root", func(t *testing.T) {
        parent := t.TempDir()
        freshRoot := filepath.Join(parent, "not-yet-init")
        req := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: freshRoot, ProjectID: "project", RunID: "never_synced"}
        receipt, err := Clean(ctx, req)
        if err != nil || receipt == nil || receipt.NoStartAt == nil || receipt.CleanedAt == nil {
            t.Fatalf("receipt=%+v err=%v", receipt, err)
        }
        req.Action = "launch"
        req.Args = []string{"/bin/true"}
        _, err = Handle(req)
        expectCode(t, err, "RUN_CLEANED")

        // A nonempty unowned root must be rejected.
        unowned := filepath.Join(parent, "foreign")
        writeSource(t, unowned, "important.txt", "keep")
        unownedReq := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: unowned, ProjectID: "project", RunID: "r1"}
        _, err = Clean(ctx, unownedReq)
        expectCode(t, err, "PROJECT_UNOWNED")
    })

    t.Run("missing_payload_keeps_the_actual_outcome", func(t *testing.T) {
        req, dir := cleanFixture(t)
        if err := os.RemoveAll(dir); err != nil {
            t.Fatal(err)
        }
        receipt, err := Clean(ctx, req)
        if err != nil || receipt.NoStartAt != nil || receipt.Summary.Status != "failed" || *receipt.Summary.ExitCode != 7 {
            t.Fatal(receipt, err)
        }
    })

    t.Run("reject_unknown_and_orphan_dir", func(t *testing.T) {
        req, dir := cleanFixture(t)
        r, err := read(dir)
        if err != nil {
            t.Fatal(err)
        }
        r.Status = "unknown"
        r.CompletedAt = nil
        if err := seedRecord(dir, r); err != nil {
            t.Fatal(err)
        }
        _, err = Clean(ctx, req)
        expectCode(t, err, "CLEAN_NOT_TERMINAL")
        if _, err := os.Stat(filepath.Join(dir, "work")); err != nil {
            t.Fatal(err)
        }

        if err := os.RemoveAll(dir); err != nil {
            t.Fatal(err)
        }
        _, err = Clean(ctx, req)
        expectCode(t, err, "CLEAN_NOT_TERMINAL")

        root := managedRoot(t)
        orphanReq := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: root, ProjectID: "project", RunID: "orphan"}
        orphanDir := wire.RunDir(root, "orphan")
        writeSource(t, orphanDir, "work/junk.txt", "junk")
        _, err = Clean(ctx, orphanReq)
        expectCode(t, err, "RUN_NOT_FOUND")
        if b, err := os.ReadFile(filepath.Join(orphanDir, "work/junk.txt")); err != nil || string(b) != "junk" {
            t.Fatal(string(b), err)
        }
    })

    t.Run("pid_reuse_safety_across_boot_ids", func(t *testing.T) {
        bootBytes, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
        if err != nil {
            t.Fatal(err)
        }
        currentBoot := strings.TrimSpace(string(bootBytes))
        self, err := process(os.Getpid())
        if err != nil {
            t.Fatal(err)
        }

        // Spawn a real Setpgid child process so groupAlive(childPGID) is genuinely true.
        child := exec.Command("/bin/sleep", "30")
        child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
        if err := child.Start(); err != nil {
            t.Fatal(err)
        }
        t.Cleanup(func() {
            if child.ProcessState == nil {
                _ = child.Process.Kill()
                _ = child.Wait()
            }
        })
        childPGID := child.Process.Pid
        if !groupAlive(childPGID) {
            t.Fatalf("expected live child process group %d", childPGID)
        }

        // A reboot permits cleanup even when the old PIDs collide with live processes.
        req, dir := cleanFixture(t)
        r, err := read(dir)
        if err != nil {
            t.Fatal(err)
        }
        r.Status = "running"
        r.CompletedAt = nil
        r.BootID = "previous-boot-id-different"
        r.SupervisorPID = os.Getpid()
        r.SupervisorStart = self.start
        r.ChildPID = childPGID
        if err := seedRecord(dir, r); err != nil {
            t.Fatal(err)
        }
        receipt, err := Clean(ctx, req)
        if err != nil || receipt == nil || receipt.CleanedAt == nil || receipt.Summary.Status != "lost" || receipt.Summary.Reason != "HOST_REBOOTED" {
            t.Fatalf("reboot clean failed despite different boot_id: receipt=%+v err=%v", receipt, err)
        }
        if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
            t.Fatal("rebooted run directory remained")
        }

        // On the same boot, either a live Supervisor or a live workload blocks cleanup.
        sameReq, sameDir := cleanFixture(t)
        sr, err := read(sameDir)
        if err != nil {
            t.Fatal(err)
        }
        sr.Status = "running"
        sr.CompletedAt = nil
        sr.BootID = currentBoot
        sr.SupervisorPID = os.Getpid()
        sr.SupervisorStart = self.start
        sr.ChildPID = childPGID
        if err := seedRecord(sameDir, sr); err != nil {
            t.Fatal(err)
        }
        _, err = Clean(ctx, sameReq)
        expectCode(t, err, "CLEAN_BUSY")

        // Now supervisor PID is dead/mismatched start on SAME boot, but ChildPID group is alive.
        sr.SupervisorStart = "dead-start"
        if err := seedRecord(sameDir, sr); err != nil {
            t.Fatal(err)
        }
        _, err = Clean(ctx, sameReq)
        expectCode(t, err, "CLEAN_BUSY")
        if !groupAlive(childPGID) {
            t.Fatal("clean interfered with the live group")
        }
        if err := child.Process.Kill(); err != nil {
            t.Fatal(err)
        }
        _ = child.Wait()
        receipt, err = Clean(ctx, sameReq)
        if err != nil || receipt == nil || receipt.Summary.Status != "lost" || receipt.CleanedAt == nil {
            t.Fatalf("clean after child exit failed: receipt=%+v err=%v", receipt, err)
        }
    })

    t.Run("holds_project_lock_and_fails_closed_on_boot_id_error", func(t *testing.T) {
        req, dir := cleanFixture(t)
        projLock, err := lockProject(req.Root)
        if err != nil {
            t.Fatal(err)
        }
        _, err = Clean(ctx, req)
        expectCode(t, err, "CLEAN_BUSY")
        projLock.Close()

        origBoot := readBootID
        readBootID = func() (string, error) { return "", errors.New("proc unavailable") }
        t.Cleanup(func() { readBootID = origBoot })
        _, err = Clean(ctx, req)
        expectCode(t, err, "CLEAN_UNSAFE")
        if _, statErr := os.Stat(dir); statErr != nil {
            t.Fatalf("clean deleted dir when boot_id failed: %v", statErr)
        }
    })
}
