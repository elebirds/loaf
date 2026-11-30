package integration

import (
    "context"
    "encoding/json"
    "os"
    "path/filepath"
    "slices"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/client"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/wire"
)

func TestRound2UploadAndRunEnvironment(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t) // Isolates HOME and USERPROFILE for every CLI invocation.
    project := stopProject(t, f)
    sourceFile(t, project, "loaf.toml", "shared_dirs = ['data']\n[run.env]\nINPUT_FILE = 'unused-default'\n")
    sibling := t.TempDir()
    sourceFile(t, sibling, "keep.txt", "keep")
    if code, out := cli(t, project, "upload", filepath.Join(sibling, "keep.txt"), "data", "--json"); code != 0 {
        t.Fatalf("upload sibling: exit=%d %s", code, out)
    }

    const file, contents = "private=fixture input.txt", "uploaded"
    input := t.TempDir()
    sourceFile(t, input, file, contents)
    code, out := cli(t, project, "upload", input, "undeclared", "--json")
    if code != 2 || !strings.Contains(string(out), `"argument":"shared-dir"`) {
        t.Fatalf("undeclared upload destination: exit=%d %s", code, out)
    }
    code, out = cli(t, project, "upload", input, "data", "--json")
    var upload struct {
        Data client.UploadResult `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &upload) != nil || upload.Data.DryRun || upload.Data.Target != "lab" ||
        upload.Data.SharedDir != "data" || !strings.HasSuffix(upload.Data.RemoteDir, "/shared/data") ||
        upload.Data.SelectedFiles != 1 || upload.Data.SelectedBytes != int64(len(contents)) ||
        upload.Data.ChangedFiles == nil || *upload.Data.ChangedFiles != 1 {
        t.Fatalf("upload directory: exit=%d %s", code, out)
    }
    f.shell(`test ! -e "$1/../undeclared"`, upload.Data.RemoteDir)

    const program = `set -eu
test "$(cat "data/$INPUT_FILE")" = uploaded
test "$(cat data/keep.txt)" = keep
printf 'read uploaded input and retained sibling\n'`
    args := []string{"-e", "INPUT_FILE=unused-flag", "--env", "INPUT_FILE=" + file, "--", "/bin/sh", "-c", program}
    code, out = cli(t, project, append([]string{"run", "--dry-run", "--json"}, args...)...)
    var preview struct {
        Data execution.RunPreview `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &preview) != nil || !preview.Data.DryRun ||
        !slices.Equal(preview.Data.EnvironmentKeys, []string{"INPUT_FILE"}) || strings.Contains(string(out), file) {
        t.Fatalf("environment preview: exit=%d %s", code, out)
    }
    code, out = cli(t, project, append([]string{"run", "--wait", "10s", "--json"}, args...)...)
    var run struct {
        Data execution.View `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &run) != nil || run.Data.Status != "succeeded" || strings.Contains(string(out), file) {
        t.Fatalf("run did not read the shared inputs privately: exit=%d %s", code, out)
    }
    logs := runCLI(t, project, "logs", run.Data.ID, "--json")
    if logs.Log == nil || logs.Log.Text != "read uploaded input and retained sibling\n" {
        t.Fatalf("unexpected workload log: %+v", logs.Log)
    }
}

func TestRound2WaitFailFastAndStopTag(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    const tag = "round2-batch"
    sibling := runCLI(t, project, "run", "--tag", tag, "--json", "--", "/bin/sh", "-c",
        `echo ready >ready; exec /bin/sleep 60`)
    waitRunFile(t, f, sibling, "work/ready")
    failing := runCLI(t, project, "run", "--tag", tag, "--json", "--", "/bin/sh", "-c",
        `while [ ! -f fail ]; do sleep .05; done; printf 'round2 failure\n'; exit 7`)

    // Set a tighter process deadline than Loaf's watch timeout. The sibling
    // cannot finish on its own within either budget.
    ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
    defer cancel()
    cmd := stopCLICommand(ctx, project, "wait", "--tag", tag, "--fail-fast", "--timeout", "30s", "--json")
    f.shell(`touch "$1/runs/$2/work/fail"`, failing.RemoteDir, failing.ID)
    out, err := cmd.Output()
    var waited struct {
        OK   bool                 `json:"ok"`
        Data execution.WaitResult `json:"data"`
    }
    if err != nil || json.Unmarshal(out, &waited) != nil || !waited.OK ||
        !waited.Data.FailedFast || waited.Data.TimedOut || waited.Data.Selected != 2 ||
        waited.Data.Completed != 1 || waited.Data.Pending != 1 || len(waited.Data.Runs) != 2 {
        t.Fatalf("wait did not return promptly on the first failure: %v %s", err, out)
    }
    if !slices.ContainsFunc(waited.Data.Runs, func(row execution.View) bool {
        return row.ID == failing.ID && row.Status == "failed" && row.ExitCode != nil && *row.ExitCode == 7
    }) {
        t.Fatalf("wait lost the triggering failure: %s", out)
    }
    if live := runCLI(t, project, "status", sibling.ID, "--json"); live.Status != "running" {
        t.Fatalf("fail-fast changed the sibling run: %+v", live)
    }

    code, out := cli(t, project, "stop", "--tag", tag, "--grace", "100ms", "--json")
    var stopped struct {
        OK   bool             `json:"ok"`
        Data client.StopBatch `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &stopped) != nil || !stopped.OK || stopped.Data.Selected != 2 ||
        stopped.Data.Stopped != 1 || stopped.Data.AlreadyTerminal != 1 || stopped.Data.Failed != 0 || len(stopped.Data.Runs) != 2 {
        t.Fatalf("stop tag batch counts: exit=%d %s", code, out)
    }
    rows := make(map[string]client.StopRow)
    for _, row := range stopped.Data.Runs {
        rows[row.Result.ID] = row
    }
    if rows[sibling.ID].Outcome != "stopped" || rows[sibling.ID].Result.Status != "stopped" ||
        rows[failing.ID].Outcome != "already_terminal" || rows[failing.ID].Result.Status != "failed" {
        t.Fatalf("stop tag per-run outcomes: %s", out)
    }
}

func TestRound2CheckSummaryAndRunnerReuse(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    // Supply one GPU to both the shell and runner probes on this CPU fixture,
    // and record successful decompressions without replacing gzip's behavior.
    command(t, "docker", "exec", f.id, "sh", "-ec", `
cat >/usr/bin/nvidia-smi <<'EOF'
#!/bin/sh
case "$1" in
    --version) echo 'nvidia-smi fixture' ;;
    --query-gpu=name,driver_version,memory.total) echo 'Fixture GPU, 555.0, 8192 MiB' ;;
    --query-gpu=index,name,memory.total,memory.used,utilization.gpu) echo '0, Fixture GPU, 8192, 256, 12' ;;
    --query-gpu=index,uuid,name,memory.total,memory.used,memory.free,utilization.gpu) echo '0, GPU-fixture, Fixture GPU, 8192, 256, 7936, 12' ;;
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
            Health *wire.MachineHealth   `json:"health"`
        } `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &checked) != nil || checked.Data.Runner == nil ||
        checked.Data.Runner.Version != wire.Version || checked.Data.Runner.Bytes <= 0 ||
        checked.Data.Report.Resources == nil || len(checked.Data.Report.Resources.GPUs) != 1 ||
        checked.Data.Health == nil || len(checked.Data.Health.GPUs) != 1 ||
        checked.Data.Health.GPUs[0].Processes != 1 {
        t.Fatalf("fresh runner deployment and health observations: exit=%d %s", code, out)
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
    for _, line := range []string{"CPU logical processors:", "Memory:", "Remote disk:", "GPU 0: Fixture GPU (256 / 8192 MiB used, 12% util, 1 proc)"} {
        if strings.Count("\n"+string(summary), "\n"+line) != 1 {
            t.Fatalf("expected one %q in check summary:\n%s", line, summary)
        }
    }
    if strings.Contains(string(summary), "\nAvailable disk:") || strings.Count(string(summary), "\nGPU 0:") != 1 {
        t.Fatalf("duplicate shell/runner observations:\n%s", summary)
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
}
