package cli

import (
    "context"
    "encoding/json"
    "os"
    "path/filepath"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/cloud"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

func TestNamedRunsAndLocalLabelFilters(t *testing.T) {
    o, remote := runFixture(t)
    o.Runs.Metadata = o.State
    code, out, stderr := run(t, o, "run", "--name", "中文 A", "--tag", "seed1", "--tag", "ab", "--tag", "seed1", "--json", "--", "python", "--name", "literal")
    var accepted struct {
        Data execution.View `json:"data"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &accepted) != nil || accepted.Data.Name != "中文 A" || len(accepted.Data.Tags) != 2 {
        t.Fatal(code, out, stderr)
    }
    if len(remote.req.Args) != 3 || remote.req.Args[1] != "--name" {
        t.Fatal(remote.req)
    }
    for _, local := range []bool{false, true} {
        args := []string{"status", "--name", "中文 A", "--tag", "ab", "--tag", "seed1", "--json"}
        if local {
            args = append(args, "--local")
        }
        code, out, stderr = run(t, o, args...)
        var list struct {
            Data execution.History `json:"data"`
        }
        if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &list) != nil || len(list.Data.Runs) != 1 || list.Data.Runs[0].ID != accepted.Data.ID {
            t.Fatal(code, out, stderr)
        }
        if local && (list.Data.Source != "local" || list.Data.Runs[0].Status != "unknown") {
            t.Fatal(out)
        }
    }
    if code, out, stderr := run(t, o, "status", "--local", "--tag", "absent", "--json"); code != 0 || stderr != "" || !strings.Contains(out, `"runs":[]`) {
        t.Fatal(code, out, stderr)
    }
}

func TestStatusByJobKeyUsesOneSavedRun(t *testing.T) {
    o, remote := runFixture(t)
    if code, out, stderr := run(t, o, "run", "--job-key", "pilot/1", "--json", "--", "train"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    id := remote.req.RunID
    if code, out, stderr := run(t, o, "run", "--json", "--", "other"); code != 0 || remote.req.RunID == id {
        t.Fatal(code, out, stderr)
    }
    code, out, stderr := run(t, o, "status", "--job-key", "pilot/1", "--json")
    var live struct{ Data execution.View }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &live) != nil || live.Data.ID != id || live.Data.Status != "failed" {
        t.Fatal(code, out, stderr)
    }
    for _, args := range [][]string{{"status", id, "--job-key", "pilot/1"}, {"status", "--job-key", "pilot/1", "--tag", "a"}, {"status", "--job-key="}} {
        if code, out, stderr := run(t, o, append(args, "--json")...); code != 2 || stderr != "" || !json.Valid([]byte(out)) {
            t.Fatal(args, code, out, stderr)
        }
    }
    o.Runs = nil
    code, local, stderr := run(t, o, "status", "--local", "--job-key", "pilot/1", "--json")
    var offline struct{ Data execution.LocalDetails }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(local), &offline) != nil || offline.Data.ID != id || offline.Data.Source != "local" {
        t.Fatal(code, local, stderr)
    }
    if code, out, stderr := run(t, o, "status", id, "--local", "--json"); code != 0 || stderr != "" || out != local {
        t.Fatal(code, out, stderr)
    }
    o.CWD = t.TempDir()
    if code, out, stderr := run(t, o, "status", "--local", "--job-key", "pilot/1", "--json"); code != 1 || stderr != "" || !strings.Contains(out, `"code":"JOB_KEY_NOT_FOUND"`) {
        t.Fatal(code, out, stderr)
    }
}

func TestOfflineInspectionSurvivesVersionAndAliasChangesWithoutSSH(t *testing.T) {
    o, remote, refs := psFixture(t)
    old := refs[0]
    old.ID = "r_aaaaaaaaaaaaaaaaaaaaaaaa"
    old.Version = "older-version"
    old.Connection.Cloud = &cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "original", ID: "instance-original"}, Settings: cloud.Account{Credential: cloud.CredentialRef{Mode: "session", Key: "must-not-show-credential-reference", Store: "keyring"}}}
    old.Connection.Args = []string{"-i", "must-not-show-private-key-path"}
    if err := o.State.SaveRun(context.Background(), old); err != nil {
        t.Fatal(err)
    }
    if code, _, _ := run(t, o, "machine", "remove", "lab", "--json"); code != 0 {
        t.Fatal(code)
    }
    o.Runs = nil
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, "status", old.ID, "--local", "--lang", lang, "--json")
        var r struct {
            Data execution.LocalDetails `json:"data"`
        }
        if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &r) != nil || r.Data.Version != old.Version || r.Data.ClientVersion != wire.Version || r.Data.Compatible || r.Data.Status != "unknown" || r.Data.Instance == nil || r.Data.Instance.ID != "instance-original" || strings.Contains(out, "must-not-show") {
            t.Fatal(code, out, stderr)
        }
        code, out, stderr = run(t, o, "status", old.ID, "--local", "--lang", lang)
        if code != 0 || stderr != "" || !strings.Contains(out, "instance-original") || !strings.Contains(out, old.Version) || strings.Contains(out, "must-not-show") {
            t.Fatal(code, out, stderr)
        }
    }
    if remote.calls != 0 {
        t.Fatal("offline command contacted a machine", remote.calls)
    }
    if code, out, stderr := run(t, o, "status", "missing", "--local", "--json"); code != 1 || stderr != "" || !strings.Contains(out, `"code":"RUN_NOT_FOUND"`) || strings.Contains(out, `"data"`) {
        t.Fatal(code, out, stderr)
    }
    for _, args := range [][]string{{"status", "--local", "--status", "running"}, {"status", old.ID, "--local", "--wait", "1s"}, {"status", old.ID, "--local", "--tag", "x"}, {"status", old.ID, "--local", "--target", "other"}} {
        if code, out, stderr := run(t, o, append(args, "--json")...); code != 2 || stderr != "" || !json.Valid([]byte(out)) {
            t.Fatal(args, code, out, stderr)
        }
    }
}

func TestOfflinePreparationIdentityDoesNotReplaceLatest(t *testing.T) {
    o, remote, refs := psFixture(t)
    preparation := refs[0]
    preparation.ID = "r_cccccccccccccccccccccccc"
    preparation.Submission, preparation.AttemptedAt = "preparing", nil
    if err := o.State.SaveRun(context.Background(), preparation); err != nil {
        t.Fatal(err)
    }
    o.Runs = nil
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, "status", preparation.ID, "--local", "--lang", lang, "--json")
        var result struct {
            Data execution.LocalDetails `json:"data"`
        }
        if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &result) != nil || result.Data.ID != preparation.ID || result.Data.Submission != "preparing" || result.Data.Status != "unknown" || result.Data.AttemptedAt != nil {
            t.Fatal(code, out, stderr)
        }
        code, out, stderr = run(t, o, "status", preparation.ID, "--local", "--lang", lang)
        label := "preparation record"
        if lang == "zh-Hans" {
            label = "准备记录"
        }
        if code != 0 || stderr != "" || !strings.Contains(out, label) {
            t.Fatal(code, out, stderr)
        }
    }
    code, out, stderr := run(t, o, "status", "--local", "--json")
    if code != 0 || stderr != "" || strings.Contains(out, preparation.ID) || remote.calls != 0 {
        t.Fatal("preparation changed navigation or contacted remote", code, out, stderr, remote.calls)
    }
    service := execution.Service{Index: o.State}
    latest, err := service.Select(preparation.ProjectID, "")
    if err != nil || latest.ID != refs[0].ID {
        t.Fatal("preparation replaced latest", latest, err)
    }
}

func TestVersionMismatchHasStructuredVersions(t *testing.T) {
    o, _, refs := psFixture(t)
    ref := refs[0]
    ref.ID = "r_bbbbbbbbbbbbbbbbbbbbbbbb"
    ref.Version = "old-build"
    if err := o.State.SaveRun(context.Background(), ref); err != nil {
        t.Fatal(err)
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, "status", ref.ID, "--lang", lang, "--json")
        var r struct {
            Error errorView      `json:"error"`
            Data  execution.View `json:"data"`
        }
        if code != 1 || stderr != "" || json.Unmarshal([]byte(out), &r) != nil || r.Error.ActualVersion != "old-build" || r.Error.ExpectedVersion != wire.Version || r.Data.Version != "old-build" {
            t.Fatal(code, out, stderr)
        }
    }
}

func TestFullRunIDFromUnrelatedDirectory(t *testing.T) {
    o, remote, refs := psFixture(t)
    origin, err := filepath.EvalSymlinks(o.CWD)
    if err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(origin, "loaf.toml"), []byte("[pull]\nchecksum=true\n"), 0600); err != nil {
        t.Fatal(err)
    }
    host, err := filepath.EvalSymlinks(t.TempDir())
    if err != nil {
        t.Fatal(err)
    }
    o.CWD = host
    if err := os.WriteFile(filepath.Join(host, "loaf.toml"), []byte("[broken"), 0600); err != nil {
        t.Fatal(err)
    }
    id := refs[2].ID
    puller := &fakePuller{}
    o.Puller = puller
    code, out, stderr := run(t, o, "status", id, "--local", "--json")
    var offline struct{ Data execution.LocalDetails }
    if code != 0 || stderr != "" || remote.calls != 0 || json.Unmarshal([]byte(out), &offline) != nil ||
        offline.Data.ProjectRoot != origin || offline.Data.ProjectID != refs[2].ProjectID || offline.Data.ID != id {
        t.Fatal(code, out, stderr)
    }
    code, out, stderr = run(t, o, "status", id, "--json")
    var status struct {
        Data    execution.View
        Actions []nextAction `json:"next_actions"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &status) != nil || status.Data.ID != id ||
        len(status.Actions) != 1 || strings.Join(status.Actions[0].Command, " ") != "loaf pull "+id+" --into ./loaf-results" {
        t.Fatal(code, out, stderr)
    }
    for _, args := range [][]string{
        {"logs", id}, {"logs", id, "-f"}, {"wait", id, "--timeout", "1s"},
        {"pull", id, "--into", "results"}, {"wait", id, "--pull", "--into", "results", "--timeout", "1s"},
    } {
        code, out, stderr := run(t, o, append(args, "--json")...)
        if code != 0 || stderr != "" || !strings.Contains(out, id) {
            t.Fatal(args, code, out, stderr)
        }
    }
    if puller.calls != 2 || puller.ref.Connection.Destination != "original" || !puller.policy.Checksum ||
        puller.destination != filepath.Join(host, "results", id) {
        t.Fatal(puller)
    }
    for _, args := range [][]string{{"status", id[:12]}, {"wait", id, id[:12]}, {"pull", id, id[:12], "--into", "results"}} {
        code, out, stderr := run(t, o, append(args, "--json")...)
        if code != 1 || stderr != "" || !strings.Contains(out, `"code":"RUN_NOT_FOUND"`) || puller.calls != 2 {
            t.Fatal(args, code, out, stderr)
        }
    }
}

func TestFullIDDoesNotExpandProjectActions(t *testing.T) {
    o, remote, refs := psFixture(t)
    if err := o.State.SaveRunMetadata(t.Context(), refs[2].ProjectID, refs[2].ID, task.RunMetadata{Tags: []string{"sweep"}}); err != nil {
        t.Fatal(err)
    }
    puller, cleaner := &fakePuller{}, &fakeCleaner{}
    o.Puller, o.Cleaner = puller, cleaner
    o.CWD = t.TempDir()
    if code, out, stderr := run(t, o, "machine", "use", "lab", "--json"); code != 0 {
        t.Fatal(out, stderr)
    }
    id := refs[2].ID
    for _, args := range [][]string{
        {"logs"}, {"pull"}, {"pull", "--into", "results"}, {"pull", id},
        {"wait", id, "--pull"}, {"wait", id, "--auto-stop"}, {"wait", id, "--pull", "--into", "results", "--auto-stop"},
        {"stop", id}, {"clean", id, "--yes"},
    } {
        code, out, stderr := run(t, o, append(args, "--json")...)
        if code == 0 || stderr != "" || !strings.Contains(out, "RUN_NOT_FOUND") {
            t.Fatal(args, code, out, stderr)
        }
    }
    if code, list := psResult(t, o, "status", "--local"); code != 0 || list.Total != 0 {
        t.Fatal(code, list)
    }
    if code, out, stderr := run(t, o, "wait", "--tag", "sweep", "--json"); code != 2 || stderr != "" {
        t.Fatal(code, out, stderr)
    }
    if remote.calls != 0 || puller.calls != 0 || cleaner.previews != 0 {
        t.Fatal(remote.calls, puller.calls, cleaner.previews)
    }
}
