package cli

import (
    "bytes"
    "context"
    "encoding/json"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/i18n"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/wire"
)

type healthCheckFixture struct {
    report ssh.Report
    health *wire.MachineHealth
}

func (f healthCheckFixture) Check(_ context.Context, _ config.Target, _ string, _ bool) (ssh.Report, error) {
    return f.report, nil
}

func (f healthCheckFixture) Health(_ context.Context, _ config.Target, _ string, _ wire.Request, _ bool) (*wire.MachineHealth, error) {
    return f.health, nil
}

func TestMachineSSHConfigRendersStaticAndCloudTargets(t *testing.T) {
    o, _ := uxFixture(t)
    if code, out, stderr := run(t, o, "machine", "add", "lab", "--ssh", "ssh -p 2222 alice@lab.example", "--json"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    cfg, err := o.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    binding := cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "main", ID: "inst-1"}, Settings: cfg.Cloud.Accounts["main"]}
    if err := o.Config.Add(context.Background(), "gpu", config.Target{RemoteBase: "/root/autodl-tmp/loaf/projects", Cloud: &binding}, false); err != nil {
        t.Fatal(err)
    }
    code, out, stderr := run(t, o, "machine", "ssh-config")
    if code != 0 || stderr != "" || !strings.Contains(out, "Host lab") || !strings.Contains(out, "Host gpu") || !strings.Contains(out, "__ssh-proxy gpu") {
        t.Fatal(code, out, stderr)
    }
    code, out, stderr = run(t, o, "machine", "ssh-config", "--json")
    var env struct {
        OK   bool                   `json:"ok"`
        Data client.SSHConfigResult `json:"data"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &env) != nil || !env.OK || env.Data.Targets != 2 || env.Data.Written || !strings.Contains(env.Data.Content, "__ssh-proxy gpu") {
        t.Fatal(code, out, stderr, env)
    }
}

func TestCheckRendersMachineHealthBilingualAndJSON(t *testing.T) {
    o, _ := operationFixture(t)
    o.Checker = healthCheckFixture{
        report: ssh.Report{
            OS: "Linux", Arch: "x86_64", RemoteDir: "/root/autodl-tmp/loaf/projects", DiskAvailableBytes: 43 << 30,
            Resources: &ssh.ResourceObservation{
                CPUCount: new(16), MemoryTotalBytes: new(int64(64 << 30)), MemoryAvailableBytes: new(int64(12 << 30)),
                GPUs: []ssh.GPUObservation{{Index: 0, Model: "shell GPU"}},
            },
        },
        health: &wire.MachineHealth{
            RemoteDir:    "/root/autodl-tmp/loaf/projects",
            FreeDiskGB:   42.5,
            TotalDiskGB:  100.0,
            HasAutoDLTmp: true,
            GPUs:         []wire.GPUInfo{{Index: 0, Name: "RTX 4090", MemoryTotalMB: 24564, MemoryUsedMB: 512, MemoryFreeMB: 24052, Utilization: 12, Processes: 1}},
        },
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        l, _ := i18n.New(lang, nil)
        code, out, stderr := run(t, o, "--lang", lang, "check", "--target", "demo")
        if code != 0 || stderr != "" || strings.Contains(out, l.Text("disk")+":") ||
            strings.Contains(out, l.Text("gpu")+":") || strings.Contains(out, "shell GPU") {
            t.Fatal(lang, code, out, stderr)
        }
        for _, line := range []string{
            l.Text("probe_cpu", map[string]any{"Count": "16"}),
            l.Text("probe_memory", map[string]any{"Total": "64.00", "Bytes": "12.00"}),
            l.Text("health_disk", map[string]any{"Value": "42.50", "Total": "100.00"}),
            l.Text("health_autodl_tmp"), "GPU 0", "RTX 4090",
        } {
            if strings.Count(out, line) != 1 {
                t.Fatalf("%s: expected %q exactly once in\n%s", lang, line, out)
            }
        }
        code, out, stderr = run(t, o, "--lang", lang, "check", "--target", "demo", "--json")
        var env struct {
            OK   bool        `json:"ok"`
            Data checkResult `json:"data"`
        }
        if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &env) != nil || !env.OK || env.Data.Health == nil || !env.Data.Health.HasAutoDLTmp || len(env.Data.Health.GPUs) != 1 {
            t.Fatal(lang, code, out, stderr, env)
        }
        report := env.Data.Report
        if report.DiskAvailableBytes != 43<<30 || report.Resources == nil ||
            len(report.Resources.GPUs) != 1 || report.Resources.GPUs[0].Model != "shell GPU" {
            t.Fatal("JSON changed the original SSH observations", out)
        }
    }
}

func TestRunFlagsStatusLogTailAndCleanForce(t *testing.T) {
    o, remote := runFixture(t)
    code, out, stderr := run(t, o, "run", "--queue", "--direct", "--json", "--", "echo", "hi")
    if code != 2 || stderr != "" || !strings.Contains(out, "BAD_CONFIG") {
        t.Fatal(code, out, stderr)
    }
    code, out, stderr = run(t, o, "run", "--dry-run", "--auto-stop", "--allow-large", "--checksum=true", "--webhook", "https://example.com/hook", "--json", "--", "python", "train.py")
    var previewEnv struct {
        OK   bool                 `json:"ok"`
        Data execution.RunPreview `json:"data"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &previewEnv) != nil || !previewEnv.OK || !previewEnv.Data.AutoStop || previewEnv.Data.Webhook != "https://example.com/hook" || !previewEnv.Data.Source.Policy.Checksum {
        t.Fatal(code, out, stderr, previewEnv)
    }
    if code, out, stderr := run(t, o, "run", "--json", "--", "python", "train.py"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    cleaner := &fakeCleaner{}
    o.Cleaner = cleaner
    code, out, stderr = run(t, o, "clean", remote.req.RunID, "--force", "-y", "--json")
    if code != 0 || stderr != "" || !cleaner.lastForce || cleaner.cleans != 1 {
        t.Fatal(code, out, stderr, cleaner)
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        l, _ := i18n.New(lang, nil)
        buf := &bytes.Buffer{}
        exit := 1
        printRun(buf, execution.View{
            ID: "r_fail", Target: "lab", Status: "failed", ExitCode: &exit,
            LogTail: "Traceback:\nRuntimeError: CUDA OOM\n",
        }, l)
        if !strings.Contains(buf.String(), "CUDA OOM") || !strings.Contains(buf.String(), l.Text("run_log_tail")) {
            t.Fatal(lang, buf.String())
        }
    }
}

type m4CloudProvider struct {
    *uxCloud
    status     string
    startNoGPU bool
    startErr   error
    released   []string
}

func (p *m4CloudProvider) Get(_ context.Context, r cloud.Ref) (cloud.Instance, error) {
    status := p.status
    if status == "" {
        status = "stopped"
    }
    return cloud.Instance{Ref: r, Status: status}, nil
}

func (p *m4CloudProvider) Start(ctx context.Context, r cloud.Ref) error {
    return p.StartWithOptions(ctx, r, cloud.StartOptions{})
}

func (p *m4CloudProvider) StartWithOptions(_ context.Context, r cloud.Ref, opts cloud.StartOptions) error {
    p.startNoGPU = opts.NoGPU
    if p.startErr != nil {
        return p.startErr
    }
    return nil
}

func (p *m4CloudProvider) Release(_ context.Context, r cloud.Ref) error {
    p.released = append(p.released, r.ID)
    return nil
}

func TestCloudM4StartNoGPUReleaseAndPoolFlags(t *testing.T) {
    o, base := uxFixture(t)
    provider := &m4CloudProvider{uxCloud: base}
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return provider, nil }
    cfg, err := o.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    binding := cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "main", ID: "inst-42"}, Settings: cfg.Cloud.Accounts["main"]}
    if err := o.Config.Add(context.Background(), "gpu", config.Target{RemoteBase: "~/projects", Cloud: &binding}, false); err != nil {
        t.Fatal(err)
    }

    // cloud start --no-gpu -y
    code, out, stderr := run(t, o, "cloud", "start", "gpu", "--no-gpu", "-y", "--json")
    if code != 0 || stderr != "" || !provider.startNoGPU {
        t.Fatal(code, out, stderr, provider.startNoGPU)
    }

    // cloud start NO_STOCK suggests --no-gpu and --clone-from --replace
    provider.startNoGPU = false
    provider.startErr = &cloud.APIError{Code: "NO_STOCK"}
    code, out, stderr = run(t, o, "cloud", "start", "gpu", "-y", "--json")
    var stockEnv struct {
        Error       *errorView   `json:"error"`
        NextActions []nextAction `json:"next_actions"`
    }
    if code != 1 || stderr != "" || json.Unmarshal([]byte(out), &stockEnv) != nil || stockEnv.Error == nil || stockEnv.Error.Code != "NO_STOCK" || len(stockEnv.NextActions) < 2 {
        t.Fatal(code, out, stderr, stockEnv)
    }
    if !strings.Contains(out, "--no-gpu") || !strings.Contains(out, "--clone-from") || !strings.Contains(out, "--replace") {
        t.Fatal("missing NO_STOCK recovery actions", out)
    }

    // cloud release requires explicit consent without -y
    code, out, stderr = run(t, o, "cloud", "release", "gpu", "--json")
    if code != 2 || stderr != "" || len(provider.released) != 0 {
        t.Fatal(code, out, stderr, provider.released)
    }
    // cloud release -y succeeds
    code, out, stderr = run(t, o, "cloud", "release", "gpu", "-y", "--json")
    if code != 0 || stderr != "" || len(provider.released) != 1 || provider.released[0] != "inst-42" {
        t.Fatal(code, out, stderr, provider.released)
    }
    // cloud release -i with typed yes succeeds
    o.Interactive = true
    o.In = strings.NewReader("yes\n")
    code, out, stderr = run(t, o, "-i", "cloud", "release", "gpu")
    if code != 0 || len(provider.released) != 2 {
        t.Fatal(code, out, stderr, provider.released)
    }

    // cloud acquire --pool --replace --dry-run round-trips cleanly
    o.Interactive = false
    code, out, stderr = run(t, o, "cloud", "acquire", "gpu", "--pool", "RTX 4090<=2.6,RTX 4090D<=2.2", "--image", "base-1", "--replace", "--continuous", "--dry-run", "--json")
    var poolEnv struct {
        OK          bool                `json:"ok"`
        Data        client.CloudPreview `json:"data"`
        NextActions []nextAction        `json:"next_actions"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &poolEnv) != nil || !poolEnv.OK || len(poolEnv.Data.Plan.Requirements.Pool) != 2 || len(poolEnv.NextActions) != 1 {
        t.Fatal(code, out, stderr, poolEnv)
    }
    if !strings.Contains(strings.Join(poolEnv.NextActions[0].Command, " "), "--pool=") || !strings.Contains(strings.Join(poolEnv.NextActions[0].Command, " "), "--replace=true") {
        t.Fatal("equivalent command missed --pool/--replace", poolEnv.NextActions[0].Command)
    }
}
