package integration

import (
    "bytes"
    "context"
    "encoding/json"
    "net/http"
    "net/http/httptest"
    "net/url"
    "os"
    "os/exec"
    "path/filepath"
    "reflect"
    "runtime"
    "strconv"
    "strings"
    "sync"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/autodl"
    commands "github.com/elebirds/loaf/internal/cli"
    application "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/credentials"
    "github.com/elebirds/loaf/internal/queue"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/state/local"
    "github.com/elebirds/loaf/internal/wire"
)

func TestV1SharedDirsSetupEnvAndWaitPullInternalSymlink(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    sourceFile(t, project, "loaf.toml", "shared_dirs = [\"data\", \".venv\"]\n[run]\nsetup = \"export FOO=bar\"\n[outputs]\npaths = [\"outputs\"]\n")

    first := runCLI(t, project, "run", "--wait", "10s", "--json", "--", "/bin/sh", "-c",
        `set -eu; printf 'FOO=%s|PY=%s\n' "$FOO" "$PYTHONUNBUFFERED"; printf 'persisted-across-runs' > data/cache.txt; printf 'venv-ok' > .venv/marker`)
    if first.Status != "succeeded" || first.Log == nil || !strings.Contains(first.Log.Text, "FOO=bar|PY=1") {
        t.Fatalf("first run failed setup/env/shared_dirs: %+v", first)
    }

    second := runCLI(t, project, "run", "--json", "--", "/bin/sh", "-c",
        `set -eu; test "$FOO" = bar; test "$PYTHONUNBUFFERED" = 1; test "$(cat data/cache.txt)" = persisted-across-runs; test "$(cat .venv/marker)" = venv-ok; mkdir -p outputs; printf 'symlink-target-payload' > outputs/real.txt; ln -s "$PWD/outputs/real.txt" outputs/abs_link; printf 'second-ok\n'`)

    code, out := cli(t, project, "wait", second.ID, "--pull", "--timeout", "15s", "--json")
    var waited struct {
        Data execution.WaitResult `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &waited) != nil || waited.Data.Completed != 1 || len(waited.Data.Runs) != 1 {
        t.Fatalf("wait --pull failed: code=%d out=%s", code, string(out))
    }
    runView := waited.Data.Runs[0]
    if runView.Status != "succeeded" || runView.Pull == nil || runView.Pull.Destination == "" {
        t.Fatalf("wait --pull missing pull summary: %+v", runView)
    }
    data, err := os.ReadFile(filepath.Join(runView.Pull.Destination, "outputs", "real.txt"))
    if err != nil || string(data) != "symlink-target-payload" {
        t.Fatalf("pulled file mismatch: %q %v", string(data), err)
    }

    // Inventory also accepts internal absolute symlinks inside work.
    code, out = cli(t, project, "outputs", second.ID, "--json")
    if code != 0 || !strings.Contains(string(out), `"outputs/abs_link"`) {
        t.Fatalf("outputs inventory rejected internal absolute symlink: code=%d out=%s", code, string(out))
    }

    // Escaping symlinks outside work remain rejected with UNSAFE_PATH.
    f.shell(`ln -s /etc/passwd "$1/runs/$2/work/outputs/escape"`, second.RemoteDir, second.ID)
    code, out = cli(t, project, "pull", second.ID, "--json")
    if code != 1 || !bytes.Contains(out, []byte(`"code":"UNSAFE_PATH"`)) {
        t.Fatalf("escaping symlink was not rejected: code=%d out=%s", code, string(out))
    }
}

func TestV1FailureRunAutoInlinesLogTail(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)

    started := runCLI(t, project, "run", "--json", "--", "/bin/sh", "-c",
        `printf 'step 1 ok\nstep 2 ok\nFATAL: synthetic CUDA OOM marker\n'; exit 13`)

    code, out := cli(t, project, "wait", started.ID, "--timeout", "10s", "--json")
    var waited struct {
        Data execution.WaitResult `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &waited) != nil || len(waited.Data.Runs) != 1 {
        t.Fatalf("wait failed: code=%d out=%s", code, string(out))
    }
    waitedRun := waited.Data.Runs[0]
    if waitedRun.Status != "failed" || waitedRun.ExitCode == nil || *waitedRun.ExitCode != 13 || !strings.Contains(waitedRun.LogTail, "FATAL: synthetic CUDA OOM marker") {
        t.Fatalf("wait --json did not auto-inline failure log_tail: %+v", waitedRun)
    }

    statusView := runCLI(t, project, "status", started.ID, "--refresh", "--json")
    if statusView.Status != "failed" || !strings.Contains(statusView.LogTail, "FATAL: synthetic CUDA OOM marker") {
        t.Fatalf("status --refresh --json did not auto-inline failure log_tail: %+v", statusView)
    }

    // A second failing run observed directly via status --json (first live observation, no --refresh).
    second := runCLI(t, project, "run", "--json", "--", "/bin/sh", "-c",
        `printf 'second run failed\nFATAL: direct status marker\n'; exit 9`)
    wait(t, 10*time.Second, func() bool {
        view := runCLI(t, project, "status", second.ID, "--json")
        if view.Status != "failed" {
            return false
        }
        if !strings.Contains(view.LogTail, "FATAL: direct status marker") {
            t.Fatalf("status --json did not auto-inline failure log_tail: %+v", view)
        }
        return true
    })

    // List-mode status --refresh bypasses terminal cache and returns fresh failure log_tail.
    code, out = cli(t, project, "status", "--status", "failed", "--refresh", "--json")
    var history struct {
        Data execution.History `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &history) != nil || len(history.Data.Runs) != 2 {
        t.Fatalf("status list --refresh --json failed: code=%d out=%s", code, string(out))
    }
    for _, r := range history.Data.Runs {
        if r.LogTail == "" {
            t.Fatalf("status list --refresh --json missing log_tail for failed run %s: %+v", r.ID, r)
        }
    }
}

func TestV1SyncGuardrailsLoafTomlExclusionAndNegation(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    remoteRoot := "/home/researcher/v1-sync-guardrails"
    sourceFile(t, project, "loaf.toml", "remote_dir = '"+remoteRoot+"'\n[sync]\nmode = 'mirror'\nexclude = ['*.bin', '!keep.bin']\n")
    sourceFile(t, project, "train.py", "print('ok')\n")
    sourceFile(t, project, "drop.bin", "should-be-excluded")
    sourceFile(t, project, "keep.bin", "negated-keep")
    sourceFile(t, project, ".env", "SECRET_KEY=never-synced")

    // Create a >50 MiB file to trigger the default SYNC_TOO_LARGE guardrail.
    hugePath := filepath.Join(project, "huge.dat")
    hugeFile, err := os.Create(hugePath)
    if err != nil {
        t.Fatal(err)
    }
    if err := hugeFile.Truncate(51 << 20); err != nil {
        hugeFile.Close()
        t.Fatal(err)
    }
    if err := hugeFile.Close(); err != nil {
        t.Fatal(err)
    }

    code, out := cli(t, project, "sync", "--json")
    if code != 1 || !bytes.Contains(out, []byte(`"code":"SYNC_TOO_LARGE"`)) || !bytes.Contains(out, []byte("huge.dat")) {
        t.Fatalf("large file was not rejected with SYNC_TOO_LARGE: code=%d out=%s", code, string(out))
    }
    f.shell(`test ! -e "$1"`, remoteRoot)

    code, out = cli(t, project, "sync", "--allow-large", "--json")
    if code != 0 {
        t.Fatalf("sync --allow-large failed: code=%d out=%s", code, string(out))
    }
    f.shell(`set -eu
test -f "$1/cache/train.py"
test "$(cat "$1/cache/keep.bin")" = negated-keep
test -f "$1/cache/huge.dat"
test ! -e "$1/cache/drop.bin"
test ! -e "$1/cache/loaf.toml"
test ! -e "$1/cache/.env"`, remoteRoot)
}

func TestV1UnifiedQueueWorkflowGPUSlotsStopAndClean(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)

    code, out := cli(t, project, "queue", "enable", "--slots", "2", "--gpus", "0,1", "--json")
    var enabled struct {
        Data queue.Result `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &enabled) != nil || enabled.Data.Status == nil || enabled.Data.Status.Slots != 2 || !reflect.DeepEqual(enabled.Data.Status.GPUs, []string{"0", "1"}) || !enabled.Data.Status.CoordinatorRunning {
        t.Fatalf("queue enable failed: code=%d out=%s", code, string(out))
    }

    if code, out := cli(t, project, "machine", "set", "lab", "--run-mode", "queue", "--json"); code != 0 {
        t.Fatalf("machine set --run-mode queue failed: code=%d out=%s", code, string(out))
    }

    // Run A uses the machine's queue default; Run B explicitly passes --queue.
    runA := runCLI(t, project, "run", "--json", "--", "/bin/sh", "-c",
        `printf 'GPU=%s\n' "$CUDA_VISIBLE_DEVICES"; printf ready > "$HOME/v1-q-a"; while [ ! -f "$HOME/v1-q-release" ]; do sleep .03; done`)
    runB := runCLI(t, project, "run", "--queue", "--json", "--", "/bin/sh", "-c",
        `printf 'GPU=%s\n' "$CUDA_VISIBLE_DEVICES"; printf ready > "$HOME/v1-q-b"; while [ ! -f "$HOME/v1-q-release" ]; do sleep .03; done`)
    if runA.QueueRequestID == "" || runB.QueueRequestID == "" {
        t.Fatalf("expected queued runs: A=%+v B=%+v", runA, runB)
    }

    wait(t, 15*time.Second, func() bool {
        return exec.Command("docker", "exec", f.id, "test", "-s", "/home/researcher/v1-q-a").Run() == nil &&
            exec.Command("docker", "exec", f.id, "test", "-s", "/home/researcher/v1-q-b").Run() == nil
    })

    // Run C must wait in the queue because both GPU slots are occupied.
    runC := runCLI(t, project, "run", "--queue", "--json", "--", "/bin/sh", "-c", `echo should-not-run`)
    if runC.QueueRequestID == "" {
        t.Fatalf("expected queued run C: %+v", runC)
    }

    code, out = cli(t, project, "queue", "list", "--json")
    var listed struct {
        Data queue.Result `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &listed) != nil || listed.Data.Status == nil || listed.Data.Status.Reserved != 2 || listed.Data.Status.Queued != 1 {
        t.Fatalf("queue list mismatch: code=%d out=%s", code, string(out))
    }
    foundC := false
    for _, req := range listed.Data.Requests {
        if req.RunID == runC.ID && req.State == "queued" {
            foundC = true
        }
    }
    if !foundC {
        t.Fatalf("run C not queued in queue list: %+v", listed.Data.Requests)
    }

    // Unified stop cancels the queued run without touching running slots.
    canceled := runCLI(t, project, "stop", runC.ID, "--json")
    if canceled.Status != "stopped" || canceled.Reason != "QUEUE_CANCELED" {
        t.Fatalf("unified stop did not cancel queued run: %+v", canceled)
    }

    // Unified clean removes the canceled queued run cleanly.
    code, out = cli(t, project, "clean", runC.ID, "--yes", "--json")
    var cleaned struct {
        Data application.CleanBatch `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &cleaned) != nil || len(cleaned.Data.Runs) != 1 || !cleaned.Data.Runs[0].Cleaned {
        t.Fatalf("unified clean failed for canceled queued run: code=%d out=%s", code, string(out))
    }

    // Release both active slots and verify distinct CUDA_VISIBLE_DEVICES assignments.
    f.shell(`touch "$HOME/v1-q-release"`)
    code, out = cli(t, project, "wait", runA.ID, runB.ID, "--timeout", "15s", "--json")
    var waited struct {
        Data execution.WaitResult `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &waited) != nil || waited.Data.Completed != 2 {
        t.Fatalf("wait for queued runs failed: code=%d out=%s", code, string(out))
    }
    seenGPUs := map[string]bool{}
    for _, id := range []string{runA.ID, runB.ID} {
        logs := runCLI(t, project, "logs", id, "--json")
        if logs.Log == nil {
            t.Fatalf("missing logs for %s: %+v", id, logs)
        }
        seenGPUs[strings.TrimSpace(logs.Log.Text)] = true
    }
    if !seenGPUs["GPU=0"] || !seenGPUs["GPU=1"] {
        t.Fatalf("expected distinct GPU slot assignments GPU=0 and GPU=1, got %v", seenGPUs)
    }

    // Unified clean also fences and removes an unstarted direct preparation.
    sourceFile(t, project, "loaf.toml", "[sync]\nmode = 'update'\n")
    if code, out := cli(t, project, "sync", "--json"); code != 0 {
        t.Fatalf("sync failed: code=%d out=%s", code, string(out))
    }
    f.shell(`touch "$1/cache/zz-unreadable"; chmod 000 "$1/cache/zz-unreadable"`, runA.RemoteDir)
    code, out = cli(t, project, "run", "--direct", "--json", "--", "/bin/true")
    var prep struct {
        Data execution.View `json:"data"`
    }
    if code != 1 || json.Unmarshal(out, &prep) != nil || prep.Data.ID == "" || prep.Data.Submission != "preparing" {
        t.Fatalf("expected unstarted preparation on copy failure: code=%d out=%s", code, string(out))
    }
    code, out = cli(t, project, "clean", prep.Data.ID, "--yes", "--json")
    if code != 0 || json.Unmarshal(out, &cleaned) != nil || len(cleaned.Data.Runs) != 1 || !cleaned.Data.Runs[0].Cleaned {
        t.Fatalf("unified clean failed on unstarted preparation: code=%d out=%s", code, string(out))
    }
    f.shell(`chmod 600 "$1/cache/zz-unreadable"; rm "$1/cache/zz-unreadable"`, runA.RemoteDir)
}

func TestV1MachineSSHConfigAndCheckHealth(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)

    code, out := cli(t, project, "machine", "ssh-config", "--json")
    var sshCfg struct {
        Data application.SSHConfigResult `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &sshCfg) != nil || sshCfg.Data.Targets != 1 || sshCfg.Data.Written || !strings.Contains(sshCfg.Data.Content, "Host lab") {
        t.Fatalf("machine ssh-config --json failed: code=%d out=%s", code, string(out))
    }

    // Exercise --write into an isolated HOME directory.
    isolatedHome := t.TempDir()
    writeCmd := exec.Command(os.Getenv("LOAF_BIN"), "machine", "ssh-config", "--write", "--json")
    writeCmd.Dir = project
    writeCmd.Env = append(os.Environ(),
        "HOME="+isolatedHome,
        "USERPROFILE="+isolatedHome,
        "XDG_CONFIG_HOME="+filepath.Join(project, "config"),
        "XDG_STATE_HOME="+filepath.Join(project, "state"),
        "LOAF_LANG=en",
    )
    var stderr bytes.Buffer
    writeCmd.Stderr = &stderr
    writeOut, err := writeCmd.Output()
    if err != nil || stderr.Len() != 0 {
        t.Fatalf("machine ssh-config --write failed: err=%v out=%s stderr=%s", err, string(writeOut), stderr.String())
    }
    var writtenCfg struct {
        Data application.SSHConfigResult `json:"data"`
    }
    if json.Unmarshal(writeOut, &writtenCfg) != nil || !writtenCfg.Data.Written || !writtenCfg.Data.IncludeAdded || writtenCfg.Data.Path == "" {
        t.Fatalf("unexpected ssh-config --write result: %s", string(writeOut))
    }
    snippet, err := os.ReadFile(writtenCfg.Data.Path)
    if err != nil || !strings.Contains(string(snippet), "Host lab") {
        t.Fatalf("written ssh config snippet invalid: %q %v", string(snippet), err)
    }
    if runtime.GOOS != "windows" {
        if info, err := os.Stat(writtenCfg.Data.Path); err != nil || info.Mode().Perm() != 0600 {
            t.Fatalf("ssh config snippet permissions: %v %v", info, err)
        }
    }
    mainConfig, err := os.ReadFile(filepath.Join(isolatedHome, ".ssh", "config"))
    if err != nil || !strings.Contains(string(mainConfig), "Include ") {
        t.Fatalf("missing Include directive in ~/.ssh/config: %q %v", string(mainConfig), err)
    }

    // Deploy runner via check --runner, then check --json returns live health metrics.
    if code, out := cli(t, project, "check", "--runner", "--timeout", "30s", "--json"); code != 0 {
        t.Fatalf("check --runner failed: code=%d out=%s", code, string(out))
    }
    code, out = cli(t, project, "check", "--json")
    var checked struct {
        Data struct {
            Health *wire.MachineHealth `json:"health"`
        } `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &checked) != nil || checked.Data.Health == nil || checked.Data.Health.FreeDiskGB <= 0 || checked.Data.Health.TotalDiskGB <= 0 || checked.Data.Health.TotalDiskGB < checked.Data.Health.FreeDiskGB {
        t.Fatalf("check --json missing valid health metrics: code=%d out=%s", code, string(out))
    }
}

type redirectTransport struct {
    target *url.URL
    base   http.RoundTripper
    t      *testing.T
}

func (rt redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
    if req.URL.Host != "www.autodl.com" {
        rt.t.Fatalf("unexpected AutoDL host: %s", req.URL.String())
    }
    clone := req.Clone(req.Context())
    clone.URL.Scheme = rt.target.Scheme
    clone.URL.Host = rt.target.Host
    clone.Host = rt.target.Host
    return rt.base.RoundTrip(clone)
}

func TestV1AutoDLPoolCloneReplaceReleaseAndNoGPUStart(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newSSHFixture(t, true)
    if err := os.WriteFile(f.known, nil, 0600); err != nil {
        t.Fatal(err)
    }
    // Force password auth through the packaged askpass entry point.
    cfgBytes, err := os.ReadFile(f.config)
    if err != nil {
        t.Fatal(err)
    }
    cfgBytes = bytes.ReplaceAll(cfgBytes, []byte(filepath.ToSlash(f.key)), []byte(filepath.ToSlash(filepath.Join(f.dir, "no-private-key"))))
    if err := os.WriteFile(f.config, cfgBytes, 0600); err != nil {
        t.Fatal(err)
    }

    var mu sync.Mutex
    createdMachine := ""
    clonedSource := ""
    powerOnPayloads := []map[string]any{}
    releasedIDs := []string{}
    statuses := map[string]string{}

    server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        mu.Lock()
        defer mu.Unlock()
        writeOK := func(data any) {
            w.Header().Set("Content-Type", "application/json")
            _ = json.NewEncoder(w).Encode(map[string]any{"code": "Success", "data": data})
        }
        switch {
        case strings.HasSuffix(r.URL.Path, "/login_failed/count"):
            writeOK(map[string]any{"sms_2fa": false, "pv": 0})
        case strings.HasSuffix(r.URL.Path, "/new_login"):
            writeOK(map[string]any{"ticket": "ticket-v1", "user": map[string]any{"uuid": "principal-v1", "username": "13800000000"}})
        case strings.HasSuffix(r.URL.Path, "/passport"):
            writeOK(map[string]string{"token": "mock-v1-token"})
        case r.URL.Path == "/api/v1/user/detail":
            writeOK(map[string]string{"uuid": "principal-v1", "username": "13800000000"})
        case strings.HasSuffix(r.URL.Path, "/user/machine/list"):
            // RTX 4090D is cheaper (1.50/hr) than RTX 4090 (2.40/hr); --pool tier order must still pick RTX 4090 first.
            writeOK(map[string]any{"list": []any{
                map[string]any{
                    "machine_id": "m-4090d", "gpu_name": "RTX 4090D", "gpu_idle_num": 1, "payg_price": 1500,
                    "gpu_memory": 24 << 30, "cpu_per_gpu": 8, "mem_per_gpu": 32 << 30, "max_instance_disk_size": 100 << 30,
                    "chip_corp": "nvidia", "cpu_arch": "x86", "highest_cuda_version": "13.2", "region_sign": "west-D", "max_data_disk_expand_size": 500 << 30,
                },
                map[string]any{
                    "machine_id": "m-4090", "gpu_name": "RTX 4090", "gpu_idle_num": 1, "payg_price": 2400,
                    "gpu_memory": 24 << 30, "cpu_per_gpu": 8, "mem_per_gpu": 32 << 30, "max_instance_disk_size": 100 << 30,
                    "chip_corp": "nvidia", "cpu_arch": "x86", "highest_cuda_version": "13.2", "region_sign": "west-D", "max_data_disk_expand_size": 500 << 30,
                },
            }})
        case strings.HasSuffix(r.URL.Path, "/order/price/preview"):
            var body map[string]any
            _ = json.NewDecoder(r.Body).Decode(&body)
            price := 2400
            if body["machine_id"] == "m-4090d" {
                price = 1500
            }
            writeOK(map[string]any{"discount_list": []any{
                map[string]any{"product_type": "instance", "origin_price": price, "total_reduction": 0},
                map[string]any{"product_type": "data_disk", "origin_price": 0, "total_reduction": 0},
            }})
        case strings.HasSuffix(r.URL.Path, "/create/payg"):
            var body struct {
                Info map[string]any `json:"instance_info"`
            }
            _ = json.NewDecoder(r.Body).Decode(&body)
            createdMachine, _ = body.Info["machine_id"].(string)
            statuses["inst-pool-1"] = "running"
            writeOK("inst-pool-1")
        case strings.HasSuffix(r.URL.Path, "/clone/payg"):
            var body struct {
                Source string         `json:"instance_uuid"`
                Info   map[string]any `json:"instance_info"`
            }
            _ = json.NewDecoder(r.Body).Decode(&body)
            clonedSource = body.Source
            statuses["inst-clone-2"] = "running"
            writeOK("inst-clone-2")
        case strings.HasSuffix(r.URL.Path, "/power_off"):
            var body map[string]any
            _ = json.NewDecoder(r.Body).Decode(&body)
            if id, ok := body["instance_uuid"].(string); ok {
                statuses[id] = "shutdown"
            }
            writeOK(nil)
        case strings.HasSuffix(r.URL.Path, "/power_on"):
            var body map[string]any
            _ = json.NewDecoder(r.Body).Decode(&body)
            powerOnPayloads = append(powerOnPayloads, body)
            if id, ok := body["instance_uuid"].(string); ok {
                statuses[id] = "running"
            }
            writeOK(nil)
        case strings.HasSuffix(r.URL.Path, "/release"):
            var body map[string]any
            _ = json.NewDecoder(r.Body).Decode(&body)
            if id, ok := body["instance_uuid"].(string); ok {
                releasedIDs = append(releasedIDs, id)
                delete(statuses, id)
            }
            writeOK(nil)
        case strings.HasSuffix(r.URL.Path, "/status"):
            id := r.URL.Query().Get("instance_uuid")
            st := statuses[id]
            if st == "" {
                st = "running"
            }
            writeOK(st)
        case strings.HasSuffix(r.URL.Path, "/image/all"):
            writeOK([]any{map[string]any{
                "label_name": "PyTorch",
                "children": []any{map[string]any{
                    "label_name": "2.8",
                    "children": []any{map[string]any{
                        "label_name": "3.12",
                        "children": []any{map[string]any{
                            "label_name": map[string]any{"uuid": "image-fixture", "v": "12.8", "chip_corp": "nvidia", "cpu_arch": "x86"},
                        }},
                    }},
                }},
            }})
        case strings.HasSuffix(r.URL.Path, "/snapshot"):
            writeOK(map[string]any{"image": map[string]string{
                "image_type": "public", "image_name": "image-fixture",
                "chip_corp": "nvidia", "cpu_arch": "x86", "cuda_version": "12.8",
            }})
        default:
            rows := []any{}
            for id, st := range statuses {
                row := map[string]any{
                    "uuid": id, "status": st,
                    "ssh_command": "ssh -p " + f.port + " researcher@127.0.0.1", "root_password": "loaf-fixture-password",
                    "region_sign": "west-D", "snapshot_gpu_alias_name": "RTX 4090", "req_gpu_amount": 1,
                    "expand_data_disk_size": int64(0),
                }
                if id == "inst-clone-2" {
                    row["additional_info"] = map[string]any{"copy_data_disk_after_clone_status": "Succeed"}
                }
                rows = append(rows, row)
            }
            writeOK(map[string]any{"list": rows, "result_total": len(rows)})
        }
    }))
    defer server.Close()

    serverURL, err := url.Parse(server.URL)
    if err != nil {
        t.Fatal(err)
    }
    project := t.TempDir()
    store := config.New(project, filepath.Join(project, "config"), filepath.Join(project, "state"))
    state := local.New(store.StateDir)
    t.Cleanup(func() { _ = state.Close() })
    auth := &cloud.Authentication{Files: credentials.File{Dir: filepath.Join(store.StateDir, "credentials")}}
    factory := autodl.Factory{
        HTTP: &http.Client{Transport: redirectTransport{target: serverURL, base: server.Client().Transport, t: t}},
    }
    auth.Authenticate = factory.Login
    factory.ReadSession = auth.Read
    factory.SaveSession = auth.UpdateSession

    f.client.AskpassExecutable = os.Getenv("LOAF_BIN")
    f.client.Resolve = func(ctx context.Context, target config.Target) (config.Target, string, error) {
        b := target.Cloud
        p, err := factory.Open(ctx, b.Ref.Account, b.Settings, b.Ref.Product)
        if err != nil {
            return config.Target{}, "", err
        }
        c, err := p.Connection(ctx, b.Ref)
        if err != nil {
            return config.Target{}, "", err
        }
        target.Cloud = nil
        target.Destination = c.User + "@" + c.Host
        target.Args = []string{"-F", f.config, "-p", strconv.Itoa(c.Port)}
        return target, c.Password, nil
    }

    deps := application.Dependencies{
        Config:     store,
        State:      state,
        Auth:       auth,
        Cloud:      &cloud.Service{Open: factory.Open, Receipts: cloud.Receipts{Dir: filepath.Dir(state.Path)}},
        Checker:    f.client,
        Operations: f.client,
        CWD:        project,
    }
    opts := commands.Options{Env: map[string]string{"LANG": "C"}, In: strings.NewReader("")}
    invoke := func(args ...string) []byte {
        t.Helper()
        settings, err := store.Load()
        opts.App = application.New(deps, settings)
        opts.Language, opts.InitError = settings.Language, err
        var out, diagnostic bytes.Buffer
        opts.Out, opts.Err = &out, &diagnostic
        code := commands.Execute(context.Background(), append(args, "--json"), opts)
        if code != 0 || diagnostic.Len() != 0 {
            t.Fatalf("%v: exit=%d out=%s err=%s", args, code, out.String(), diagnostic.String())
        }
        return out.Bytes()
    }

    opts.In = strings.NewReader("fixture-login-password\n")
    invoke("cloud", "login", "demo", "--username", "13800000000", "--password-stdin", "--credential-store", "file", "--default", "--product", "standard")
    opts.In = strings.NewReader("")

    // 1. --pool selects highest priority matching tier (RTX 4090 over cheaper RTX 4090D).
    invoke("cloud", "acquire", "gpu", "--pool", "RTX 4090<=2.6,RTX 4090D<=2.2", "--image", "image-fixture", "--ready-timeout", "0s", "-y")
    mu.Lock()
    gotMachine := createdMachine
    mu.Unlock()
    if gotMachine != "m-4090" {
        t.Fatalf("--pool did not honor tier priority: created machine=%q, want m-4090", gotMachine)
    }

    // 2. Stop and restart in --no-gpu mode (verifies payload:"non_gpu").
    invoke("cloud", "stop", "gpu", "-y")
    invoke("cloud", "start", "gpu", "--no-gpu", "-y")
    mu.Lock()
    gotPowerOn := append([]map[string]any(nil), powerOnPayloads...)
    mu.Unlock()
    if len(gotPowerOn) != 1 || gotPowerOn[0]["instance_uuid"] != "inst-pool-1" || gotPowerOn[0]["payload"] != "non_gpu" {
        t.Fatalf("cloud start --no-gpu sent wrong payload: %+v", gotPowerOn)
    }

    // 3. Stop, then clone with --clone-from gpu --replace --release-source.
    invoke("cloud", "stop", "gpu", "-y")
    invoke("cloud", "acquire", "gpu", "--clone-from", "gpu", "--replace", "--release-source", "--max-compute-hourly-price", "3.00", "--wait", "0s", "--ready-timeout", "0s", "-y")
    mu.Lock()
    gotCloneSrc := clonedSource
    gotReleased := append([]string(nil), releasedIDs...)
    mu.Unlock()
    if gotCloneSrc != "inst-pool-1" {
        t.Fatalf("clone source mismatch: %q", gotCloneSrc)
    }
    if !reflect.DeepEqual(gotReleased, []string{"inst-pool-1"}) {
        t.Fatalf("--release-source did not release original source: %v", gotReleased)
    }
    cfg, err := store.Load()
    if err != nil || cfg.Targets["gpu"].Cloud == nil || cfg.Targets["gpu"].Cloud.Ref.ID != "inst-clone-2" {
        t.Fatalf("--replace did not rebind gpu alias to cloned instance: %+v %v", cfg.Targets["gpu"], err)
    }

    // 4. cloud release -y releases the new cloned instance.
    invoke("cloud", "release", "gpu", "-y")
    mu.Lock()
    gotReleased = append([]string(nil), releasedIDs...)
    mu.Unlock()
    if !reflect.DeepEqual(gotReleased, []string{"inst-pool-1", "inst-clone-2"}) {
        t.Fatalf("cloud release -y did not release cloned instance: %v", gotReleased)
    }
}
