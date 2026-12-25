package integration

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "os"
    "os/exec"
    "path/filepath"
    "reflect"
    "runtime"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/wire"
)

func TestNativeOutputTransfer(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    arch, err := f.client.RunnerArch(ctx, f.target, true)
    if err != nil {
        t.Fatal(err)
    }
    runner, err := (execution.Bootstrap{Remote: f.client}).Verify(ctx, f.target, arch, true)
    if err != nil {
        t.Fatal(err)
    }
    root := `/home/researcher/results 中文 'single' "double" $literal`
    f.managedRemote(root)
    f.prepareRun(ctx, runner.Path, root, "project", "run")
    links := nativeSymlinks(t)
    req := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "launch", Root: root, ProjectID: "project", RunID: "run", Args: []string{"/bin/sh", "-c", `mkdir -p outputs checkpoints; printf metrics >'outputs/中文 space.json'; printf weights >checkpoints/model.bin; ln -s '中文 space.json' outputs/latest; echo ready >ready; while [ ! -f release ]; do sleep .02; done; exit 7`}}
    if !links {
        req.Args[len(req.Args)-1] = strings.ReplaceAll(req.Args[len(req.Args)-1], "ln -s '中文 space.json' outputs/latest; ", "")
    }

    if _, err := f.client.Control(ctx, f.target, runner.Path, req, true); err != nil {
        t.Fatal(err)
    }
    waitRunFile(t, f, execution.View{ID: req.RunID, RemoteDir: root}, "work/ready")
    req.Outputs = []string{"outputs", "checkpoints", "missing"}
    selected, err := f.client.Outputs(ctx, f.target, runner.Path, req, true)
    if err != nil || len(selected.Available) != 2 || len(selected.Missing) != 1 {
        t.Fatal(selected, err)
    }
    binary, err := exec.LookPath("rsync")
    if err != nil {
        t.Fatal(err)
    }
    rsync := ssh.Rsync{Client: f.client, Binary: binary}
    destination := t.TempDir()
    changed := 2
    if links {
        changed++
    }
    for _, want := range []int{changed, 0} {
        result, err := rsync.Pull(ctx, f.target, runner.Path, destination, ssh.PullInput{Root: root, ProjectID: req.ProjectID, RunID: req.RunID, Paths: selected.Available}, true)
        if err != nil || result.ChangedFiles != want {
            var failure *fault.Error
            errors.As(err, &failure)
            t.Fatal(result, err, failure)
        }
    }
    if data, err := os.ReadFile(filepath.Join(destination, "checkpoints/model.bin")); err != nil || string(data) != "weights" {
        t.Fatal(string(data), err)
    }
    if links {
        if target, err := os.Readlink(filepath.Join(destination, "outputs/latest")); err != nil || target != "中文 space.json" {
            t.Fatal(target, err)
        }
    }
    // No project lock is held by output reads; source sync and stop can proceed.
    f.shell(`ln -s /etc/passwd "$1/runs/run/work/outputs/escape"`, root)
    _, err = f.client.Outputs(ctx, f.target, runner.Path, req, true)
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "UNSAFE_PATH" {
        t.Fatal("accepted escaping output", err)
    }
    f.shell(`rm "$1/runs/run/work/outputs/escape"; touch "$1/runs/run/work/release"`, root)
    req.Action = "status"
    wait(t, 5*time.Second, func() bool {
        record, err := f.client.Control(ctx, f.target, runner.Path, req, true)
        return err == nil && record.Status == "failed" && record.ExitCode != nil && *record.ExitCode == 7
    })
}

func pullCLI(t *testing.T, project string, want int, args ...string) sources.PullResult {
    t.Helper()
    code, out := cli(t, project, append([]string{"pull"}, args...)...)
    var response struct {
        Data sources.PullResult `json:"data"`
    }
    if code != want || json.Unmarshal(out, &response) != nil || response.Data.RunID == "" {
        t.Fatal(code, string(out))
    }
    return response.Data
}

func TestPublicPullWorkflow(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    sourceFile(t, project, "loaf.toml", "[outputs]\npaths=['outputs','checkpoints']\n")
    literalName := `outputs/back\slash[1]*?`
    if runtime.GOOS == "windows" {
        literalName = "outputs/literal[1]"
    }
    started := runCLI(t, project, "run", "--wait", "5s", "--json", "--", "/bin/sh", "-c", `mkdir -p outputs checkpoints; printf metrics >'outputs/中文 space.json'; printf literal >`+ssh.Quote(literalName)+`; printf weights >checkpoints/model.bin; ln -s '中文 space.json' outputs/latest; exit 7`)
    if started.Status != "failed" {
        t.Fatal(started)
    }
    changed := 4
    if !nativeSymlinks(t) {
        code, out := cli(t, project, "pull", started.ID, "--json")
        if code != 1 || !bytes.Contains(out, []byte(`"code":"UNSAFE_PATH"`)) {
            t.Fatal("unsupported link was silently converted", code, string(out))
        }
        f.shell(`rm "$1/runs/$2/work/outputs/latest"`, started.RemoteDir, started.ID)
        changed--
    }
    first := pullCLI(t, project, 0, "--json")
    if first.ChangedFiles == nil || *first.ChangedFiles != changed || filepath.Base(first.Destination) != started.ID {
        t.Fatal(first)
    }
    sourceFile(t, first.Destination, "notes.txt", "keep local")
    repeated := pullCLI(t, project, 0, "--json")
    if repeated.ChangedFiles == nil || *repeated.ChangedFiles != 0 {
        t.Fatal(repeated)
    }
    before := f.remoteRecord(started.RemoteDir, started.ID)
    for _, args := range [][]string{{"machine", "add", "other", "--ssh", "ssh -p 9 nobody@127.0.0.1", "--json"}, {"machine", "use", "other", "--json"}} {
        if code, out := cli(t, project, args...); code != 0 {
            t.Fatal(code, string(out))
        }
    }
    sourceFile(t, project, "loaf.toml", "remote_dir='/home/researcher/not-this-run'\n[outputs]\npaths=['not-this-output']\n[pull]\nbase_dir='retrieved'\nchecksum=true\n")
    moved := pullCLI(t, project, 0, "--checksum=false", "--json")
    if moved.RunID != started.ID || moved.Target != "lab" || !reflect.DeepEqual(moved.Paths, []string{"outputs", "checkpoints"}) || moved.Policy.Checksum || filepath.Base(filepath.Dir(moved.Destination)) != "retrieved" {
        t.Fatal(moved)
    }
    for _, language := range []string{"en", "zh-Hans"} {
        parent := filepath.Join(project, "export "+language)
        result := pullCLI(t, project, 0, started.ID, "--lang", language, "--path", "checkpoints/model.bin", "--into", parent, "--json")
        destination := filepath.Join(parent, started.ID)
        canonical, _ := filepath.EvalSymlinks(destination)
        if result.Destination != canonical || !result.Policy.Checksum || !reflect.DeepEqual(result.Paths, []string{"checkpoints/model.bin"}) {
            t.Fatal(result)
        }
        if data, err := os.ReadFile(filepath.Join(destination, "checkpoints/model.bin")); err != nil || string(data) != "weights" {
            t.Fatal(string(data), err)
        }
        if _, err := os.Stat(filepath.Join(destination, "outputs")); !errors.Is(err, os.ErrNotExist) {
            t.Fatal("downloaded an unselected output", err)
        }
    }
    literal := pullCLI(t, project, 0, "--path", literalName, "--into", "literal-export", "--json")
    if data, err := os.ReadFile(filepath.Join(literal.Destination, literalName)); err != nil || string(data) != "literal" {
        t.Fatal("interpreted a literal output path", string(data), err)
    }
    f.shell(`cp -p "$1/runs/$2/work/checkpoints/model.bin" "$1/timestamp"; printf updated >"$1/runs/$2/work/checkpoints/model.bin"; touch -r "$1/timestamp" "$1/runs/$2/work/checkpoints/model.bin"`, started.RemoteDir, started.ID)
    quick := pullCLI(t, project, 0, "--checksum=false", "--json")
    strict := pullCLI(t, project, 0, "--json")
    if quick.ChangedFiles == nil || *quick.ChangedFiles != 0 || strict.ChangedFiles == nil || *strict.ChangedFiles != 1 {
        t.Fatal(quick, strict)
    }
    missing := pullCLI(t, project, 1, "--path", "outputs", "--path", "missing", "--json")
    if !reflect.DeepEqual(missing.MissingPaths, []string{"missing"}) || !reflect.DeepEqual(missing.DownloadedPaths, []string{"outputs"}) || missing.ChangedFiles == nil {
        t.Fatal(missing)
    }
    allMissing := filepath.Join(project, "all-missing")
    pullCLI(t, project, 1, "--path", "missing", "--into", allMissing, "--json")
    if _, err := os.Stat(allMissing); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("all-missing download created a destination", err)
    }
    f.shell(`ln -s /etc/passwd "$1/runs/$2/work/outputs/escape"`, started.RemoteDir, started.ID)
    unsafe := filepath.Join(project, "unsafe")
    code, out := cli(t, project, "pull", "--path", "outputs", "--into", unsafe, "--json")
    if code != 1 || !bytes.Contains(out, []byte(`"code":"UNSAFE_PATH"`)) {
        t.Fatal(code, string(out))
    }
    if _, err := os.Stat(unsafe); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("unsafe source wrote a destination", err)
    }
    f.shell(`rm "$1/runs/$2/work/outputs/escape"`, started.RemoteDir, started.ID)
    f.shell(`mkdir "$1/runs/$2/work/outputs/unreadable"; chmod 000 "$1/runs/$2/work/outputs/unreadable"`, started.RemoteDir, started.ID)
    code, out = cli(t, project, "pull", "--path", "outputs", "--json")
    if code != 1 || !bytes.Contains(out, []byte(`"code":"OUTPUT_READ_FAILED"`)) {
        t.Fatal("unreadable directory was not reported", code, string(out))
    }
    f.shell(`chmod 700 "$1/runs/$2/work/outputs/unreadable"; rmdir "$1/runs/$2/work/outputs/unreadable"`, started.RemoteDir, started.ID)
    outside := t.TempDir()
    local := filepath.Join(project, "linked-destination")
    if err := os.MkdirAll(filepath.Join(local, started.ID), 0700); err != nil {
        t.Fatal(err)
    }
    if nativeSymlinks(t) {
        if err := os.Symlink(outside, filepath.Join(local, started.ID, "outputs")); err != nil {
            t.Fatal(err)
        }
    } else {
        command(t, "cmd.exe", "/c", "mklink", "/J", filepath.Join(local, started.ID, "outputs"), outside)
    }

    code, out = cli(t, project, "pull", "--path", "outputs", "--into", local, "--json")
    if code != 1 || !bytes.Contains(out, []byte(`"code":"UNSAFE_PATH"`)) {
        t.Fatal(code, string(out))
    }
    entries, err := os.ReadDir(outside)
    if err != nil || len(entries) != 0 {
        t.Fatal("wrote outside local destination", entries, err)
    }
    if after := f.remoteRecord(started.RemoteDir, started.ID); after != before {
        t.Fatal("pull changed execution record")
    }
    if data, err := os.ReadFile(filepath.Join(first.Destination, "notes.txt")); err != nil || string(data) != "keep local" {
        t.Fatal("deleted local extra", err)
    }
}

func TestInterruptedPullDoesNotStopTrainingOrBlockSyncAndStop(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    started := runCLI(t, project, "run", "--json", "--", "/bin/sh", "-c", `mkdir outputs; dd if=/dev/urandom of=outputs/model.bin bs=1048576 count=4 2>/dev/null; echo ready >ready; while :; do sleep .05; done`)
    waitRunFile(t, f, started, "work/ready")
    slow, slowRoot := transportProxy(t, transportFault{Bandwidth: "128"})
    destination := filepath.Join(project, "loaf-results", started.ID)
    sourceFile(t, destination, "outputs/model.bin", "previous complete file")
    sourceFile(t, destination, "notes.txt", "keep")
    interrupted := func(stop bool) {
        t.Helper()
        previous := map[string]bool{}
        initialEntries, _ := os.ReadDir(filepath.Join(destination, "outputs"))
        for _, entry := range initialEntries {
            previous[entry.Name()] = true
        }
        ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
        defer cancel()
        cmd := stopCLICommand(ctx, project, "pull", started.ID, "--json")
        cmd.Env = proxyEnvironment(cmd.Env, slow, slowRoot)
        var out, diagnostic bytes.Buffer
        cmd.Stdout, cmd.Stderr = &out, &diagnostic
        if err := cmd.Start(); err != nil {
            t.Fatal(err)
        }
        done := make(chan struct{})
        var waitErr error
        go func() { waitErr = cmd.Wait(); close(done) }()
        t.Cleanup(func() { cancel(); <-done })
        wait(t, 8*time.Second, func() bool {
            select {
            case <-done:
                t.Fatalf("pull exited before opening a native temporary file: %v %s %s", waitErr, out.String(), diagnostic.String())
            default:
            }
            entries, _ := os.ReadDir(filepath.Join(destination, "outputs"))
            for _, entry := range entries {
                if strings.HasPrefix(entry.Name(), ".") && !previous[entry.Name()] {
                    // openrsync can buffer file contents while its temporary
                    // file is still size zero. Creation establishes readiness.
                    return true
                }
            }
            return false
        })
        if code, result := cli(t, project, "pull", started.ID, "--json"); code != 1 || !bytes.Contains(result, []byte(`"code":"PULL_BUSY"`)) {
            t.Fatal("overlapping destination not rejected", code, string(result))
        }
        if stop {
            stopped := runCLI(t, project, "stop", started.ID, "--grace", "0s", "--json")
            if stopped.Status != "stopped" {
                t.Fatal("download blocked stop", stopped)
            }
        } else {
            sourceFile(t, project, "new-source.txt", "new code")
            if code, result := cli(t, project, "sync", "--json"); code != 0 {
                t.Fatal("download blocked source sync", code, string(result))
            }
        }
        if err := interruptCommand(t, cmd); err != nil {
            t.Fatal(err)
        }
        select {
        case <-done:
            var exit *exec.ExitError
            if !errors.As(waitErr, &exit) || exit.ExitCode() != 1 || diagnostic.Len() != 0 || !json.Valid(out.Bytes()) || !bytes.Contains(out.Bytes(), []byte(`"code":"PULL_CANCELED"`)) {
                t.Fatal(waitErr, out.String(), diagnostic.String())
            }
        case <-time.After(5 * time.Second):
            t.Fatal("canceled pull did not exit")
        }
        if data, err := os.ReadFile(filepath.Join(destination, "outputs/model.bin")); err != nil || string(data) != "previous complete file" {
            t.Fatal("interrupted transfer replaced complete file", err)
        }
        entries, err := os.ReadDir(filepath.Join(destination, "outputs"))
        if err != nil || runtime.GOOS != "windows" && (len(entries) != 1 || entries[0].Name() != "model.bin") {
            t.Fatal("canceled native transfer retained temporary files", entries, err)
        }
        wait(t, 5*time.Second, func() bool {
            return exec.Command("docker", "exec", f.id, "/bin/sh", "-c", "! pgrep -u researcher -x rsync").Run() == nil
        })
    }
    interrupted(false)
    if observed := runCLI(t, project, "status", started.ID, "--json"); observed.Status != "running" {
        t.Fatal("pull cancellation stopped training", observed)
    }
    interrupted(true)
    result := pullCLI(t, project, 0, started.ID, "--json")
    if result.ChangedFiles == nil || *result.ChangedFiles != 1 {
        t.Fatal("retry failed", result)
    }
    if info, err := os.Stat(filepath.Join(destination, "outputs/model.bin")); err != nil || info.Size() != 4*1024*1024 {
        t.Fatal(info, err)
    }
    if code, out := cli(t, project, "sync", "--json"); code != 0 {
        t.Fatal(code, string(out))
    }
    f.shell(`test ! -e "$1/cache/loaf-results"`, started.RemoteDir)
}

func TestPullSharedDirectoriesAndInternalSymlinks(t *testing.T) {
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

func TestPullInventoryRunnerAndBatchDownloads(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    sourceFile(t, project, "loaf.toml", "[outputs]\npaths=['outputs']\n[pull]\nchecksum=true\n")
    first := runCLI(t, project, "run", "--tag", "comparison", "--job-key", "comparison/first", "--json", "--", "/bin/sh", "-c", `mkdir -p outputs/nested/deeper; printf first >'outputs/模型 [1]*?,.txt'; printf first >outputs/中文; printf deep >outputs/nested/deeper/file; ln -s '模型 [1]*?,.txt' outputs/latest`)
    sourceFile(t, project, "loaf.toml", "[outputs]\npaths=['outputs','extra']\n[pull]\nchecksum=true\n")
    second := runCLI(t, project, "run", "--tag", "comparison", "--json", "--", "/bin/sh", "-c", `mkdir -p outputs/nested/deeper; printf second >outputs/中文; printf deep >outputs/nested/deeper/file; printf extra >extra`)

    code, out := cli(t, project, "wait", "--tag", "comparison", "--timeout", "10s", "--json")
    var waited struct {
        Data execution.WaitResult `json:"data"`
    }
    if code != 0 || json.Unmarshal(out, &waited) != nil || waited.Data.Completed != 2 || waited.Data.Selected != 2 || waited.Data.Examined != 2 {
        t.Fatalf("wait for tagged runs: exit=%d %s", code, out)
    }
    byKey := runCLI(t, project, "status", "--job-key", "comparison/first", "--refresh", "--json")
    if byKey.ID != first.ID || byKey.Status != "succeeded" {
        t.Fatal("job key selected the wrong run", byKey)
    }
    for _, view := range []execution.View{first, second} {
        saved := runCLI(t, project, "status", view.ID, "--local", "--json")
        if saved.Status != "unknown" || saved.LastObservation == nil || saved.LastObservation.Status != "succeeded" {
            t.Fatalf("local status lost the last observed outcome: %+v", saved)
        }
    }

    outputs := func(id string, args ...string) (int, execution.OutputListing, []byte) {
        t.Helper()
        code, out := cli(t, project, append([]string{"outputs", id, "--limit=200", "--json"}, args...)...)
        var listing struct {
            Data execution.OutputListing `json:"data"`
        }
        if err := json.Unmarshal(out, &listing); err != nil {
            t.Fatal(string(out), err)
        }
        return code, listing.Data, out
    }
    before := f.remoteRecord(first.RemoteDir, first.ID)
    if code, listing, out := outputs(first.ID, "--depth=1"); code != 0 || !listing.Truncated || listing.DepthLimited == 0 {
        t.Fatalf("depth-limited inventory: exit=%d %s", code, out)
    }
    // Inventory requires an explicit runner deployment after the fixture removes its helper.
    f.shell(`rm "$HOME/.local/share/loaf/bin/"*/loaf-runner`)
    if code, _, out := outputs(first.ID); code != 1 || !strings.Contains(string(out), `"code":"RUNNER_REQUIRED"`) {
        t.Fatalf("inventory without runner: exit=%d %s", code, out)
    }
    if code, _, out := outputs(first.ID, "--prepare-runner"); code != 0 {
        t.Fatalf("inventory with runner preparation: exit=%d %s", code, out)
    }
    if after := f.remoteRecord(first.RemoteDir, first.ID); before != after {
        t.Fatal("inventory changed the run record")
    }

    // A changed current alias must not redirect either download.
    if code, out := cli(t, project, "machine", "add", "other", "--ssh", "ssh -p 9 nobody@127.0.0.1", "--json"); code != 0 {
        t.Fatal(code, string(out))
    }
    if code, out := cli(t, project, "machine", "use", "other", "--json"); code != 0 {
        t.Fatal(code, string(out))
    }
    for _, test := range []struct {
        parent string
        flags  []string
    }{
        {"loaf-results", nil},
        {"comparison", []string{"--into", "comparison", "--concurrency", "2"}},
    } {
        destination := filepath.Join(project, test.parent)
        code, out = cli(t, project, append([]string{"pull", first.ID, second.ID, "--json"}, test.flags...)...)
        if code != 0 || !strings.Contains(string(out), `"completed":2`) {
            t.Fatalf("batch download: exit=%d %s", code, out)
        }
        for _, row := range []struct{ id, text string }{{first.ID, "first"}, {second.ID, "second"}} {
            data, err := os.ReadFile(filepath.Join(destination, row.id, "outputs/中文"))
            if err != nil || string(data) != row.text {
                t.Fatal(string(data), err)
            }
        }
        if data, err := os.ReadFile(filepath.Join(destination, second.ID, "extra")); err != nil || string(data) != "extra" {
            t.Fatalf("batch did not use the second run's configured outputs: %q (%v)", data, err)
        }
    }
    f.shell(`rm "$1/runs/$2/work/extra"`, second.RemoteDir, second.ID)
    if code, listing, out := outputs(second.ID, "--depth=1"); code != 1 || !listing.Truncated || listing.DepthLimited == 0 ||
        len(listing.Missing) != 1 || !strings.Contains(string(out), `"code":"OUTPUT_MISSING"`) {
        t.Fatalf("partial depth-limited inventory: exit=%d %s", code, out)
    }

    parent := filepath.Join(project, "single export")
    destination := filepath.Join(parent, first.ID)
    sourceFile(t, destination, "keep.txt", "local extra")
    one := pullCLI(t, project, 1, first.ID, "--path", "outputs/模型 [1]*?,.txt", "--path", "missing", "--into", parent, "--checksum=false", "--json")
    canonical, _ := filepath.EvalSymlinks(destination)
    if one.Destination != canonical || one.Policy.Checksum || len(one.DownloadedPaths) != 1 || len(one.MissingPaths) != 1 || one.ChangedFiles == nil {
        t.Fatal(one)
    }
    if data, err := os.ReadFile(filepath.Join(destination, "outputs/模型 [1]*?,.txt")); err != nil || string(data) != "first" {
        t.Fatal(string(data), err)
    }
    if data, err := os.ReadFile(filepath.Join(destination, "keep.txt")); err != nil || string(data) != "local extra" {
        t.Fatal(string(data), err)
    }
    into := filepath.Join(project, "batch export")
    code, out = cli(t, project, "pull", first.ID, second.ID, "--path", "outputs/模型 [1]*?,.txt", "--into", into, "--checksum=false", "--json")
    var batch struct {
        Data struct {
            Completed, Failed, Unexamined int
            Runs                          []struct {
                Result sources.PullResult `json:"result"`
                Error  *struct {
                    Code string `json:"code"`
                }   `json:"error"`
            }   `json:"runs"`
        } `json:"data"`
    }
    if code != 1 || json.Unmarshal(out, &batch) != nil || batch.Data.Completed != 1 || batch.Data.Failed != 1 || batch.Data.Unexamined != 0 || len(batch.Data.Runs) != 2 {
        t.Fatal(code, string(out))
    }
    if batch.Data.Runs[1].Error == nil || batch.Data.Runs[1].Error.Code != "OUTPUT_MISSING" || batch.Data.Runs[1].Result.ChangedFiles != nil {
        t.Fatal(string(out))
    }
    if data, err := os.ReadFile(filepath.Join(into, first.ID, "outputs/模型 [1]*?,.txt")); err != nil || string(data) != "first" {
        t.Fatal(string(data), err)
    }
}
