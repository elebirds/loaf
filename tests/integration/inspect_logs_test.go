package integration

import (
    "bytes"
    "context"
    "encoding/json"
    "os"
    "path/filepath"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/i18n"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/db"
    "github.com/elebirds/loaf/internal/state/local"
    "github.com/elebirds/loaf/internal/wire"
)

func TestInspectNamesTraceAndLogsFollow(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    const lastLine = "\x00\x1b[31mfixture-body\x1b[0m FATAL: synthetic CUDA OOM marker\n"
    const expected = "first 中文\n" + lastLine
    code, out := cli(t, project, "run", "--name", "seed A 中文", "--tag", "ab", "--tag", "seed1", "--trace", "--json", "--", "/bin/sh", "-c", `printf 'first 中文\n\000\033[31mfixture-body\033[0m FATAL: synthetic CUDA OOM marker\n'; exit 7`)
    var accepted struct {
        Data  execution.View   `json:"data"`
        Trace *ssh.TraceReport `json:"trace"`
    }
    if code != 0 || json.Unmarshal(out, &accepted) != nil || accepted.Data.Name != "seed A 中文" || accepted.Data.Version != wire.Version || accepted.Data.Submission != "submitted" || accepted.Trace == nil || len(accepted.Trace.Stages) == 0 {
        t.Fatal(code, string(out))
    }
    code, out = cli(t, project, "wait", accepted.Data.ID, "--timeout", "10s", "--json")
    var waited struct {
        Data execution.WaitResult `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &waited) != nil || len(waited.Data.Runs) != 1 {
        t.Fatalf("wait failed: code=%d out=%s", code, string(out))
    }
    waitedRun := waited.Data.Runs[0]
    if waitedRun.Status != "failed" || waitedRun.ExitCode == nil || *waitedRun.ExitCode != 7 || !strings.Contains(waitedRun.LogTail, "FATAL: synthetic CUDA OOM marker") {
        t.Fatalf("wait --json did not auto-inline failure log_tail: %+v", waitedRun)
    }

    statusView := runCLI(t, project, "status", accepted.Data.ID, "--refresh", "--json")
    if statusView.Status != "failed" || !strings.Contains(statusView.LogTail, "FATAL: synthetic CUDA OOM marker") {
        t.Fatalf("status --refresh --json did not auto-inline failure log_tail: %+v", statusView)
    }

    for _, args := range [][]string{{"inspect", accepted.Data.ID, "--json"}, {"status", accepted.Data.ID, "--local", "--json"}, {"status", "--name", "seed A 中文", "--tag", "ab", "--tag", "seed1", "--limit", "1", "--json"}} {
        if code, out := cli(t, project, args...); code != 0 || !bytes.Contains(out, []byte(accepted.Data.ID)) || !bytes.Contains(out, []byte("seed A 中文")) {
            t.Fatal(code, string(out))
        }
    }
    tailView := runCLI(t, project, "logs", accepted.Data.ID, "-n", "1", "--json")
    if tailView.Log == nil || tailView.Log.Text != lastLine {
        t.Fatal("tail did not limit to last line", tailView)
    }
    ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
    defer cancel()
    cmd := stopCLICommand(ctx, project, "logs", accepted.Data.ID, "-f", "--json")
    var stderr bytes.Buffer
    cmd.Stderr = &stderr
    streamed, err := cmd.Output()
    if err != nil || stderr.Len() != 0 {
        t.Fatal(string(streamed), stderr.String(), err)
    }
    decoder := json.NewDecoder(bytes.NewReader(streamed))
    ends := 0
    text := ""
    for decoder.More() {
        var event struct {
            Data struct {
                Type string         `json:"type"`
                Run  execution.View `json:"run"`
            } `json:"data"`
        }
        if err := decoder.Decode(&event); err != nil {
            t.Fatal(err)
        }
        if event.Data.Type == "end" {
            ends++
        }
        if event.Data.Run.Log != nil {
            text += event.Data.Run.Log.Text
        }
    }
    if ends != 1 || text != expected {
        t.Fatal("follow stream lost or duplicated text", ends, text, string(streamed))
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

    // A different current alias must not redirect the saved log binding.
    for _, args := range [][]string{{"machine", "add", "other", "--ssh", "ssh -p 1 researcher@127.0.0.1", "--json"}, {"machine", "use", "other", "--json"}} {
        if code, out := cli(t, project, args...); code != 0 {
            t.Fatal(code, string(out))
        }
    }
    for _, language := range []string{"en", "zh-Hans"} {
        ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
        cmd := stopCLICommand(ctx, project, "logs", accepted.Data.ID, "-f", "--lang", language)
        var stderr bytes.Buffer
        cmd.Stderr = &stderr
        out, err := cmd.Output()
        cancel()
        l, _ := i18n.New(language, nil)
        if err != nil || string(out) != expected || !strings.Contains(stderr.String(), accepted.Data.ID) || strings.Contains(stderr.String(), "fixture-body") || strings.Count(stderr.String(), l.Text("ux_e_follow_done")) != 1 || !strings.Contains(stderr.String(), l.Text("run_exit", map[string]any{"Value": 7})) {
            t.Fatal(err, string(out), stderr.String())
        }
    }

    // Removing the alias cannot remove offline access or reinterpret binding.
    if code, out := cli(t, project, "machine", "remove", "lab", "--json"); code != 0 {
        t.Fatal(string(out))
    }
    if code, out := cli(t, project, "inspect", accepted.Data.ID, "--json"); code != 0 || !bytes.Contains(out, []byte(`"source":"local"`)) {
        t.Fatal(code, string(out))
    }
    state := local.New(filepath.Join(project, "state", "loaf"))
    database, err := db.Open(ctx, state.Path, false)
    if err != nil {
        t.Fatal(err)
    }
    defer database.Close()
    var locator []byte
    err = database.QueryRow("SELECT data FROM runs WHERE id=?", accepted.Data.ID).Scan(&locator)
    if err != nil || strings.Contains(string(locator), "seed A 中文") {
        t.Fatal(string(locator), err)
    }
}
