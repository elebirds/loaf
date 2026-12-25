package cli

import (
    "context"
    "encoding/json"
    "fmt"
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

func TestLocalHistoryLabelsQueuedAdmission(t *testing.T) {
    o, remote, refs := psFixture(t)
    ref := refs[0]
    ref.ID, ref.Submission, ref.QueueTargetID, ref.JobKey = "r_000000000000000000000010", "queued", "queue", "pilot"
    if err := o.State.SaveRun(t.Context(), ref); err != nil {
        t.Fatal(err)
    }
    for lang, want := range map[string]string{"en": "Admitted to queue", "zh-Hans": "已入队，尚未刷新"} {
        code, out, _ := run(t, o, "--lang", lang, "status")
        if code != 0 || !strings.Contains(out, "pilot  "+want) || remote.calls != 0 {
            t.Fatal(code, out)
        }
    }
}

func TestPSFiltersBoundedHistoryAndSavedAliases(t *testing.T) {
    o, remote, refs := psFixture(t)
    o.Runs = nil
    code, list := psResult(t, o, "status", "--limit", "2")
    if code != 0 || list.Source != "local" || !list.Truncated || list.Total != 4 || len(list.Runs) != 2 ||
        list.Runs[0].ID != refs[0].ID || list.Runs[0].Status != "unknown" || !list.Runs[0].ObservedAt.IsZero() || remote.calls != 0 {
        t.Fatal(code, list, remote.calls)
    }
    for _, args := range [][]string{{"status", "--target", "retired"}, {"--target", "retired", "status"}} {
        code, list = psResult(t, o, args...)
        if code != 0 || list.Total != 1 || len(list.Runs) != 1 || list.Runs[0].ID != refs[3].ID {
            t.Fatal(code, list)
        }
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, "--lang", lang, "status", "--help")
        if code != 0 || stderr != "" || strings.Contains(out, "--status") || !strings.Contains(out, "--target") {
            t.Fatal(code, out, stderr)
        }
        code, out, stderr = run(t, o, "--lang", lang, "status", "--target", "absent")
        if code != 0 || stderr != "" || out == "" || strings.Contains(out, "<no value>") {
            t.Fatal(code, out, stderr)
        }
    }
}

func TestPSPreferencesAndInvalidCombinations(t *testing.T) {
    o, _, refs := psFixture(t)
    if code, list := psResult(t, o, "status"); code != 0 || list.Limit != 20 {
        t.Fatal(code, list)
    }
    if code, list := psResult(t, o, "status", "--limit", "2"); code != 0 || len(list.Runs) != 2 || list.Limit != 2 {
        t.Fatal(code, list)
    }
    for _, args := range [][]string{
        {"status", "--limit", "0"}, {"status", "--status", "failed"}, {"status", "--refresh"}, {"status", "--local"}, {"status", refs[0].ID, "--local", "--refresh"},
        {"status", "--since", "2026-10-21T00:00:00Z"}, {"status", "--until", "2026-10-21T00:00:00Z"}, {"status", "--name", "x"},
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
