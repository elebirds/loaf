package integration

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "os"
    "os/exec"
    "path/filepath"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/queue"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/wire"
)

// The two candidates use distinct software identities and the same supported
// first-release formats. Once 1.0 ships, OLD_BIN is its actual release artifact.
func compatibilityCLI(t *testing.T, binary, project string, args ...string) (int, []byte) {
    t.Helper()
    ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
    defer cancel()
    cmd := exec.CommandContext(ctx, binary, args...)
    cmd.Dir = project
    cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+filepath.Join(project, "config"), "XDG_STATE_HOME="+filepath.Join(project, "state"), "LOAF_LANG=en")
    var diagnostic bytes.Buffer
    cmd.Stderr = &diagnostic
    out, err := cmd.Output()
    code := 0
    if err != nil {
        var exited *exec.ExitError
        if !errors.As(err, &exited) || ctx.Err() != nil {
            t.Fatal(args, err, string(out), diagnostic.String())
        }
        code = exited.ExitCode()
    }
    if diagnostic.Len() != 0 {
        t.Fatal("JSON invocation emitted diagnostics", args, diagnostic.String())
    }
    return code, out
}

func compatibilityData[T any](t *testing.T, binary, project string, want int, args ...string) T {
    t.Helper()
    code, out := compatibilityCLI(t, binary, project, args...)
    var result struct {
        Data T `json:"data"`
    }
    if code != want || json.Unmarshal(out, &result) != nil {
        t.Fatalf("%s %v: exit=%d want=%d %s", filepath.Base(binary), args, code, want, out)
    }
    return result.Data
}

func compatibilityProject(t *testing.T, f *fixture, binary string) string {
    t.Helper()
    project := t.TempDir()
    for _, args := range [][]string{{"machine", "add", "lab", "--ssh", "ssh -F " + ssh.Quote(f.config) + " fixture", "--json"}, {"machine", "use", "lab", "--json"}} {
        compatibilityData[any](t, binary, project, 0, args...)
    }
    sourceFile(t, project, "loaf.toml", "[outputs]\npaths=['outputs']\n")
    return project
}

func TestPackagedV1Compatibility(t *testing.T) {
    old := os.Getenv("LOAF_COMPAT_OLD_BIN")
    current := os.Getenv("LOAF_BIN")
    if os.Getenv("LOAF_INTEGRATION") != "1" || old == "" {
        t.Skip("set LOAF_COMPAT_OLD_BIN to the v1.0.0 candidate/release and run scripts/integration.sh with the newer candidate")
    }
    type identity struct {
        Version string `json:"version"`
    }
    versionDir := t.TempDir()
    before := compatibilityData[identity](t, old, versionDir, 0, "version", "--json")
    after := compatibilityData[identity](t, current, versionDir, 0, "version", "--json")
    if before.Version != "v1.0.0" || !wire.StableV1(after.Version) || before.Version == after.Version || after.Version != wire.Version {
        t.Fatal("requires distinct formal 1.x artifacts", before, after, wire.Version)
    }
    f := newFixture(t)
    project := compatibilityProject(t, f, old)

    t.Run("run-logs-stop-clean", func(t *testing.T) {
        started := compatibilityData[execution.View](t, old, project, 0, "run", "--json", "--", "/bin/sh", "-c", `mkdir -p outputs; printf 'before-upgrade\n'; printf original >outputs/result.txt; printf ready >ready; while [ ! -f release ]; do sleep .03; done; printf 'after-upgrade\n'`)
        waitRunFile(t, f, started, "work/ready")
        logs := compatibilityData[execution.View](t, old, project, 0, "logs", started.ID, "--json")
        if logs.Log == nil || !strings.Contains(logs.Log.Text, "before-upgrade") {
            t.Fatal(logs)
        }
        supervisor := f.remoteSQL(started.RemoteDir, "SELECT supervisor_pid FROM runs WHERE run_id='"+started.ID+"'")
        inspected := compatibilityData[execution.LocalDetails](t, current, project, 0, "status", started.ID, "--local", "--json")
        live := compatibilityData[execution.View](t, current, project, 0, "status", started.ID, "--json")
        if !inspected.Compatible || inspected.Version != before.Version || inspected.ClientVersion != after.Version || live.Version != before.Version || live.ID != started.ID {
            t.Fatal(inspected, live)
        }
        if got := f.remoteSQL(started.RemoteDir, "SELECT supervisor_pid FROM runs WHERE run_id='"+started.ID+"'"); got != supervisor {
            t.Fatal("client update replaced the Supervisor", supervisor, got)
        }
        f.shell(`touch "$1/runs/$2/work/release"`, started.RemoteDir, started.ID)
        code, stream := compatibilityCLI(t, current, project, "logs", started.ID, "-f", "--json")
        if code != 0 {
            t.Fatal(code, string(stream))
        }
        decoder := json.NewDecoder(bytes.NewReader(stream))
        text, ends := "", 0
        for decoder.More() {
            var item struct {
                Data struct {
                    Type string         `json:"type"`
                    Run  execution.View `json:"run"`
                } `json:"data"`
            }
            if err := decoder.Decode(&item); err != nil || item.Data.Run.Version != before.Version {
                t.Fatal(item, err)
            }
            if item.Data.Run.Log != nil {
                text += item.Data.Run.Log.Text
            }
            if item.Data.Type == "end" {
                ends++
            }
        }
        if ends != 1 || !strings.Contains(text, "before-upgrade\n") || !strings.Contains(text, "after-upgrade\n") {
            t.Fatal("follow stream lost bytes across version boundary", ends, text, string(stream))
        }
        pulled := compatibilityData[sources.PullResult](t, current, project, 0, "pull", started.ID, "--json")
        if data, err := os.ReadFile(filepath.Join(pulled.Destination, "outputs", "result.txt")); err != nil || string(data) != "original" {
            t.Fatal(string(data), err)
        }
        compatibilityData[any](t, current, project, 0, "clean", started.ID, "--yes", "--json")
        kept := compatibilityData[execution.LocalDetails](t, current, project, 0, "status", started.ID, "--local", "--json")
        if kept.Version != before.Version || kept.CleanedAt == nil {
            t.Fatal("cleanup lost old origin or completion", kept)
        }
        stopping := compatibilityData[execution.View](t, old, project, 0, "run", "--json", "--", "/bin/sh", "-c", `printf ready >ready; while :; do sleep .05; done`)
        waitRunFile(t, f, stopping, "work/ready")
        stopped := compatibilityData[execution.View](t, current, project, 0, "stop", stopping.ID, "--grace", "1s", "--json")
        if stopped.ID != stopping.ID || stopped.Version != before.Version || stopped.Status != "stopped" {
            t.Fatal(stopped)
        }

        // Real copy failure leaves an old preparation, not an executed Run.
        // Unified clean fences and removes the unstarted preparation.
        sourceFile(t, project, "loaf.toml", "[sync]\nmode='update'\n[outputs]\npaths=['outputs']\n")
        compatibilityData[any](t, old, project, 0, "sync", "--json")
        f.shell(`touch "$1/cache/zz-v1-unreadable"; chmod 000 "$1/cache/zz-v1-unreadable"`, stopping.RemoteDir)
        prepared := compatibilityData[execution.View](t, old, project, 1, "run", "--json", "--", "/bin/true")
        if prepared.ID == "" || prepared.Submission != "preparing" || prepared.Version != before.Version {
            t.Fatal(prepared)
        }
        compatibilityData[client.CleanBatch](t, current, project, 0, "clean", prepared.ID, "--dry-run", "--json")
        cleaned := compatibilityData[client.CleanBatch](t, current, project, 0, "clean", prepared.ID, "--yes", "--json")
        if len(cleaned.Runs) != 1 || !cleaned.Runs[0].Cleaned || cleaned.Runs[0].Run.Version != before.Version {
            t.Fatal(cleaned)
        }
        fenced := compatibilityData[execution.LocalDetails](t, current, project, 0, "status", prepared.ID, "--local", "--json")
        if fenced.Version != before.Version || fenced.CleanedAt == nil {
            t.Fatal("unified clean lost old preparation origin", fenced)
        }
        f.shell(`chmod 600 "$1/cache/zz-v1-unreadable"; rm "$1/cache/zz-v1-unreadable"`, stopping.RemoteDir)
    })

    t.Run("old-coordinator-new-admission", func(t *testing.T) {
        firstProject := compatibilityProject(t, f, old)
        secondProject := compatibilityProject(t, f, current)
        enabled := compatibilityData[queue.Result](t, old, firstProject, 0, "queue", "enable", "--slots", "1", "--json")
        if enabled.Status == nil || !enabled.Status.CoordinatorRunning {
            t.Fatal(enabled)
        }
        coordinator := f.shell(`pgrep -f "^/home/researcher/.local/share/loaf/bin/$1/loaf-runner __coordinate "`, before.Version)
        first := compatibilityData[execution.View](t, old, firstProject, 0, "run", "--queue", "--json", "--", "/bin/sh", "-c", `mkdir -p outputs; while [ ! -f /tmp/loaf-v1-queue-release ]; do sleep .03; done; printf old >outputs/result.txt`)
        if first.Queue == nil || first.QueueRequestID == "" {
            t.Fatal(first)
        }
        sourceFile(t, secondProject, "input.txt", "frozen-new-input")
        second := compatibilityData[execution.View](t, current, secondProject, 0, "run", "--queue", "--json", "--", "/bin/sh", "-c", `mkdir -p outputs; cat input.txt >outputs/result.txt`)
        if second.Queue == nil || second.Queue.TargetID != first.Queue.TargetID || second.Queue.Sequence <= first.Queue.Sequence {
            t.Fatal("upgrade created a second capacity ledger", first, second)
        }
        waiting := compatibilityData[execution.View](t, current, secondProject, 0, "status", second.ID, "--json")
        if waiting.Queue == nil || waiting.Queue.State != "queued" {
            t.Fatal("new submission bypassed old Coordinator capacity", waiting)
        }
        sourceFile(t, secondProject, "input.txt", "later-edit")
        compatibilityData[any](t, current, secondProject, 0, "sync", "--json")
        canceled := compatibilityData[execution.View](t, old, firstProject, 0, "run", "--queue", "--json", "--", "/bin/true")
        if canceled.Queue == nil {
            t.Fatal(canceled)
        }
        stopped := compatibilityData[execution.View](t, current, firstProject, 0, "stop", canceled.ID, "--json")
        if stopped.Status != "stopped" || stopped.Reason != "QUEUE_CANCELED" {
            t.Fatal("unified stop did not cancel old queued run", stopped)
        }
        compatibilityData[any](t, current, firstProject, 0, "clean", canceled.ID, "--yes", "--json")
        f.shell(`touch /tmp/loaf-v1-queue-release`)
        wait(t, 20*time.Second, func() bool {
            result := compatibilityData[execution.View](t, current, secondProject, 0, "status", second.ID, "--json")
            return result.Status == "succeeded"
        })
        oldResult := compatibilityData[execution.View](t, current, firstProject, 0, "status", first.ID, "--json")
        if oldResult.ID != first.ID || oldResult.Status != "succeeded" {
            t.Fatal("upgrade replaced the original queued Run", oldResult)
        }
        pulled := compatibilityData[sources.PullResult](t, current, secondProject, 0, "pull", second.ID, "--json")
        if data, err := os.ReadFile(filepath.Join(pulled.Destination, "outputs", "result.txt")); err != nil || string(data) != "frozen-new-input" {
            t.Fatal("old Coordinator lost the new frozen input", string(data), err)
        }
        if got := f.shell(`pgrep -f "^/home/researcher/.local/share/loaf/bin/$1/loaf-runner __coordinate "`, before.Version); got != coordinator {
            t.Fatal("new client restarted the old Coordinator", coordinator, got)
        }
    })
}
