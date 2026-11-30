package cli

import (
    "context"
    "encoding/json"
    "fmt"
    "os"
    "path/filepath"
    "strings"
    "sync"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/config"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

type psRemote struct {
    *runRemote
    mu       sync.Mutex
    statuses map[string]string
    calls    int
}

func (r *psRemote) Observe(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (wire.Observation, error) {
    r.mu.Lock()
    r.calls++
    r.mu.Unlock()
    result, err := r.runRemote.Observe(ctx, target, runner, req, batch)
    if result.Record != nil {
        result.Record.Status = r.statuses[req.RunID]
    }
    return result, err
}

func psFixture(t *testing.T) (testOptions, *psRemote, []task.RunRef) {
    t.Helper()
    o, remote := runFixture(t)
    root, _, err := config.Discover(context.Background(), o.CWD)
    if err != nil {
        t.Fatal(err)
    }
    project, err := o.State.Existing(root)
    if err != nil {
        t.Fatal(err)
    }
    observer := &psRemote{runRemote: remote, statuses: map[string]string{}}
    o.Runs.Remote = observer
    refs := []task.RunRef{}
    now := time.Date(2026, 10, 21, 10, 0, 0, 0, time.UTC)
    for i, status := range []string{"running", "failed", "succeeded", "failed"} {
        attempted := now.Add(-time.Duration(i) * time.Hour)
        // Distinct saved roots let the fixture exercise per-run SSH failures.
        ref := task.RunRef{Outputs: []string{"outputs"}, ID: fmt.Sprintf("r_%024d", i), ProjectID: project.ID, Target: "lab", Connection: config.Target{Destination: "original", RemoteBase: "~/projects"}, RemoteDir: fmt.Sprintf("/remote/project-%d", i), Runner: "/runner", Version: wire.Version, CreatedAt: attempted.Add(-time.Minute), AttemptedAt: &attempted, Submission: "submitted"}
        if i == 3 {
            ref.Target = "retired"
        }
        if err := o.State.SaveRun(context.Background(), ref); err != nil {
            t.Fatal(err)
        }
        observer.statuses[ref.ID] = status
        refs = append(refs, ref)
    }
    return o, observer, refs
}

func psResult(t *testing.T, o testOptions, args ...string) (int, execution.History) {
    t.Helper()
    code, out, stderr := run(t, o, append(args, "--json")...)
    var response struct {
        Data execution.History `json:"data"`
    }
    if err := json.Unmarshal([]byte(out), &response); err != nil || stderr != "" {
        t.Fatal(code, out, stderr, err)
    }
    return code, response.Data
}

func TestPSFiltersBoundedHistoryAndSavedAliases(t *testing.T) {
    o, remote, refs := psFixture(t)
    code, list := psResult(t, o, "status", "--status", "failed", "--status", "succeeded", "--limit", "2")
    if code != 0 || list.Examined != 2 || list.Matched != 1 || !list.Truncated || list.Total != 4 || len(list.Runs) != 1 || list.Runs[0].ID != refs[1].ID || remote.calls != 2 {
        t.Fatal(code, list, remote.calls)
    }
    code, list = psResult(t, o, "status", "--since", "2026-10-21T16:00:00+08:00", "--until", "2026-10-21T17:00:00+08:00", "--status", "failed", "--status", "succeeded")
    if code != 0 || list.Eligible != 2 || list.Matched != 2 || list.Truncated || list.Filters.Since == nil || list.Filters.Since.Location() != time.UTC || list.Runs[0].ID != refs[1].ID || list.Runs[1].ID != refs[2].ID {
        t.Fatal(code, list)
    }
    for _, args := range [][]string{{"status", "--target", "retired"}, {"--target", "retired", "status"}} {
        code, list = psResult(t, o, args...)
        if code != 0 || list.Eligible != 1 || list.Matched != 1 || list.Runs[0].ID != refs[3].ID {
            t.Fatal(code, list)
        }
    }
    remote.failID = refs[0].ID
    code, list = psResult(t, o, "status", "--status", "failed")
    if code != 1 || list.Unresolved != 1 || list.Matched != 2 || len(list.Runs) != 3 || list.Runs[0].QueryError != "SSH_FAILED" || list.Runs[0].Status != "unknown" {
        t.Fatal(code, list)
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, "--lang", lang, "status", "--help")
        if code != 0 || stderr != "" || !strings.Contains(out, "--status") || !strings.Contains(out, "--target") || !strings.Contains(out, "RFC3339") {
            t.Fatal(code, out, stderr)
        }
        code, out, stderr = run(t, o, "--lang", lang, "status", "--since", "2027-01-01T00:00:00Z")
        if code != 0 || stderr != "" || out == "" || strings.Contains(out, "<no value>") {
            t.Fatal(code, out, stderr)
        }
    }
}

func TestPSPreferencesAndInvalidCombinations(t *testing.T) {
    o, _, refs := psFixture(t)
    data, err := os.ReadFile(o.Config.ConfigFile)
    if err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(o.Config.ConfigFile, append(data, []byte("\n[status]\nlimit = 3\n")...), 0600); err != nil {
        t.Fatal(err)
    }
    if code, list := psResult(t, o, "status"); code != 0 || list.Examined != 3 || list.Limit != 3 {
        t.Fatal(code, list)
    }
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("[status]\nlimit = 1\n"), 0600); err != nil {
        t.Fatal(err)
    }
    if code, list := psResult(t, o, "status"); code != 0 || list.Examined != 1 || list.Limit != 1 {
        t.Fatal(code, list)
    }
    if code, list := psResult(t, o, "status", "--limit", "2"); code != 0 || list.Examined != 2 || list.Limit != 2 {
        t.Fatal(code, list)
    }
    for _, args := range [][]string{
        {"status", "--limit", "0"}, {"status", "--status", "complete"}, {"status", "--status", "failed,succeeded"},
        {"status", "--since", "2026-10-21"}, {"status", "--since", ""}, {"status", "--until", "yesterday"},
        {"status", "--since", "2026-10-22T00:00:00Z", "--until", "2026-10-21T00:00:00Z"},
        {"status", "--target", ""}, {"status", "--wait", "1s"},
    } {
        for _, lang := range []string{"en", "zh-Hans"} {
            code, out, stderr := run(t, o, append([]string{"--lang", lang, "--json"}, args...)...)
            if code != 2 || stderr != "" || !json.Valid([]byte(out)) || !strings.Contains(out, `"code":"BAD_CONFIG"`) {
                t.Fatal(args, code, out, stderr)
            }
        }
    }
    for _, flag := range []string{"--status=failed", "--since=2026-10-21T00:00:00Z", "--until=2026-10-21T00:00:00Z", "--target=lab", "--limit=1"} {
        if code, out, stderr := run(t, o, "status", refs[0].ID, flag, "--json"); code != 2 || stderr != "" || !json.Valid([]byte(out)) {
            t.Fatal(flag, code, out, stderr)
        }
    }
    // Configured list limits do not prevent an explicit bound-run observation.
    if code, out, stderr := run(t, o, "status", refs[0].ID, "--json"); code != 0 || stderr != "" || !strings.Contains(out, refs[0].ID) {
        t.Fatal(code, out, stderr)
    }
}
