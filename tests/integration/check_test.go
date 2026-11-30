package integration

import (
    "context"
    "encoding/json"
    "os"
    "path/filepath"
    "runtime"
    "strings"
    "testing"
    "time"

    application "github.com/elebirds/loaf/internal/client"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/wire"
)

func TestCheckRunnerReuseSSHConfigAndPartialReport(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    // Supply one GPU to the shell probe and record successful decompressions.
    command(t, "docker", "exec", f.id, "sh", "-ec", `
cat >/usr/bin/nvidia-smi <<'EOF'
#!/bin/sh
case "$1" in
    --query-gpu=index,uuid,name,memory.total,memory.used,utilization.gpu) echo '0, GPU-fixture, Fixture GPU, 8192, 256, 12' ;;
    --query-compute-apps=gpu_uuid) echo 'GPU-fixture' ;;
    *) exit 1 ;;
esac
EOF
gzip=$(command -v gzip)
mkdir /tmp/loaf-gzip
cp -L "$gzip" /tmp/loaf-gzip/gzip
rm "$gzip"
cat >"$gzip" <<'EOF'
#!/bin/sh
set -eu
/tmp/loaf-gzip/gzip "$@"
printf '%s\n' "$*" >>"$HOME/loaf-gzip.log"
EOF
chmod 755 /usr/bin/nvidia-smi "$gzip"`)

    code, out := cli(t, project, "check", "--runner", "--timeout", "30s", "--json")
    var checked struct {
        Data struct {
            Report ssh.Report            `json:"report"`
            Runner *execution.RunnerInfo `json:"runner"`
        } `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &checked) != nil || checked.Data.Runner == nil ||
        checked.Data.Runner.Version != wire.Version || checked.Data.Runner.Bytes <= 0 ||
        checked.Data.Report.Resources == nil || len(checked.Data.Report.Resources.GPUs) != 1 ||
        checked.Data.Report.Resources.GPUs[0].ProcessCount == nil || *checked.Data.Report.Resources.GPUs[0].ProcessCount != 1 {
        t.Fatalf("fresh runner deployment and SSH observations: exit=%d %s", code, out)
    }
    if got := f.shell(`cat "$HOME/loaf-gzip.log"`); got != "-dc" {
        t.Fatalf("expected one successful streamed gzip deployment, got %q", got)
    }
    ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
    defer cancel()
    summary, err := stopCLICommand(ctx, project, "check").CombinedOutput()
    if err != nil {
        t.Fatalf("check summary: %v\n%s", err, summary)
    }
    for _, line := range []string{"CPU logical processors:", "Memory:", "Remote disk:", "GPU 0: Fixture GPU (0.25 / 8.00 GiB used, utilization 12.0%, 1 proc)"} {
        if strings.Count("\n"+string(summary), "\n"+line) != 1 {
            t.Fatalf("expected one %q in check summary:\n%s", line, summary)
        }
    }
    if strings.Contains(string(summary), "\nAvailable disk:") || strings.Count(string(summary), "\nGPU 0:") != 1 {
        t.Fatalf("duplicate resource observations:\n%s", summary)
    }

    code, out = cli(t, project, "run", "--wait", "0s", "--trace", "--json", "--", "/bin/sh", "-c", "printf warm >ready")
    var warm struct {
        Data  execution.View   `json:"data"`
        Trace *ssh.TraceReport `json:"trace"`
    }
    if code != 0 || json.Unmarshal(out, &warm) != nil || warm.Trace == nil || warm.Data.Submission != "submitted" {
        t.Fatalf("warm run submission: exit=%d %s", code, out)
    }
    stages := make(map[string]int)
    for _, stage := range warm.Trace.Stages {
        stages[stage.Stage]++
    }
    // rsync has its own SSH stream. Of the two finite SSH operations,
    // one launches the run, leaving exactly one for preflight + runner verification.
    if stages["ssh_operation"] != 2 || stages["preflight"] != 1 || stages["launch"] != 1 ||
        stages["runner_verify"] != 0 || stages["runner_upload"] != 0 {
        t.Fatalf("warm submission did not reuse the runner in one preflight round trip: %+v", warm.Trace.Stages)
    }
    waitRunFile(t, f, warm.Data, "work/ready")

    code, out = cli(t, project, "check", "--trace", "--json")
    var traced struct {
        Data struct {
            Report ssh.Report `json:"report"`
        }   `json:"data"`
        Trace *ssh.TraceReport `json:"trace"`
    }
    if code != 0 || json.Unmarshal(out, &traced) != nil || traced.Data.Report.DiskAvailableBytes <= 0 ||
        traced.Data.Report.DiskTotalBytes < traced.Data.Report.DiskAvailableBytes || traced.Trace == nil {
        t.Fatalf("check --json missing disk observations: code=%d out=%s", code, out)
    }
    operations := 0
    for _, stage := range traced.Trace.Stages {
        if stage.Stage == "ssh_operation" {
            operations++
        }
    }
    if operations != 1 {
        t.Fatalf("check used %d SSH operations: %+v", operations, traced.Trace.Stages)
    }

    code, out = cli(t, project, "machine", "ssh-config", "--json")
    var sshCfg struct {
        Data application.SSHConfigResult `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &sshCfg) != nil || sshCfg.Data.Targets != 1 || sshCfg.Data.Written || !strings.Contains(sshCfg.Data.Content, "Host lab") {
        t.Fatalf("machine ssh-config --json failed: code=%d out=%s", code, string(out))
    }

    code, out = cli(t, project, "machine", "ssh-config", "--write", "--json")
    wantSnippet := filepath.Join(f.dir, ".ssh", "config.d", "loaf")
    if code != 0 || json.Unmarshal(out, &sshCfg) != nil || !sshCfg.Data.Written || !sshCfg.Data.IncludeAdded || sshCfg.Data.Path != wantSnippet {
        t.Fatalf("unexpected ssh-config --write result: exit=%d %s", code, out)
    }
    snippet, err := os.ReadFile(sshCfg.Data.Path)
    if err != nil || !strings.Contains(string(snippet), "Host lab") {
        t.Fatalf("written ssh config snippet invalid: %q %v", string(snippet), err)
    }
    if runtime.GOOS != "windows" {
        if info, err := os.Stat(sshCfg.Data.Path); err != nil || info.Mode().Perm() != 0600 {
            t.Fatalf("ssh config snippet permissions: %v %v", info, err)
        }
    }
    mainConfig, err := os.ReadFile(filepath.Join(f.dir, ".ssh", "config"))
    if err != nil || !strings.Contains(string(mainConfig), "Include ") {
        t.Fatalf("missing Include directive in ~/.ssh/config: %q %v", string(mainConfig), err)
    }

    code, out = cli(t, project, "machine", "add", "bad", "--ssh", "ssh -p 9 nobody@127.0.0.1", "--json")
    if code != 0 {
        t.Fatal(code, string(out))
    }
    report := filepath.Join(t.TempDir(), "diagnostic.json")
    code, out = cli(t, project, "check", "--targets", "lab,bad", "--timeout", "3s", "--trace", "--report", report, "--json")
    if code != 1 || !strings.Contains(string(out), `"completed":1`) || !strings.Contains(string(out), `"failed":1`) {
        t.Fatal(code, string(out))
    }
    data, err := os.ReadFile(report)
    if err != nil || !json.Valid(data) || strings.Contains(string(data), "127.0.0.1") || strings.Contains(string(data), project) || strings.Contains(string(data), "researcher") {
        t.Fatal(string(data), err)
    }
}
