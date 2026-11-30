package client

import (
    "context"
    "errors"
    "io"
    "os"
    "path/filepath"
    "slices"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
    "github.com/elebirds/loaf/internal/wire"
)

type uxBChecker func(context.Context, config.Target, string, bool) (ssh.Report, error)

func (f uxBChecker) Check(ctx context.Context, target config.Target, directory string, batch bool) (ssh.Report, error) {
    return f(ctx, target, directory, batch)
}

func uxBMachines(t *testing.T, checker Checker) *Machines {
    t.Helper()
    root := t.TempDir()
    store := config.New(filepath.Join(root, "config"), "", "")
    settings := config.Global{Targets: map[string]config.Target{}}
    for _, name := range []string{"one", "two", "three"} {
        settings.Targets[name] = config.Target{Destination: name, RemoteBase: "~/projects"}
    }
    return &Machines{Settings: settings, Config: store, State: local.New(store.StateDir), Checker: checker, Trace: &ssh.Trace{}, CWD: root}
}

func TestUXBCheckDeadlinePreservesOriginalFaultAndReport(t *testing.T) {
    original := fault.At(fault.New("SSH_FAILED", "ssh_failed", nil), "preflight")
    machines := uxBMachines(t, uxBChecker(func(ctx context.Context, _ config.Target, _ string, _ bool) (ssh.Report, error) {
        <-ctx.Done()
        return ssh.Report{OS: "Linux", Arch: "aarch64"}, original
    }))
    name := "one"
    result, err := machines.Check(context.Background(), CheckInput{Target: &name, Timeout: time.Millisecond})
    if !errors.Is(err, original) || !errors.Is(err, context.DeadlineExceeded) || ssh.FailureKind(err) != "observation_timeout" || fault.Stage(err) != "preflight" {
        t.Fatal(result, err, ssh.FailureKind(err), fault.Stage(err))
    }
    if result.Single == nil || result.Single.Report.OS != "Linux" || result.Single.Steps["platform"] != "verified" || result.Single.FailureKind != "observation_timeout" {
        t.Fatal(result.Single)
    }
}

func TestUXBCheckCancellationKeepsEverySelectedRow(t *testing.T) {
    ctx, cancel := context.WithCancel(context.Background())
    defer cancel()
    calls := 0
    machines := uxBMachines(t, uxBChecker(func(_ context.Context, _ config.Target, _ string, batch bool) (ssh.Report, error) {
        if batch {
            t.Fatal("interactive checks must remain serial")
        }
        calls++
        cancel()
        return ssh.Report{}, fault.New("SSH_FAILED", "ssh_failed", nil)
    }))
    result, err := machines.Check(ctx, CheckInput{Targets: []string{"one", "two", "three"}, Timeout: 20 * time.Second})
    var problem *fault.Error
    if !errors.As(err, &problem) || problem.Code != "CHECK_PARTIAL" || calls != 1 || result.Batch == nil {
        t.Fatal(result, err, calls)
    }
    batch := result.Batch
    if batch.Selected != 3 || batch.Completed != 0 || batch.Failed != 1 || batch.Unexamined != 2 || len(batch.Checks) != 3 {
        t.Fatal(batch)
    }
    for i, name := range []string{"one", "two", "three"} {
        if batch.Checks[i].Target != name {
            t.Fatal(batch.Checks)
        }
    }
    if ssh.FailureKind(batch.Checks[0].Error) != "canceled" {
        t.Fatal(batch.Checks[0])
    }
}

func TestUXBCheckRejectsInvalidSelectionBeforeAnyObservation(t *testing.T) {
    calls := 0
    machines := uxBMachines(t, uxBChecker(func(context.Context, config.Target, string, bool) (ssh.Report, error) {
        calls++
        return ssh.Report{}, nil
    }))
    name := "one"
    for _, input := range []CheckInput{
        {Targets: []string{}, Timeout: 20 * time.Second},
        {Targets: make([]string, 33), Timeout: 20 * time.Second},
        {Targets: []string{"one", "one"}, Timeout: 20 * time.Second},
        {Target: &name, Targets: []string{"one"}, Timeout: 20 * time.Second},
        {Target: &name, Timeout: 0},
    } {
        _, err := machines.Check(context.Background(), input)
        var problem *fault.Error
        if !errors.As(err, &problem) || problem.Code != "BAD_CONFIG" || calls != 0 {
            t.Fatal(input, err, calls)
        }
    }
}

type healthAwareChecker struct {
    check      func(context.Context, config.Target, string, bool) (ssh.Report, error)
    health     func(context.Context, config.Target, string, wire.Request, bool) (*wire.MachineHealth, error)
    lastRunner string
    lastReq    wire.Request
}

func (h *healthAwareChecker) Check(ctx context.Context, target config.Target, dir string, batch bool) (ssh.Report, error) {
    return h.check(ctx, target, dir, batch)
}

func (h *healthAwareChecker) Health(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (*wire.MachineHealth, error) {
    h.lastRunner = runner
    h.lastReq = req
    return h.health(ctx, target, runner, req, batch)
}

type stubRunnerVerifier struct {
    info execution.RunnerInfo
    err  error
}

func (s stubRunnerVerifier) Verify(context.Context, config.Target, string, bool) (execution.RunnerInfo, error) {
    return s.info, s.err
}

func TestCheckPopulatesMachineHealthWhenAvailable(t *testing.T) {
    expected := &wire.MachineHealth{
        RemoteDir:    "/root/autodl-tmp/loaf/projects/p_1",
        FreeDiskGB:   142.5,
        TotalDiskGB:  200.0,
        HasAutoDLTmp: true,
        GPUs: []wire.GPUInfo{{
            Index:         0,
            Name:          "NVIDIA GeForce RTX 4090",
            MemoryTotalMB: 24564,
            MemoryUsedMB:  1024,
            MemoryFreeMB:  23540,
            Utilization:   15,
            Processes:     1,
        }},
    }
    hc := &healthAwareChecker{
        check: func(_ context.Context, _ config.Target, dir string, _ bool) (ssh.Report, error) {
            return ssh.Report{OS: "Linux", Arch: "x86_64", RemoteDir: dir, Writable: true}, nil
        },
        health: func(_ context.Context, _ config.Target, _ string, _ wire.Request, _ bool) (*wire.MachineHealth, error) {
            return expected, nil
        },
    }
    machines := uxBMachines(t, hc)
    machines.Runner = stubRunnerVerifier{info: execution.RunnerInfo{Path: "/root/.local/share/loaf/bin/dev/loaf-runner", Version: wire.Version}}
    name := "one"

    // Without --runner: invokes Health with empty runner path (auto-probe existing runner).
    outcome, err := machines.Check(context.Background(), CheckInput{Target: &name, Timeout: 5 * time.Second})
    if err != nil || outcome.Single == nil || outcome.Single.Health == nil {
        t.Fatalf("expected health populated without --runner: %+v %v", outcome.Single, err)
    }
    if hc.lastRunner != "" || hc.lastReq.Action != "machine-health" || outcome.Single.Health.FreeDiskGB != 142.5 || !outcome.Single.Health.HasAutoDLTmp || len(outcome.Single.Health.GPUs) != 1 {
        t.Fatalf("unexpected health call: runner=%q req=%+v health=%+v", hc.lastRunner, hc.lastReq, outcome.Single.Health)
    }

    // With --runner: invokes Health with verified runner path.
    outcome, err = machines.Check(context.Background(), CheckInput{Target: &name, Runner: true, Timeout: 5 * time.Second})
    if err != nil || outcome.Single == nil || outcome.Single.Health == nil || hc.lastRunner != "/root/.local/share/loaf/bin/dev/loaf-runner" {
        t.Fatalf("expected verified runner path for health: runner=%q %+v %v", hc.lastRunner, outcome.Single, err)
    }

    // Missing runner (os.ErrNotExist / exit 127) is non-fatal when --runner is not set.
    hc.health = func(context.Context, config.Target, string, wire.Request, bool) (*wire.MachineHealth, error) {
        return nil, os.ErrNotExist
    }
    outcome, err = machines.Check(context.Background(), CheckInput{Target: &name, Timeout: 5 * time.Second})
    if err != nil || outcome.Single == nil || outcome.Single.Health != nil {
        t.Fatalf("missing runner should be non-fatal: %+v %v", outcome.Single, err)
    }

    // Real RPC error from a deployed runner must surface and must NOT fall back.
    hc.health = func(context.Context, config.Target, string, wire.Request, bool) (*wire.MachineHealth, error) {
        return nil, &ssh.RemoteError{Code: "HEALTH_FAILED"}
    }
    outcome, err = machines.Check(context.Background(), CheckInput{Target: &name, Timeout: 5 * time.Second})
    if err == nil || outcome.Single == nil || outcome.Single.Health != nil {
        t.Fatalf("expected deployed runner RPC error to surface without fallback: %+v %v", outcome.Single, err)
    }
    // Even os.ErrNotExist must surface when --runner already verified a runner path.
    hc.health = func(context.Context, config.Target, string, wire.Request, bool) (*wire.MachineHealth, error) {
        return nil, os.ErrNotExist
    }
    outcome, err = machines.Check(context.Background(), CheckInput{Target: &name, Runner: true, Timeout: 5 * time.Second})
    if err == nil || outcome.Single == nil || outcome.Single.Health != nil {
        t.Fatalf("expected error when verified runner fails health: %+v %v", outcome.Single, err)
    }

    // Check must not allocate a project row in state.db when project is uninitialized.
    if _, statErr := os.Stat(machines.State.Path); !errors.Is(statErr, os.ErrNotExist) {
        t.Fatalf("Machines.Check created state.db: %v", statErr)
    }

    // When runner is absent, Health remains nil (no synthetic fallback); Report retains raw disk/GPU probes.
    hc.health = func(context.Context, config.Target, string, wire.Request, bool) (*wire.MachineHealth, error) {
        return nil, os.ErrNotExist
    }
    totalMem := int64(24564) << 20
    usedMem := int64(1024) << 20
    util := 12.0
    hc.check = func(_ context.Context, _ config.Target, dir string, _ bool) (ssh.Report, error) {
        return ssh.Report{
            OS: "Linux", Arch: "x86_64", RemoteDir: dir, Writable: true,
            DiskAvailableBytes: 80 << 30,
            Resources: &ssh.ResourceObservation{
                GPUs: []ssh.GPUObservation{{Index: 0, Model: "RTX 4090", MemoryTotalBytes: &totalMem, MemoryUsedBytes: &usedMem, UtilizationPercent: &util}},
            },
        }, nil
    }
    outcome, err = machines.Check(context.Background(), CheckInput{Target: &name, Timeout: 5 * time.Second})
    if err != nil || outcome.Single == nil || outcome.Single.Health != nil {
        t.Fatalf("expected nil health without runner: %+v %v", outcome.Single, err)
    }
    if outcome.Single.Report.DiskAvailableBytes != 80<<30 || outcome.Single.Report.Resources == nil || len(outcome.Single.Report.Resources.GPUs) != 1 {
        t.Fatalf("expected raw report stats preserved: %+v", outcome.Single.Report)
    }
}

func TestSummarizeCheckResourcesSelectsObservedFacts(t *testing.T) {
    probe := &ssh.ResourceObservation{
        CPUCount: new(16), MemoryTotalBytes: new(int64(64 << 30)),
        GPUs:        []ssh.GPUObservation{{Index: 0, Model: "shell GPU"}},
        Unavailable: []string{"gpu_memory", "memory_available", "gpu_utilization"},
    }
    report := ssh.Report{OS: "Linux", DiskAvailableBytes: 42 << 30, Resources: probe}
    health := &wire.MachineHealth{
        TotalDiskGB: 100, HasAutoDLTmp: true,
        GPUs: []wire.GPUInfo{{Index: 0, Name: "runner GPU", Processes: 2}},
    }
    got := SummarizeCheckResources(report, health)
    if !got.DiskObserved || got.DiskAvailableGiB != 0 || got.DiskTotalGiB != 100 || !got.HasAutoDLTmp ||
        len(got.Probe.GPUs) != 0 || !slices.Equal(got.RunnerGPUs, health.GPUs) ||
        got.Probe.CPUCount != probe.CPUCount || got.Probe.MemoryTotalBytes != probe.MemoryTotalBytes ||
        !slices.Equal(got.Probe.Unavailable, []string{"memory_available"}) {
        t.Fatalf("unexpected merged summary: %+v", got)
    }
    for _, health := range []*wire.MachineHealth{nil, {HasAutoDLTmp: true}} {
        fallback := SummarizeCheckResources(report, health)
        if !fallback.DiskObserved || fallback.DiskAvailableGiB != 42 || fallback.DiskTotalGiB != 0 ||
            len(fallback.RunnerGPUs) != 0 || !slices.Equal(fallback.Probe.GPUs, []ssh.GPUObservation{{Index: 0, Model: "shell GPU"}}) ||
            !slices.Equal(fallback.Probe.Unavailable, []string{"gpu_memory", "memory_available", "gpu_utilization"}) {
            t.Fatalf("missing runner facts changed the shell observations: %+v", fallback)
        }
    }
}

func TestMachinesSSHConfigRenderAndWrite(t *testing.T) {
    home := t.TempDir()
    t.Setenv("HOME", home)
    t.Setenv("USERPROFILE", home)
    machines := uxBMachines(t, nil)
    machines.Settings.Targets = map[string]config.Target{
        "lab": {Destination: "alice@10.0.0.9", Args: []string{"-p", "2222"}},
        "gpu": {Cloud: &cloud.Binding{
            Ref:      cloud.Ref{Provider: "autodl", Product: "pro", Account: "main", ID: "inst-42"},
            Settings: cloud.Account{Provider: "autodl", DefaultProduct: "pro", Credential: cloud.CredentialRef{Mode: "developer", Env: "TOKEN"}},
        }},
    }

    // Dry render does not touch ~/.ssh.
    preview, err := machines.SSHConfig(context.Background(), false)
    if err != nil || preview.Written || preview.Path != "" || preview.Targets != 2 || !strings.Contains(preview.Content, "__ssh-proxy gpu") || !strings.Contains(preview.Content, "HostName 10.0.0.9") {
        t.Fatalf("unexpected SSHConfig preview: %+v %v", preview, err)
    }
    if _, err := os.Stat(filepath.Join(home, ".ssh")); !os.IsNotExist(err) {
        t.Fatalf("preview created ~/.ssh: %v", err)
    }

    // Write creates ~/.ssh/config.d/loaf and adds Include to ~/.ssh/config.
    written, err := machines.SSHConfig(context.Background(), true)
    if err != nil || !written.Written || !written.IncludeAdded || written.Targets != 2 || written.Path != filepath.Join(home, ".ssh", "config.d", "loaf") {
        t.Fatalf("unexpected SSHConfig write: %+v %v", written, err)
    }
    // Second write is idempotent.
    again, err := machines.SSHConfig(context.Background(), true)
    if err != nil || !again.Written || again.IncludeAdded {
        t.Fatalf("unexpected second SSHConfig write: %+v %v", again, err)
    }
}

func TestMachinesRemoveTargetUpdatesOnlyExistingSSHConfig(t *testing.T) {
    for _, tc := range []struct {
        name    string
        written bool
    }{
        {"updates_existing_export", true},
        {"does_not_create_export", false},
    } {
        t.Run(tc.name, func(t *testing.T) {
            ctx := context.Background()
            home := t.TempDir()
            t.Setenv("HOME", home)
            t.Setenv("USERPROFILE", home)
            machines := uxBMachines(t, nil)
            for _, name := range []string{"one", "two"} {
                if err := machines.Config.Add(ctx, name, machines.Settings.Targets[name], false); err != nil {
                    t.Fatal(err)
                }
            }
            const otherEntries = "Host elsewhere\n    HostName not-in-loaf.example\n"
            if tc.written {
                if _, _, err := ssh.WriteConfig(home, "Host one\n    HostName old.example\n"+otherEntries); err != nil {
                    t.Fatal(err)
                }
            }
            if got, err := machines.RemoveTarget(ctx, "one"); err != nil || got.Target != "one" {
                t.Fatalf("RemoveTarget: result=%+v err=%v", got, err)
            }
            settings, err := machines.Config.Load()
            if err != nil {
                t.Fatal(err)
            }
            if _, exists := settings.Targets["one"]; exists || len(settings.Targets) != 1 {
                t.Fatalf("unexpected targets after removal: %v", settings.Targets)
            }
            sshDir := filepath.Join(home, ".ssh")
            if !tc.written {
                if _, err := os.Stat(sshDir); !errors.Is(err, os.ErrNotExist) {
                    t.Fatalf("removal created export directory: %v", err)
                }
                return
            }
            if got, err := os.ReadFile(filepath.Join(sshDir, "config.d", "loaf")); err != nil || string(got) != otherEntries {
                t.Fatalf("expected only the removed alias to disappear: %q (%v)", got, err)
            }
        })
    }
}

type captureExecOps struct {
    input ssh.ExecInput
}

func (c *captureExecOps) Exec(_ context.Context, _ config.Target, in ssh.ExecInput, _ io.Reader, _, _ io.Writer) (ssh.ExecResult, error) {
    c.input = in
    zero := 0
    return ssh.ExecResult{Status: "succeeded", ExitCode: &zero}, nil
}

func (c *captureExecOps) Interactive(context.Context, config.Target, io.Reader, io.Writer, io.Writer) error {
    return nil
}

func (c *captureExecOps) Forward(context.Context, config.Target, int, int, bool, io.Writer) error {
    return nil
}

func TestMachinesExecPassesKnownProjectRoot(t *testing.T) {
    ops := &captureExecOps{}
    machines := uxBMachines(t, nil)
    machines.Operations = ops
    if err := os.WriteFile(filepath.Join(machines.CWD, "loaf.toml"), []byte("target = 'one'\nremote_dir = '/root/autodl-tmp/proj'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    if _, err := machines.Exec(context.Background(), ExecInput{Args: []string{"python", "-V"}}, Streams{}); err != nil {
        t.Fatal(err)
    }
    if ops.input.ProjectRoot != "/root/autodl-tmp/proj" {
        t.Fatalf("got ProjectRoot=%q, want /root/autodl-tmp/proj", ops.input.ProjectRoot)
    }
}

func TestProjectsSourcePlanEnforcesPolicyLimitsAndSharedDirs(t *testing.T) {
    root := t.TempDir()
    store := config.New(filepath.Join(t.TempDir(), "config"), "", "")
    state := local.New(store.StateDir)
    t.Cleanup(func() { _ = state.Close() })
    projects := &Projects{Config: store, State: state, CWD: root}
    if err := os.MkdirAll(filepath.Join(root, "data"), 0700); err != nil {
        t.Fatal(err)
    }
    if err := os.MkdirAll(filepath.Join(root, ".venv", "bin"), 0700); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(root, "data", "big.bin"), []byte(strings.Repeat("x", 2048)), 0600); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(root, ".venv", "bin", "python"), []byte(strings.Repeat("y", 2048)), 0600); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(root, "train.py"), []byte(strings.Repeat("z", 512)), 0600); err != nil {
        t.Fatal(err)
    }
    file := config.ProjectFile{
        Shared: []string{"data", ".venv"},
    }
    policy := config.SyncPolicy{
        Mode:              "mirror",
        RespectGitignore:  true,
        MaxFileSizeBytes:  256,
        MaxTotalSizeBytes: 1024,
    }
    pull := config.PullPolicy{BaseDir: "loaf-results"}
    // train.py is 512 bytes > 256 bytes, while data/ and .venv/ are auto-excluded as shared dirs.
    _, err := projects.sourcePlan(context.Background(), root, file, policy, pull)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "SYNC_TOO_LARGE" {
        t.Fatalf("expected SYNC_TOO_LARGE, got %v", err)
    }
    if detail, _ := f.Params["Detail"].(string); !strings.Contains(detail, "train.py") || strings.Contains(detail, "big.bin") {
        t.Fatalf("unexpected large-file detail:\n%s", detail)
    }
    policy.AllowLarge = true
    plan, err := projects.sourcePlan(context.Background(), root, file, policy, pull)
    if err != nil || len(plan.Files) != 1 || plan.Files[0].Path != "train.py" {
        t.Fatalf("unexpected allowed plan: %+v %v", plan, err)
    }
}
