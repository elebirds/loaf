package remote

import (
    "bufio"
    "bytes"
    "errors"
    "os"
    "os/exec"
    "path/filepath"
    "strings"
    "sync"
    "syscall"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/queue"
    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

func TestStopBeforeSupervisorPublishesPID(t *testing.T) {
    for _, phase := range []string{"prepared", "starting"} {
        t.Run(phase, func(t *testing.T) {
            dir, r := supervisorFixture(t, wire.Request{Args: []string{"/bin/sh", "-c", "touch ran"}})
            r.Phase = phase
            if err := save(dir, r); err != nil {
                t.Fatal(err)
            }
            req := r.Request
            req.Action, req.GraceMillis = "stop", new(int64(0))
            pending, err := Handle(req)
            if err != nil || pending.SupervisorPID != 0 || pending.StopGraceMillis == nil || *pending.StopGraceMillis != 0 {
                t.Fatalf("stop was not accepted before ownership: %+v %v", pending, err)
            }
            // Launch can finish publishing its phase after stop was accepted.
            r.Phase = "starting"
            if err := save(dir, r); err != nil {
                t.Fatal(err)
            }
            if err := Supervise(dir); err != nil {
                t.Fatal(err)
            }
            got, err := read(dir)
            if err != nil || got.Status != "stopped" || got.Reason != "STOP_BEFORE_START" || got.ChildPID != 0 || got.ExitCode != nil {
                t.Fatalf("Supervisor admitted a stopped Run: %+v %v", got, err)
            }
            if _, err := os.Stat(filepath.Join(dir, "work", "ran")); !errors.Is(err, os.ErrNotExist) {
                t.Fatal("workload executed despite the persisted stop", err)
            }
        })
    }
}

func TestDetachedSupervisorFixture(t *testing.T) {
    if dir := os.Getenv("LOAF_TEST_DETACHED_SUPERVISOR"); dir != "" {
        if err := Supervise(dir); err != nil {
            t.Fatal(err)
        }
    }
}

func TestLostSupervisorKeepsLiveGroupAndQueueSlot(t *testing.T) {
    for _, cleanup := range []string{"stop_descendant_only", "observe_dead_group"} {
        t.Run(cleanup, func(t *testing.T) {
            ctx := t.Context()
            queueDir, identity, store := queueFixture(t)
            args := []string{"/bin/sh", "-c", "trap '' TERM; touch ready; exec /bin/sleep 60"}
            if cleanup == "stop_descendant_only" {
                args[2] = "trap '' TERM; /bin/sleep 60 & echo $! > ready; wait"
            }
            dir, record := supervisorFixture(t, wire.Request{Args: args})
            r := queue.Request{
                FormatVersion: queue.Version, ID: "q_orphan", TargetID: store.TargetID,
                ProjectID: record.Request.ProjectID, RunID: record.Request.RunID, CreatedAt: record.CreatedAt,
            }
            spec := queue.Execution{Version: wire.Version, Root: record.Request.Root, Args: args, WebhookBearer: "private"}
            if _, err := store.Prepare(ctx, r, spec); err != nil {
                t.Fatal(err)
            }
            if _, err := store.Admit(ctx, r.ID); err != nil {
                t.Fatal(err)
            }
            if _, err := store.Reserve(ctx); err != nil {
                t.Fatal(err)
            }
            attempted, err := store.MarkAttempted(ctx, r.ID)
            if err != nil {
                t.Fatal(err)
            }
            record.Request = queuedExecution(attempted, "launch")
            if err := save(dir, record); err != nil {
                t.Fatal(err)
            }

            binary, err := os.Executable()
            if err != nil {
                t.Fatal(err)
            }
            supervisor := exec.Command(binary, "-test.run=^TestDetachedSupervisorFixture$")
            supervisor.Env = append(os.Environ(), "LOAF_TEST_DETACHED_SUPERVISOR="+dir)
            supervisor.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
            supervisor.Stdout, supervisor.Stderr = os.Stdout, os.Stderr
            if err := supervisor.Start(); err != nil {
                t.Fatal(err)
            }
            t.Cleanup(func() {
                if supervisor.ProcessState == nil {
                    _ = supervisor.Process.Kill()
                    _ = supervisor.Wait()
                }
                if record.ChildPID > 0 && groupAlive(record.ChildPID) && orphanGroupOwned(record) {
                    _ = unix.Kill(-record.ChildPID, unix.SIGKILL)
                }
            })
            marker := filepath.Join(dir, "work", "ready")
            for deadline := time.Now().Add(5 * time.Second); ; {
                latest, err := read(dir)
                if err != nil {
                    t.Fatal(err)
                }
                record = latest
                if _, err := os.Stat(marker); err == nil && record.ChildPID > 0 {
                    break
                }
                if !time.Now().Before(deadline) {
                    t.Fatalf("supervisor did not start child: %+v", record)
                }
                time.Sleep(10 * time.Millisecond)
            }
            if _, err := store.Confirm(ctx, r.ID, false); err != nil {
                t.Fatal(err)
            }
            reset := func() error {
                _, err := queueControlAt(ctx, wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Queue: &queue.Command{Action: "reset"}},
                    queueDir, identity, func(string) error {
                        t.Fatal("busy reset started Coordinator")
                        return nil
                    })
                return err
            }
            expectCode(t, reset(), "QUEUE_CAPACITY_BUSY")
            if err := supervisor.Process.Kill(); err != nil {
                t.Fatal(err)
            }
            _ = supervisor.Wait()
            if cleanup == "stop_descendant_only" {
                // Leave a live member with no live group leader.
                if err := unix.Kill(record.ChildPID, unix.SIGKILL); err != nil {
                    t.Fatal(err)
                }
            }
            req := record.Request
            req.Action = "status"
            got, err := Handle(req)
            if err != nil || got.Status != "unknown" || got.Reason != "SUPERVISOR_LOST_CHILD_ALIVE" {
                t.Fatalf("live orphan was reported as gone: %+v %v", got, err)
            }
            saved, err := read(dir)
            if err != nil || saved.Status != "running" || saved.CompletedAt != nil {
                t.Fatalf("observed uncertainty overwrote the Run record: %+v %v", saved, err)
            }
            expectCode(t, reset(), "QUEUE_CAPACITY_BUSY")
            req.Force = true
            for _, preview := range []bool{true, false} {
                _, err := Clean(ctx, req, preview)
                expectCode(t, err, "CLEAN_BUSY")
            }
            status, err := store.Status(ctx)
            if err != nil || status.Reserved != 1 || !groupAlive(record.ChildPID) {
                t.Fatalf("orphan did not retain its process group and slot: %+v %v", status, err)
            }

            wantStatus, wantReason := "stopped", "USER_STOPPED"
            if cleanup == "stop_descendant_only" {
                req.Action, req.GraceMillis = "stop", new(int64(50))
            } else {
                wantStatus, wantReason = "lost", "SUPERVISOR_LOST"
                if err := unix.Kill(-record.ChildPID, unix.SIGKILL); err != nil || !waitGroupExit(record.ChildPID, 5*time.Second) {
                    t.Fatalf("could not terminate fixture group: %v", err)
                }
            }
            got, err = Handle(req)
            if err != nil || got.Status != wantStatus || got.Reason != wantReason || got.CompletedAt == nil ||
                got.ExitCode != nil || groupAlive(record.ChildPID) {
                t.Fatalf("did not settle after group exit: %+v %v", got, err)
            }
            saved, err = read(dir)
            if err != nil || saved.Status != wantStatus || saved.Request.WebhookBearer != "" {
                t.Fatalf("terminal result not persisted or bearer retained: %+v %v", saved, err)
            }
            admission, err := store.Entry(ctx, r.ID)
            if err != nil || admission.Request.State != "completed" || admission.Request.SlotIndex != nil || admission.Request.ReasonCode != wantReason {
                t.Fatalf("confirmed group exit did not release the slot: %+v %v", admission.Request, err)
            }
        })
    }
}

func TestSuperviseStopsAtMaxRuntime(t *testing.T) {
    dir, _ := supervisorFixture(t, wire.Request{
        Args: []string{"/bin/sleep", "3"}, MaxRuntimeMillis: 100, WebhookBearer: "unused-test-token",
    })
    if err := Supervise(dir); err != nil {
        t.Fatal(err)
    }
    record, err := read(dir)
    if err != nil || record.Status != "stopped" || record.Reason != "MAX_RUNTIME_EXCEEDED" ||
        record.StopGraceMillis == nil || *record.StopGraceMillis != wire.DefaultStopGrace.Milliseconds() ||
        record.Signal != unix.SIGTERM.String() || record.CompletedAt == nil || record.Request.WebhookBearer != "" {
        t.Fatalf("record=%+v err=%v", record, err)
    }
}

func TestWaitCommandKeepsExplicitStopWhenMaxRuntimeExpires(t *testing.T) {
    dir, record := supervisorFixture(t, wire.Request{
        Args: []string{"/bin/sh", "-c", `trap '' TERM; printf 'ready\n'; exec /bin/sleep 3`}, MaxRuntimeMillis: 25,
    })
    log, err := openCappedLog(filepath.Join(dir, "output.log"))
    if err != nil {
        t.Fatal(err)
    }
    defer log.SyncAndClose()
    cmd, reader, writer, err := startCommand(dir, record, log)
    if err != nil || cmd == nil {
        t.Fatalf("could not start command: record=%+v err=%v", record, err)
    }
    defer reader.Close()
    writer.Close()
    defer func() {
        if cmd.ProcessState == nil {
            _ = unix.Kill(-record.ChildPID, unix.SIGKILL)
            _ = cmd.Wait()
        }
    }()
    if ready, err := bufio.NewReader(reader).ReadString('\n'); err != nil || ready != "ready\n" {
        t.Fatalf("workload was not ready: %q (%v)", ready, err)
    }
    const graceMillis = 150
    testSQL(t, record.Request.Root, "UPDATE runs SET stop_requested_grace=? WHERE run_id=?", graceMillis, record.Request.RunID)
    if err := waitCommand(dir, record, cmd, nil); err != nil {
        t.Fatal(err)
    }
    if record.Status != "stopped" || record.Reason != "" || record.Signal != unix.SIGKILL.String() ||
        record.StopGraceMillis == nil || *record.StopGraceMillis != graceMillis {
        t.Fatalf("runtime limit changed an earlier stop: %+v", record)
    }
}

func ownedRun(t *testing.T) (wire.Request, string) {
    t.Helper()
    root := managedRoot(t)
    dir := filepath.Join(root, "runs", "owned")
    if err := os.MkdirAll(filepath.Join(dir, "work"), 0700); err != nil {
        t.Fatal(err)
    }
    owner, err := os.OpenFile(filepath.Join(dir, "owner.lock"), os.O_CREATE|os.O_RDWR, 0600)
    if err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { owner.Close() })
    if err := unix.Flock(int(owner.Fd()), unix.LOCK_EX); err != nil {
        t.Fatal(err)
    }
    identity, err := process(os.Getpid())
    if err != nil {
        t.Fatal(err)
    }
    boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
    if err != nil {
        t.Fatal(err)
    }
    req := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "stop", Root: root, ProjectID: "project", RunID: "owned"}
    r := &wire.RunRecord{FormatVersion: 1, Request: req, Status: "running", Phase: "setup", CreatedAt: time.Now(), SupervisorPID: os.Getpid(), SupervisorStart: identity.start, BootID: strings.TrimSpace(string(boot))}
    if err := seedRecord(dir, r); err != nil {
        t.Fatal(err)
    }
    return req, dir
}

func TestStopKeepsFirstGraceAndRunRecord(t *testing.T) {
    req, dir := ownedRun(t)
    before, _ := recordBytes(dir)
    first := int64(750)
    req.GraceMillis = &first
    r, err := Handle(req)
    if err != nil || r.Status != "running" || r.StopGraceMillis == nil || *r.StopGraceMillis != first {
        t.Fatal(r, err)
    }
    accepted, err := stopBytes(dir)
    if err != nil {
        t.Fatal(err)
    }
    zero := int64(0)
    req.GraceMillis = &zero
    var wg sync.WaitGroup
    for i := 0; i < 8; i++ {
        wg.Add(1)
        go func() {
            defer wg.Done()
            r, err := Handle(req)
            if err != nil || r.StopGraceMillis == nil || *r.StopGraceMillis != first {
                t.Errorf("duplicate stop: %+v %v", r, err)
            }
        }()
    }
    wg.Wait()
    after, _ := stopBytes(dir)
    record, _ := recordBytes(dir)
    if !bytes.Equal(accepted, after) || !bytes.Equal(before, record) {
        t.Fatal("stop rewrote its first policy or the execution owner's record")
    }
}

func TestAcceptedStopPreventsPhaseAdmission(t *testing.T) {
    for _, tc := range []struct {
        name  string
        setup string
    }{
        {name: "direct"},
        {name: "with_setup", setup: "touch admitted_setup"},
    } {
        t.Run(tc.name, func(t *testing.T) {
            req, dir := ownedRun(t)
            if _, err := Handle(req); err != nil {
                t.Fatal(err)
            }
            r, err := read(dir)
            if err != nil {
                t.Fatal(err)
            }
            r.Request.Setup = tc.setup
            r.Request.Args = []string{"/bin/sh", "-c", "touch admitted"}
            logWriter, err := openCappedLog(filepath.Join(dir, "output.log"))
            if err != nil {
                t.Fatal(err)
            }
            defer logWriter.SyncAndClose()
            sigCh := make(chan os.Signal, 1)
            if err := executeRun(dir, r, logWriter, sigCh); err != nil {
                t.Fatal(err)
            }
            if r.Status != "stopped" || r.Reason != "STOP_BEFORE_START" || r.ChildPID != 0 || r.ExitCode != nil {
                t.Fatalf("admitted after stop: %+v", r)
            }
            for _, marker := range []string{"admitted", "admitted_setup"} {
                if _, err := os.Stat(filepath.Join(dir, "work", marker)); !os.IsNotExist(err) {
                    t.Fatalf("command executed marker %s", marker)
                }
            }
        })
    }
}

func TestStopPreservesTerminalAndUnknownResults(t *testing.T) {
    for _, state := range []string{"succeeded", "failed", "stopped", "unknown"} {
        t.Run(state, func(t *testing.T) {
            req, dir := ownedRun(t)
            r, _ := read(dir)
            r.Status = state
            r.Reason = "retained"
            if state == "succeeded" || state == "failed" {
                code := 7
                if state == "succeeded" {
                    code = 0
                }
                r.ExitCode = &code
            }
            if err := seedRecord(dir, r); err != nil {
                t.Fatal(err)
            }
            before, _ := recordBytes(dir)
            got, err := Handle(req)
            if state == "unknown" {
                if err == nil || err.Error() != "STOP_UNCONFIRMED" {
                    t.Fatal(got, err)
                }
            } else if err != nil {
                t.Fatal(err)
            }
            after, _ := recordBytes(dir)
            if got.Status != state || got.Reason != "retained" || !bytes.Equal(before, after) {
                t.Fatal("retained result changed", got)
            }
            if request, err := readStop(dir); err != nil || request != nil {
                t.Fatal("unnecessary or blind stop request")
            }
        })
    }
}

func TestStopPolicyValidation(t *testing.T) {
    for _, value := range []int64{-1, wire.MaxStopGrace.Milliseconds() + 1} {
        req, _ := ownedRun(t)
        req.GraceMillis = &value
        if _, err := Handle(req); err == nil || err.Error() != "BAD_REQUEST" {
            t.Fatal("accepted invalid grace", value, err)
        }
    }
    req, dir := ownedRun(t)
    testSQL(t, req.Root, "UPDATE runs SET stop_requested_grace=-1 WHERE run_id='owned'")
    if _, err := readStop(dir); err == nil {
        t.Fatal("accepted invalid stored stop policy")
    }
}

func TestStopRefusesInvalidSupervisorIdentities(t *testing.T) {
    for _, tc := range []struct {
        kind       string
        wantErr    string
        wantStatus string
        wantReason string
    }{
        {kind: "not_yet_owned", wantErr: "STOP_UNCONFIRMED", wantStatus: "running"},
        {kind: "boot", wantStatus: "lost", wantReason: "HOST_REBOOTED"},
        {kind: "start", wantStatus: "lost", wantReason: "SUPERVISOR_LOST"},
        {kind: "owner", wantStatus: "lost", wantReason: "SUPERVISOR_LOST"},
    } {
        t.Run(tc.kind, func(t *testing.T) {
            req, dir := ownedRun(t)
            r, err := read(dir)
            if err != nil {
                t.Fatal(err)
            }
            switch tc.kind {
            case "start":
                r.SupervisorStart = "different"
            case "boot":
                r.BootID = "different"
            case "owner":
                if err := os.Remove(filepath.Join(dir, "owner.lock")); err != nil {
                    t.Fatal(err)
                }
            case "not_yet_owned":
                r.SupervisorPID = 0
            }
            if err := seedRecord(dir, r); err != nil {
                t.Fatal(err)
            }
            before, _ := recordBytes(dir)
            r, err = Handle(req)
            if tc.wantErr != "" {
                if err == nil || err.Error() != tc.wantErr || r.ExitCode != nil {
                    t.Fatal(r, err)
                }
                after, _ := recordBytes(dir)
                if !bytes.Equal(before, after) {
                    t.Fatal("stop rewrote an unowned run")
                }
            } else {
                if err != nil || r.Status != tc.wantStatus || r.Reason != tc.wantReason || r.ExitCode != nil {
                    t.Fatalf("got status=%s reason=%s err=%v", r.Status, r.Reason, err)
                }
            }
            if request, err := readStop(dir); err != nil || request != nil {
                t.Fatal("stop accepted without a valid owner")
            }
        })
    }
}
