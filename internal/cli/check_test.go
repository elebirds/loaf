package cli

import (
    "context"
    "encoding/json"
    "os"
    "path/filepath"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/i18n"
    "github.com/elebirds/loaf/internal/ssh"
)

func TestCheckRendersSSHResourcesBilingualAndJSON(t *testing.T) {
    o, _ := operationFixture(t)
    o.Checker = checkReport(ssh.Report{
        OS: "Linux", Arch: "x86_64", RemoteDir: "/root/autodl-tmp/loaf/projects",
        DiskAvailableBytes: 85 << 29, DiskTotalBytes: 100 << 30, HasAutoDLTmp: true,
        Resources: &ssh.ResourceObservation{
            CPUCount: new(16), MemoryTotalBytes: new(int64(64 << 30)), MemoryAvailableBytes: new(int64(12 << 30)),
            GPUs: []ssh.GPUObservation{{
                Index: 0, Model: "RTX 4090", MemoryTotalBytes: new(int64(24 << 30)), MemoryUsedBytes: new(int64(512 << 20)),
                UtilizationPercent: new(12.0), ProcessCount: new(1),
            }},
        },
    })
    for _, lang := range []string{"en", "zh-Hans"} {
        l, _ := i18n.New(lang, nil)
        code, out, stderr := run(t, o, "--lang", lang, "check", "--target", "demo")
        if code != 0 || stderr != "" || strings.Contains(out, l.Text("disk")+":") ||
            strings.Contains(out, l.Text("gpu")+":") {
            t.Fatal(lang, code, out, stderr)
        }
        for _, line := range []string{
            l.Text("probe_cpu", map[string]any{"Count": "16"}),
            l.Text("probe_memory", map[string]any{"Total": "64.00", "Bytes": "12.00"}),
            l.Text("health_disk", map[string]any{"Value": "42.50", "Total": "100.00"}),
            l.Text("health_autodl_tmp"), "GPU 0",
            l.Text("probe_gpu_stats", map[string]any{"Count": 0, "Value": "RTX 4090", "Bytes": "0.50", "Total": "24.00", "Matched": "12.0%", "Pending": "1"}),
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
        if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &env) != nil || !env.OK || strings.Contains(out, `"health":`) {
            t.Fatal(lang, code, out, stderr, env)
        }
        report := env.Data.Report
        if report.DiskAvailableBytes != 85<<29 || report.DiskTotalBytes != 100<<30 || !report.HasAutoDLTmp || report.Resources == nil ||
            len(report.Resources.GPUs) != 1 || report.Resources.GPUs[0].ProcessCount == nil || *report.Resources.GPUs[0].ProcessCount != 1 {
            t.Fatal("missing SSH observations in JSON", out)
        }
    }
}

func TestMultiTargetCheckExportsAllowlistAndKeepsPartialResults(t *testing.T) {
    o := fixture(t)
    o.Checker = checkStub(func(_ context.Context, target config.Target, _ string, _ bool) (ssh.Report, error) {
        if target.Destination == "secret-host" {
            return ssh.Report{}, fault.At(fault.New("SSH_FAILED", "ssh_failed", map[string]any{"Detail": "Could not resolve hostname secret-host: credential-secret"}), "preflight")
        }
        return ssh.Report{OS: "Linux", Arch: "aarch64", RemoteDir: "/private/path-secret", GPU: "secret-model", Remote: map[string]ssh.Tool{"python": {Path: "/private/tool-secret", Version: "secret-version"}}}, nil
    })
    o.Options.Trace = &ssh.Trace{}
    for _, name := range []string{"ok", "bad"} {
        dest := "good"
        if name == "bad" {
            dest = "secret-host"
        }
        if code, out, stderr := run(t, o, "machine", "add", name, "--ssh", dest, "--json"); code != 0 {
            t.Fatal(out, stderr)
        }
    }
    report := filepath.Join(t.TempDir(), "diagnostic.json")
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, "check", "--targets", "ok,bad", "--trace", "--report", report, "--lang", lang, "--json")
        if code != 1 || stderr != "" || strings.Contains(out, `"message":""`) || !strings.Contains(out, `"completed":1`) || !strings.Contains(out, `"failure_kind":"name_resolution"`) {
            t.Fatal(code, out, stderr)
        }
        data, err := os.ReadFile(report)
        if err != nil || !json.Valid(data) {
            t.Fatal(string(data), err)
        }
        for _, secret := range []string{"secret", "path-secret", "remote_dir", "destination", "local_tools", "bad", "good"} {
            if strings.Contains(string(data), secret) {
                t.Fatal("diagnostic leaked", secret, string(data))
            }
        }
        code, out, stderr = run(t, o, "check", "--targets", "ok,bad", "--lang", lang)
        if code != 1 || stderr == "" || out == "" {
            t.Fatal(code, out, stderr)
        }
    }
    unknown := []byte(`{"format_version":99}`)
    _ = os.WriteFile(report, unknown, 0600)
    code, out, stderr := run(t, o, "check", "--targets", "ok", "--report", report, "--json")
    if code != 2 || stderr != "" {
        t.Fatal(code, out, stderr)
    }
    data, _ := os.ReadFile(report)
    if string(data) != string(unknown) {
        t.Fatal("unknown format overwritten")
    }
    for _, args := range [][]string{{"check", "--targets", "ok,ok"}, {"check", "--targets", "ok", "--target", "bad"}, {"check", "--targets="}} {
        code, out, stderr = run(t, o, append(args, "--json")...)
        if code != 2 || stderr != "" {
            t.Fatal(code, out, stderr)
        }
    }
}

func TestCheckSummaryKeepsTechnicalDataInJSON(t *testing.T) {
    o, _ := operationFixture(t)
    privatePath := "/fixture/" + strings.Repeat("very-long-path/", 10) + "python"
    o.Checker = checkReport(ssh.Report{OS: "Linux", Arch: "aarch64", RemoteDir: "/fixture/project", Remote: map[string]ssh.Tool{"python": {Path: privatePath, Version: "Python fixture-version"}}})
    for _, language := range []string{"en", "zh-Hans"} {
        code, out, diagnostic := run(t, o, "check", "--target", "demo", "--lang", language)
        l, _ := i18n.New(language, nil)
        if code != 0 || diagnostic != "" || strings.Contains(out, privatePath) || strings.Contains(out, "fixture-version") || !strings.Contains(out, l.Text("check_step_authentication")) || !strings.Contains(out, l.Text("probe_unknown")) {
            t.Fatal(code, out, diagnostic)
        }
        o.In = noInput{t}
        code, out, diagnostic = run(t, o, "check", "--target", "demo", "--json", "--lang", language)
        if code != 0 || diagnostic != "" || !strings.Contains(out, privatePath) || !strings.Contains(out, "fixture-version") || strings.Contains(out, "\x1b") {
            t.Fatal(code, out, diagnostic)
        }
    }
}
