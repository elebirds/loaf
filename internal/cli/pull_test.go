package cli

import (
    "context"
    "encoding/json"
    "os"
    "path/filepath"
    "reflect"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
)

type fakePuller struct {
    calls       int
    ref         task.RunRef
    destination string
    paths       []string
    policy      config.PullPolicy
    batch       bool
    missing     bool
    offline     bool
}

func (p *fakePuller) Path(_ context.Context, ref task.RunRef, name string, batch bool) (string, error) {
    p.calls++
    p.ref, p.batch = ref, batch
    if p.offline {
        return "", fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    return ref.WorkDir() + "/" + name, nil
}

func (p *fakePuller) Pull(_ context.Context, ref task.RunRef, destination string, paths []string, policy config.PullPolicy, batch bool) (sources.PullResult, error) {
    p.calls++
    p.ref, p.destination, p.paths, p.policy, p.batch = ref, destination, paths, policy, batch
    count := 1
    result := sources.PullResult{RunID: ref.ID, Target: ref.Target, Destination: destination, Paths: paths, DownloadedPaths: paths, MissingPaths: []string{}, ChangedFiles: &count, Policy: policy}
    if p.offline {
        return sources.PullResult{RunID: ref.ID}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    if p.missing {
        result.MissingPaths = []string{"checkpoints"}
        return result, fault.New("OUTPUT_MISSING", "pull_missing", nil)
    }
    return result, nil
}

func TestPublicPullSelectionPreferencesAndBothLanguages(t *testing.T) {
    o, remote := runFixture(t)
    if code, out, stderr := run(t, o, "run", "--json", "--", "python", "train.py"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    puller := &fakePuller{}
    o.Puller = puller
    projectRoot, err := filepath.EvalSymlinks(o.CWD)
    if err != nil {
        t.Fatal(err)
    }
    // New project output settings do not replace the submitted selection.
    text := "[outputs]\npaths=['not-this-run']\n[pull]\nchecksum=false\n"
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte(text), 0600); err != nil {
        t.Fatal(err)
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, "--lang", lang, "pull", remote.req.RunID, "--json")
        if code != 0 || stderr != "" || !json.Valid([]byte(out)) || strings.Count(strings.TrimSpace(out), "\n") != 0 || !puller.batch || !reflect.DeepEqual(puller.paths, []string{"outputs"}) || puller.policy.Checksum || puller.policy.BaseDir != "loaf-results" || puller.destination != filepath.Join(projectRoot, "loaf-results", puller.ref.ID) {
            t.Fatal(code, out, stderr, puller)
        }
        code, out, stderr = run(t, o, "--lang", lang, "pull", "--help")
        if code != 0 || stderr != "" || !strings.Contains(out, "--checksum") || !strings.Contains(out, "--path") || strings.Contains(out, "--target") {
            t.Fatal(code, out, stderr)
        }
        code, out, stderr = run(t, o, "--lang", lang, "pull", puller.ref.ID, "--path", "custom,comma", "--path", "中文 space", "--into", "export", "--checksum", "--json")
        if code != 0 || stderr != "" || !puller.policy.Checksum || !reflect.DeepEqual(puller.paths, []string{"custom,comma", "中文 space"}) || puller.destination != filepath.Join(projectRoot, "export", puller.ref.ID) {
            t.Fatal(code, out, stderr, puller)
        }
        var response struct {
            Data sources.PullResult
        }
        if json.Unmarshal([]byte(out), &response) != nil || response.Data.Destination != puller.destination || response.Data.RunID != puller.ref.ID || strings.Contains(out, `"runs":`) {
            t.Fatal(out)
        }
        puller.missing = true
        code, out, stderr = run(t, o, "--lang", lang, "pull", remote.req.RunID, "--into", "export", "--json")
        if code != 1 || stderr != "" || strings.Contains(out, `"runs":`) || !strings.Contains(out, `"code":"OUTPUT_MISSING"`) || !strings.Contains(out, `"missing_paths":["checkpoints"]`) {
            t.Fatal(code, out, stderr)
        }
        code, out, stderr = run(t, o, "--lang", lang, "pull", remote.req.RunID)
        if code != 1 || !strings.Contains(out, "checkpoints") || stderr == "" || strings.Contains(out, "Outputs downloaded") || strings.Contains(out, "已下载任务") {
            t.Fatal(code, out, stderr)
        }
        puller.missing = false
    }
    before := puller.calls
    for _, args := range [][]string{{"pull", "--target", "lab"}, {"pull", "--checksum=bad"}, {"pull", "--into="}, {"pull", remote.req.RunID, "--path", ".."}, {"pull", remote.req.RunID, "--path", "."}, {"pull", "--path="}} {
        code, out, stderr := run(t, o, append(args, "--json")...)
        if code != 2 || stderr != "" || !strings.Contains(out, `"code":"BAD_CONFIG"`) || puller.calls != before {
            t.Fatal(args, code, out, stderr)
        }
    }
}

func TestRunPullImpliesWaitAndRejectsRemovedOptions(t *testing.T) {
    o, remote := runFixture(t)
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte(""), 0600); err != nil {
        t.Fatal(err)
    }
    for _, args := range [][]string{
        {"--tag", "old", "--", "true"},
        {"--webhook", "https://example.invalid", "--", "true"},
        {"--timeout", "1s", "--", "true"},
        {"--wait", "--timeout", "30m", "--", "true"},
        {"--into", "results", "--", "true"},
        {"--pull", "--into", "results", "--", "true"},
    } {
        for _, prefix := range [][]string{{"run", "--json"}, {"run", "--json", "--dry-run"}} {
            command := append(prefix, args...)
            code, out, stderr := run(t, o, command...)
            if code != 2 || stderr != "" || !strings.Contains(out, `"code":"BAD_CONFIG"`) || remote.req.Action != "" {
                t.Fatal(command, code, out, stderr)
            }
        }
    }
    for _, flags := range [][]string{{"--into", "results"}, {"--pull", "--into="}} {
        code, out, stderr := run(t, o, append([]string{"--json", "wait", "unsubmitted"}, flags...)...)
        if code != 2 || stderr != "" || !strings.Contains(out, `"argument":"--into"`) {
            t.Fatal(flags, code, out, stderr)
        }
    }
    if code, out, stderr := run(t, o, "run", "--dry-run", "--pull", "--json", "--", "true"); code != 0 || stderr != "" || !strings.Contains(out, `"wait":true`) || !strings.Contains(out, `"pull":true`) || remote.req.Action != "" {
        t.Fatal(code, out, stderr)
    }
}

func TestPullStringArgumentsDoNotBecomeGlobalOptions(t *testing.T) {
    for _, args := range [][]string{{"pull", "r_example", "--path", "--json"}, {"pull", "--into", "--lang=fr"}} {
        parser, err := newParser(&grammar{})
        if err != nil {
            t.Fatal(err)
        }
        early := bootstrap(parser.Model, args)
        if early.json || early.languageSet {
            t.Fatal(args, early)
        }
    }
}

func TestSharedInputsAndDownloadedResultsStayOutOfSync(t *testing.T) {
    o, _ := runFixture(t)
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("shared_dirs = ['data']\n"), 0600); err != nil {
        t.Fatal(err)
    }
    for _, name := range []string{"data/train.csv", "loaf-results/old-run/outputs/result.csv", "train.py"} {
        file := filepath.Join(o.CWD, name)
        if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
            t.Fatal(err)
        }
        if err := os.WriteFile(file, []byte("test"), 0600); err != nil {
            t.Fatal(err)
        }
    }
    if code, out, stderr := runHelpExample(t, o, "upload"); code != 0 || !strings.Contains(out, "data") {
        t.Fatal(code, out, stderr)
    }
    syncer := &fakeSyncer{}
    o.Syncer = syncer
    code, out, stderr := run(t, o, "sync", "--json")
    if code != 0 || stderr != "" {
        t.Fatal(code, out, stderr)
    }
    if len(syncer.Plan.Files) != 1 || syncer.Plan.Files[0].Path != "train.py" {
        t.Fatal("expected only source files", syncer.Plan.Files)
    }
}

func TestPullRejectsMultipleIDsBeforeDownload(t *testing.T) {
    o, _, refs := psFixture(t)
    puller := &fakePuller{}
    o.Puller = puller
    for _, args := range [][]string{
        {"pull", refs[0].ID, "--concurrency", "2"},
        {"pull", refs[0].ID, refs[1].ID, "--into", "comparison"},
    } {
        code, out, stderr := run(t, o, append(args, "--json")...)
        if code != 2 || stderr != "" || puller.calls != 0 || !json.Valid([]byte(out)) {
            t.Fatal(code, out, stderr)
        }
    }
}

func TestPathUsesOriginalBindingAcrossProjects(t *testing.T) {
    o, _, refs := psFixture(t)
    o.CWD = t.TempDir()
    puller := &fakePuller{}
    o.Puller = puller
    id, name := refs[0].ID, "outputs/中文, best.pt"
    want := refs[0].RemoteDir + "/runs/" + id + "/work/" + name
    code, out, stderr := run(t, o, "path", id, name)
    if code != 0 || out != want+"\n" || stderr != "" || puller.ref.Connection.Destination != "original" || puller.destination != "" {
        t.Fatal(code, out, stderr, puller)
    }
    code, out, stderr = run(t, o, "path", id, name, "--json")
    var reply struct{ Data client.OutputPath }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &reply) != nil || reply.Data.RunID != id || reply.Data.Path != want || !puller.batch {
        t.Fatal(code, out, stderr)
    }
    for _, args := range [][]string{{"path", id}, {"path", id, name, "extra"}, {"path", id, name, "--target", "lab"}} {
        if code, out, stderr := run(t, o, args...); code != 2 || out != "" || stderr == "" || puller.calls != 2 {
            t.Fatal(args, code, out, stderr)
        }
    }
    puller.offline = true
    if code, out, stderr := run(t, o, "path", id, name); code != 1 || out != "" || stderr == "" {
        t.Fatal(code, out, stderr)
    }
}
