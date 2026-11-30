package remote

import (
    "bytes"
    "context"
    "encoding/json"
    "os"
    "path/filepath"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

func managedRoot(t *testing.T) string {
    t.Helper()
    root := t.TempDir()
    if _, err := initProject(root, "project"); err != nil {
        t.Fatal(err)
    }
    if err := os.Mkdir(filepath.Join(root, "runs"), 0700); err != nil {
        t.Fatal(err)
    }
    return root
}

func TestOwnershipAndLostSupervisor(t *testing.T) {
    root := managedRoot(t)
    req := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "status", Root: root, ProjectID: "project", RunID: "run"}
    dir, err := runPath(req)
    if err != nil {
        t.Fatal(err)
    }
    if err := os.Mkdir(dir, 0700); err != nil {
        t.Fatal(err)
    }
    r := &wire.RunRecord{FormatVersion: 1, Request: req, Status: "running", CreatedAt: time.Now().UTC().Add(-time.Minute), SupervisorPID: os.Getpid(), SupervisorStart: "wrong", BootID: "wrong"}
    if err := seedRecord(dir, r); err != nil {
        t.Fatal(err)
    }
    r, err = Handle(req)
    if err != nil || r.Status != "lost" || r.Reason != "HOST_REBOOTED" || r.CompletedAt == nil || r.ExitCode != nil {
        t.Fatal(r, err)
    }
    // Verify lost state was persisted durably.
    persisted, err := read(dir)
    if err != nil || persisted.Status != "lost" || persisted.Reason != "HOST_REBOOTED" || persisted.CompletedAt == nil {
        t.Fatal(persisted, err)
    }
    req.Action = "stop"
    r, err = Handle(req)
    if err != nil || r.Status != "lost" || r.Reason != "HOST_REBOOTED" {
        t.Fatal(r, err)
    }
    if request, err := readStop(dir); err != nil || request != nil {
        t.Fatal("blind stop requested for lost run")
    }
    req.Root = "/"
    if _, err := Handle(req); err == nil {
        t.Fatal("accepted root")
    }
}

func TestTerminalAndProtocol(t *testing.T) {
    root := managedRoot(t)
    req := wire.Request{FormatVersion: 1, Version: wire.Version, Root: root, ProjectID: "project", RunID: "run"}
    dir, _ := runPath(req)
    if err := os.Mkdir(dir, 0700); err != nil {
        t.Fatal(err)
    }
    zero := 0
    r := &wire.RunRecord{FormatVersion: 1, Request: req, Status: "succeeded", ExitCode: &zero}
    if err := seedRecord(dir, r); err != nil {
        t.Fatal(err)
    }
    req.Action = "stop"
    r, err := Handle(req)
    if err != nil || r.Status != "succeeded" || *r.ExitCode != 0 {
        t.Fatal(r, err)
    }
    for _, input := range []string{`not json`, `{} {}`, `{"format_version":99}`} {
        var out bytes.Buffer
        if Serve(strings.NewReader(input), &out) == 0 || !strings.Contains(out.String(), `"ok":false`) {
            t.Fatal(input, out.String())
        }
    }
    p, err := process(os.Getpid())
    if err != nil || p.start == "" || p.group < 1 {
        t.Fatal(p, err)
    }
}

func TestEvaluateLiveStatusBootMismatchLiveAndUnconfirmed(t *testing.T) {
    root := managedRoot(t)
    bootBytes, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
    if err != nil {
        t.Fatal(err)
    }
    currentBoot := strings.TrimSpace(string(bootBytes))
    self, err := process(os.Getpid())
    if err != nil {
        t.Fatal(err)
    }

    // 1. Live owned supervisor on same boot stays running.
    liveReq := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "status", Root: root, ProjectID: "project", RunID: "live"}
    liveDir := filepath.Join(root, "runs", "live")
    if err := os.Mkdir(liveDir, 0700); err != nil {
        t.Fatal(err)
    }
    owner, err := os.OpenFile(filepath.Join(liveDir, "owner.lock"), os.O_CREATE|os.O_RDWR, 0600)
    if err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { owner.Close() })
    if err := unix.Flock(int(owner.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
        t.Fatal(err)
    }
    liveRec := &wire.RunRecord{FormatVersion: 1, Request: liveReq, Status: "running", CreatedAt: time.Now().UTC().Add(-time.Second), SupervisorPID: os.Getpid(), SupervisorStart: self.start, BootID: currentBoot}
    if err := seedRecord(liveDir, liveRec); err != nil {
        t.Fatal(err)
    }
    gotLive := evaluateLiveStatus(liveDir, liveRec)
    if gotLive.Status != "running" || gotLive.CompletedAt != nil {
        t.Fatalf("live owned supervisor marked non-running: %+v", gotLive)
    }

    // 2. boot_id mismatch -> terminal lost with HOST_REBOOTED, persisted in SQLite.
    rebootReq := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "status", Root: root, ProjectID: "project", RunID: "rebooted"}
    rebootDir := filepath.Join(root, "runs", "rebooted")
    if err := os.Mkdir(rebootDir, 0700); err != nil {
        t.Fatal(err)
    }
    rebootRec := &wire.RunRecord{FormatVersion: 1, Request: rebootReq, Status: "running", CreatedAt: time.Now().UTC().Add(-time.Minute), SupervisorPID: os.Getpid(), SupervisorStart: self.start, BootID: "old-boot-id"}
    if err := seedRecord(rebootDir, rebootRec); err != nil {
        t.Fatal(err)
    }
    gotReboot := evaluateLiveStatus(rebootDir, rebootRec)
    if gotReboot.Status != "lost" || gotReboot.Reason != "HOST_REBOOTED" || gotReboot.CompletedAt == nil || !wire.Terminal(gotReboot.Status) {
        t.Fatalf("boot mismatch should become terminal lost/HOST_REBOOTED: %+v", gotReboot)
    }
    stored, err := read(rebootDir)
    if err != nil || stored.Status != "lost" || stored.Reason != "HOST_REBOOTED" || stored.CompletedAt == nil {
        t.Fatalf("lost state not persisted: %+v err=%v", stored, err)
    }

    // 3. SupervisorPID == 0 stays non-terminal with SUBMISSION_UNCONFIRMED.
    unconfReq := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "status", Root: root, ProjectID: "project", RunID: "unconf"}
    unconfDir := filepath.Join(root, "runs", "unconf")
    if err := os.Mkdir(unconfDir, 0700); err != nil {
        t.Fatal(err)
    }
    unconfRec := &wire.RunRecord{FormatVersion: 1, Request: unconfReq, Status: "starting", Phase: "starting", CreatedAt: time.Now().UTC()}
    if err := seedRecord(unconfDir, unconfRec); err != nil {
        t.Fatal(err)
    }
    gotUnconf := evaluateLiveStatus(unconfDir, unconfRec)
    if gotUnconf.Status != "starting" || gotUnconf.Reason != "SUBMISSION_UNCONFIRMED" || gotUnconf.CompletedAt != nil {
        t.Fatalf("unconfirmed submission mutated unexpectedly: %+v", gotUnconf)
    }
}

func TestStatusBatchReturnsRecordsFailureTailsAndStripsSecrets(t *testing.T) {
    root := managedRoot(t)
    now := time.Now().UTC()
    zero, seven := 0, 7
    makeRun := func(id, status, bootID string, pid int, exitCode *int, logText string) {
        dir := filepath.Join(root, "runs", id)
        if err := os.MkdirAll(dir, 0700); err != nil {
            t.Fatal(err)
        }
        req := wire.Request{
            FormatVersion: 1,
            Version:       wire.Version,
            Action:        "launch",
            Root:          root,
            ProjectID:     "project",
            RunID:         id,
            Args:          []string{"python", "secret.py"},
            Setup:         "export SECRET=1",
            Env:           map[string]string{"API_KEY": "must-not-leak"},
            WebhookBearer: "bearer-secret",
        }
        rec := &wire.RunRecord{
            FormatVersion: 1,
            Request:       req,
            Status:        status,
            Phase:         "command",
            CreatedAt:     now.Add(-time.Minute),
            SupervisorPID: pid,
            BootID:        bootID,
            ExitCode:      exitCode,
        }
        if wire.Terminal(status) {
            rec.CompletedAt = &now
        }
        if err := seedRecord(dir, rec); err != nil {
            t.Fatal(err)
        }
        if logText != "" {
            writeSource(t, dir, "output.log", logText)
        }
    }

    makeRun("r_ok", "succeeded", "", 0, &zero, "all good\n")
    makeRun("r_fail", "failed", "", 0, &seven, "traceback\nboom\n")
    makeRun("r_lost", "running", "stale-boot-id", os.Getpid(), nil, "epoch 3\ncrashed on reboot\n")

    batchReq := wire.Request{
        FormatVersion: 1,
        Version:       wire.Version,
        Action:        "status-batch",
        Root:          root,
        ProjectID:     "project",
        RunIDs:        []string{"r_ok", "r_fail", "r_lost", "r_missing"},
    }
    payload, err := json.Marshal(batchReq)
    if err != nil {
        t.Fatal(err)
    }
    var out bytes.Buffer
    if code := Serve(bytes.NewReader(payload), &out); code != 0 {
        t.Fatalf("Serve status-batch failed: code=%d out=%s", code, out.String())
    }
    if strings.Contains(out.String(), "must-not-leak") || strings.Contains(out.String(), "bearer-secret") || strings.Contains(out.String(), "secret.py") {
        t.Fatalf("status-batch leaked private fields: %s", out.String())
    }
    var resp wire.Response
    if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
        t.Fatal(err)
    }
    if !resp.OK || len(resp.Records) != 3 {
        t.Fatalf("unexpected batch response: %+v", resp)
    }
    if resp.Records["r_ok"].Status != "succeeded" || resp.LogTails["r_ok"] != "" {
        t.Fatalf("r_ok=%+v tail=%q", resp.Records["r_ok"], resp.LogTails["r_ok"])
    }
    if resp.Records["r_fail"].Status != "failed" || resp.LogTails["r_fail"] != "traceback\nboom\n" {
        t.Fatalf("r_fail=%+v tail=%q", resp.Records["r_fail"], resp.LogTails["r_fail"])
    }
    if resp.Records["r_lost"].Status != "lost" || resp.Records["r_lost"].Reason != "HOST_REBOOTED" || resp.LogTails["r_lost"] != "epoch 3\ncrashed on reboot\n" {
        t.Fatalf("r_lost=%+v tail=%q", resp.Records["r_lost"], resp.LogTails["r_lost"])
    }
    if _, exists := resp.Records["r_missing"]; exists {
        t.Fatal("missing run should not appear in batch records")
    }

    // Reject empty run_ids.
    batchReq.RunIDs = nil
    _, _, err = StatusBatch(batchReq)
    expectCode(t, err, "BAD_REQUEST")
}

func TestMachineHealthProbesDiskAndNvidiaSMI(t *testing.T) {
    tmp := t.TempDir()
    bin := filepath.Join(tmp, "bin")
    if err := os.MkdirAll(bin, 0700); err != nil {
        t.Fatal(err)
    }
    fakeSMI := `#!/bin/sh
case "$*" in
*--query-gpu=*)
    printf '0, GPU-AAA, NVIDIA GeForce RTX 4090, 24564, 4096, 20468, 35\n'
    printf '1, GPU-BBB, NVIDIA GeForce RTX 4090, 24564, 1000, [N/A], 0\n'
    ;;
*--query-compute-apps=*)
    printf 'GPU-AAA\nGPU-AAA\n'
    ;;
esac
`
    if err := os.WriteFile(filepath.Join(bin, "nvidia-smi"), []byte(fakeSMI), 0700); err != nil {
        t.Fatal(err)
    }
    t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

    // Non-existent nested child directory walks up to existing parent for Statfs.
    nested := filepath.Join(tmp, "future", "project")
    req := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "machine-health", Root: nested}
    payload, _ := json.Marshal(req)
    var out bytes.Buffer
    if code := Serve(bytes.NewReader(payload), &out); code != 0 {
        t.Fatalf("Serve machine-health failed: code=%d out=%s", code, out.String())
    }
    var resp wire.Response
    if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
        t.Fatal(err)
    }
    if !resp.OK || resp.Health == nil {
        t.Fatalf("unexpected health response: %+v", resp)
    }
    h := resp.Health
    if h.RemoteDir != nested || h.TotalDiskGB <= 0 || h.FreeDiskGB <= 0 || h.FreeDiskGB > h.TotalDiskGB {
        t.Fatalf("invalid disk health: %+v", h)
    }
    if len(h.GPUs) != 2 {
        t.Fatalf("expected 2 GPUs, got %+v", h.GPUs)
    }
    if h.GPUs[0] != (wire.GPUInfo{Index: 0, Name: "NVIDIA GeForce RTX 4090", MemoryTotalMB: 24564, MemoryUsedMB: 4096, MemoryFreeMB: 20468, Utilization: 35, Processes: 2}) {
        t.Fatalf("gpu[0]=%+v", h.GPUs[0])
    }
    if h.GPUs[1] != (wire.GPUInfo{Index: 1, Name: "NVIDIA GeForce RTX 4090", MemoryTotalMB: 24564, MemoryUsedMB: 1000, MemoryFreeMB: 23564, Utilization: 0, Processes: 0}) {
        t.Fatalf("gpu[1]=%+v", h.GPUs[1])
    }

    // Without nvidia-smi on PATH, MachineHealth still succeeds with nil GPUs.
    t.Setenv("PATH", filepath.Join(tmp, "empty-bin"))
    healthNoGPU, err := MachineHealth(context.Background(), req)
    if err != nil || len(healthNoGPU.GPUs) != 0 || healthNoGPU.TotalDiskGB <= 0 {
        t.Fatalf("health without nvidia-smi: %+v err=%v", healthNoGPU, err)
    }
}

func TestServeStripsPrivateFieldsRejectsCleanPreviewAndResolvesTildeRoot(t *testing.T) {
    home := t.TempDir()
    t.Setenv("HOME", home)
    root := filepath.Join(home, "proj")
    if _, err := initProject(root, "project"); err != nil {
        t.Fatal(err)
    }
    if err := os.Mkdir(filepath.Join(root, "runs"), 0700); err != nil {
        t.Fatal(err)
    }
    dir := filepath.Join(root, "runs", "r1")
    work := filepath.Join(dir, "work")
    writeSource(t, work, "outputs/metrics.json", "{}")
    writeSource(t, dir, "output.log", "line1\n")
    zero := 0
    storedReq := wire.Request{
        FormatVersion: 1,
        Version:       wire.Version,
        Action:        "launch",
        Root:          root,
        ProjectID:     "project",
        RunID:         "r1",
        Args:          []string{"python", "secret_arg.py"},
        Setup:         "export SECRET_SETUP=1",
        Env:           map[string]string{"API_KEY": "super-secret-env"},
        WebhookBearer: "super-secret-bearer",
    }
    if err := seedRecord(dir, &wire.RunRecord{FormatVersion: 1, Request: storedReq, Status: "succeeded", Phase: "command", CreatedAt: time.Now().UTC(), ExitCode: &zero}); err != nil {
        t.Fatal(err)
    }

    // Serve strips private fields for status and stop, while in-process Handle keeps them.
    for _, action := range []string{"status", "stop"} {
        req := wire.Request{FormatVersion: 1, Version: wire.Version, Action: action, Root: "~/proj", ProjectID: "project", RunID: "r1"}
        raw, _ := json.Marshal(req)
        var out bytes.Buffer
        if code := Serve(bytes.NewReader(raw), &out); code != 0 {
            t.Fatalf("Serve %s failed: code=%d out=%s", action, code, out.String())
        }
        text := out.String()
        for _, secret := range []string{"super-secret-env", "super-secret-bearer", "SECRET_SETUP", "secret_arg.py"} {
            if strings.Contains(text, secret) {
                t.Fatalf("Serve %s leaked %q: %s", action, secret, text)
            }
        }
        inProc, err := Handle(req)
        if err != nil || inProc.Request.Env["API_KEY"] != "super-secret-env" || inProc.Request.WebhookBearer != "super-secret-bearer" {
            t.Fatalf("in-process Handle %s lost private fields: %+v err=%v", action, inProc, err)
        }
    }

    // Dead clean-preview action is rejected.
    deadReq, _ := json.Marshal(wire.Request{FormatVersion: 1, Version: wire.Version, Action: "clean-preview", Root: "~/proj", ProjectID: "project", RunID: "r1"})
    var out bytes.Buffer
    if code := Serve(bytes.NewReader(deadReq), &out); code == 0 || !strings.Contains(out.String(), `"BAD_ACTION"`) {
        t.Fatalf("clean-preview not rejected: code=%d out=%s", code, out.String())
    }

    // ~/ root resolution works across Outputs, Inventory, Observe, and Follow.
    tildeReq := wire.Request{FormatVersion: 1, Version: wire.Version, Root: "~/proj", ProjectID: "project", RunID: "r1", Outputs: []string{"outputs"}, Depth: 2, Limit: 20, Tail: 10}
    if sel, err := Outputs(context.Background(), tildeReq); err != nil || len(sel.Available) != 1 {
        t.Fatalf("Outputs with ~/ root failed: %+v err=%v", sel, err)
    }
    if inv, err := Inventory(context.Background(), tildeReq); err != nil || len(inv.Entries) == 0 {
        t.Fatalf("Inventory with ~/ root failed: %+v err=%v", inv, err)
    }
    if obs, err := Observe(context.Background(), tildeReq); err != nil || obs.Log.Text != "line1\n" {
        t.Fatalf("Observe with ~/ root failed: %+v err=%v", obs, err)
    }
    var followOut bytes.Buffer
    if err := Follow(context.Background(), tildeReq, &followOut); err != nil || !strings.Contains(followOut.String(), "line1") {
        t.Fatalf("Follow with ~/ root failed: out=%s err=%v", followOut.String(), err)
    }
}
