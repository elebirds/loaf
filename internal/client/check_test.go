package client

import (
    "context"
    "errors"
    "io"
    "os"
    "path/filepath"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
)

func machinesFixture(t *testing.T, checker Checker) *Machines {
    t.Helper()
    root := isolatedHome(t)
    store := config.New(filepath.Join(root, "config"), "", "")
    settings := config.Global{Targets: map[string]config.Target{}}
    for _, name := range []string{"one", "two", "three"} {
        settings.Targets[name] = config.Target{Destination: name, RemoteBase: "~/projects"}
    }
    return &Machines{Settings: settings, Config: store, State: local.New(store.StateDir), Checker: checker, Trace: &ssh.Trace{}, CWD: root}
}

func TestUXBCheckDeadlinePreservesOriginalFaultAndReport(t *testing.T) {
    original := fault.At(fault.New("SSH_FAILED", "ssh_failed", nil), "preflight")
    machines := machinesFixture(t, checkerStub(func(ctx context.Context, _ config.Target, _ string, _ bool) (ssh.Report, error) {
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
    machines := machinesFixture(t, checkerStub(func(_ context.Context, _ config.Target, _ string, batch bool) (ssh.Report, error) {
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
    machines := machinesFixture(t, checkerStub(func(context.Context, config.Target, string, bool) (ssh.Report, error) {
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

func TestCheckKeepsSSHObservationsWithAndWithoutRunnerVerification(t *testing.T) {
    probeCalls, verifyCalls := 0, 0
    resources := &ssh.ResourceObservation{GPUs: []ssh.GPUObservation{{Index: 0, Model: "RTX 4090", ProcessCount: new(1)}}}
    machines := machinesFixture(t, checkerStub(func(_ context.Context, _ config.Target, dir string, _ bool) (ssh.Report, error) {
        probeCalls++
        return ssh.Report{
            OS: "Linux", Arch: "x86_64", RemoteDir: dir, Writable: true,
            DiskAvailableBytes: 80 << 30, DiskTotalBytes: 100 << 30, HasAutoDLTmp: true, Resources: resources,
        }, nil
    }))
    verifyErr := errors.New("runner deployment failed")
    machines.Runner = runnerVerifyStub(func(context.Context, config.Target, string, bool) (execution.RunnerInfo, error) {
        verifyCalls++
        return execution.RunnerInfo{}, verifyErr
    })
    name := "one"
    input := CheckInput{Target: &name, Timeout: 5 * time.Second}
    outcome, err := machines.Check(t.Context(), input)
    if err != nil || outcome.Single == nil || probeCalls != 1 || verifyCalls != 0 {
        t.Fatalf("plain check: %+v, probe calls=%d, verify calls=%d, err=%v", outcome.Single, probeCalls, verifyCalls, err)
    }
    input.Runner = true
    withRunner, err := machines.Check(t.Context(), input)
    if !errors.Is(err, verifyErr) || withRunner.Single == nil || probeCalls != 2 || verifyCalls != 1 || withRunner.Single.Steps["runner"] != "failed" {
        t.Fatalf("check --runner: %+v, probe calls=%d, verify calls=%d, err=%v", withRunner.Single, probeCalls, verifyCalls, err)
    }
    for _, row := range []*CheckResult{outcome.Single, withRunner.Single} {
        if row.Report.Resources != resources || row.Report.DiskTotalBytes != 100<<30 || !row.Report.HasAutoDLTmp {
            t.Fatalf("check lost SSH observations: %+v", row.Report)
        }
    }
    if _, err := os.Stat(machines.State.Path); !errors.Is(err, os.ErrNotExist) {
        t.Fatalf("check created project state: %v", err)
    }
}

func TestMachinesSSHConfigRenderAndWrite(t *testing.T) {
    machines := machinesFixture(t, nil)
    home := os.Getenv("HOME")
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
            machines := machinesFixture(t, nil)
            home := os.Getenv("HOME")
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

func TestMachinesExecPassesKnownProjectRoot(t *testing.T) {
    var input ssh.ExecInput
    machines := machinesFixture(t, nil)
    machines.Operations = execStub{exec: func(_ context.Context, _ config.Target, in ssh.ExecInput, _ io.Reader, _, _ io.Writer) (ssh.ExecResult, error) {
        input = in
        return ssh.ExecResult{Status: "succeeded", ExitCode: new(0)}, nil
    }}
    if err := os.WriteFile(filepath.Join(machines.CWD, "loaf.toml"), []byte("target = 'one'\nremote_dir = '/root/autodl-tmp/proj'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    if _, err := machines.Exec(context.Background(), ExecInput{Args: []string{"python", "-V"}}, Streams{}); err != nil {
        t.Fatal(err)
    }
    if input.ProjectRoot != "/root/autodl-tmp/proj" {
        t.Fatalf("got ProjectRoot=%q, want /root/autodl-tmp/proj", input.ProjectRoot)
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
