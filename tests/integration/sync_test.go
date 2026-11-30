package integration

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "os"
    "os/exec"
    "path/filepath"
    "runtime"
    "slices"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/wire"
)

func sourceFile(t *testing.T, root, name, text string) {
    t.Helper()
    file := filepath.Join(root, name)
    if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(file, []byte(text), 0600); err != nil {
        t.Fatal(err)
    }
}

func TestRsyncWorkingSources(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh for isolated SSH tests")
    }
    f := newFixture(t)
    project := t.TempDir()
    newline, literal := "line\nbreak.py", "literal[1]*?.py"
    if runtime.GOOS == "windows" {
        newline, literal = "line-break.py", "literal[1].py"
    }
    for _, name := range []string{"train.py", "旧 源码.py", "#hash.py", ";semi.py", newline, literal, "src/中文.py"} {
        sourceFile(t, project, name, "print(1)\n")
    }
    sourceFile(t, project, ".env", "SECRET=not-uploaded")
    sourceFile(t, project, ".venv/bin/python", "not-uploaded")
    sourceFile(t, project, "checkpoints/model.pt", "not-uploaded")
    sourceFile(t, project, "outputs/result.json", "not-uploaded")
    links := nativeSymlinks(t)
    if links {
        if err := os.Symlink("src/中文.py", filepath.Join(project, "linked.py")); err != nil {
            t.Fatal(err)
        }
    }
    root := "/home/researcher/sync space 中文 'quote' ;literal"
    binary, err := exec.LookPath("rsync")
    if err != nil {
        t.Fatal(err)
    }
    bootstrap := execution.Bootstrap{Remote: f.client}
    service := sources.Service{Check: f.client, Runner: func(ctx context.Context, target config.Target, arch string, batch bool) (string, error) {
        info, err := bootstrap.Verify(ctx, target, arch, batch)
        return info.Path, err
    }, Send: ssh.Rsync{Client: f.client, Binary: binary}}
    syncProject := func(opts sources.SelectOptions) sources.Result {
        t.Helper()
        ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
        defer cancel()
        plan, err := sources.Select(ctx, project, opts)
        if err != nil {
            t.Fatal(err)
        }
        result, err := service.Sync(ctx, f.target, "sync-project", root, plan, true)
        if err != nil {
            var f *fault.Error
            if errors.As(err, &f) {
                t.Fatalf("sync failed: %v %+v", err, f.Params)
            }
            t.Fatalf("sync failed: %v", err)
        }
        return result
    }
    first := syncProject(sources.SelectOptions{})
    f.shell(`test -f "$1/cache/train.py"; test -f "$1/cache/#hash.py"; test -f "$1/cache/;semi.py"; test -f "$1/cache/$2"; test ! -e "$1/cache/.env"; test ! -e "$1/cache/.venv"; test ! -e "$1/cache/outputs"; test ! -e "$1/cache/checkpoints"`, root, literal)
    if links {
        f.shell(`test "$(readlink "$1/cache/linked.py")" = 'src/中文.py'`, root)
    }
    unchanged := syncProject(sources.SelectOptions{})
    if first.ChangedFiles < 1 || unchanged.ChangedFiles != 0 {
        t.Fatal(first, unchanged)
    }
    f.shell(`printf survive >"$1/sentinel"; mkdir -p "$1/runs/old/work"; printf old >"$1/runs/old/work/train.py"`, root)
    // Same size and mtime is skipped by fast default sync, and caught when --checksum is enabled.
    info, err := os.Stat(filepath.Join(project, "train.py"))
    if err != nil {
        t.Fatal(err)
    }
    sourceFile(t, project, "train.py", "print(2)\n")
    if err := os.Chtimes(filepath.Join(project, "train.py"), info.ModTime(), info.ModTime()); err != nil {
        t.Fatal(err)
    }
    if err := os.Remove(filepath.Join(project, "旧 源码.py")); err != nil {
        t.Fatal(err)
    }
    quick := syncProject(sources.SelectOptions{})
    if quick.ChangedFiles != 0 {
        t.Fatal("default fast sync unexpectedly checksummed same-size/same-mtime file", quick)
    }
    changed := syncProject(sources.SelectOptions{Checksum: true})
    if changed.ChangedFiles != 1 {
        t.Fatal(changed)
    }
    f.shell(`grep -q 'print(2)' "$1/cache/train.py"; test ! -e "$1/cache/旧 源码.py"; test "$(cat "$1/sentinel")" = survive; test "$(cat "$1/runs/old/work/train.py")" = old`, root)
    // Native rsync must replace a receiver directory link, not follow it.
    outside := "/home/researcher/outside-cache"
    f.shell(`mkdir -p "$2"; printf outside >"$2/sentinel"; rm -rf "$1/cache/src"; ln -s "$2" "$1/cache/src"`, root, outside)
    syncProject(sources.SelectOptions{})
    f.shell(`test -d "$1/cache/src"; test ! -L "$1/cache/src"; test -f "$1/cache/src/中文.py"; test "$(cat "$2/sentinel")" = outside; test ! -e "$2/中文.py"`, root, outside)
    ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancel()
    report, err := f.client.Check(ctx, f.target, root, true)
    if err != nil {
        t.Fatal(err)
    }
    runner, err := bootstrap.Verify(ctx, f.target, report.Arch, true)
    if err != nil {
        t.Fatal(err)
    }
    // Inspect the committed sync state through the real fixture database.
    if state := f.remoteSQL(root, "SELECT complete FROM sync_state WHERE singleton=1"); state != "1" {
        t.Fatal(state)
    }
    _, err = f.client.Control(ctx, f.target, runner.Path, wire.Request{FormatVersion: 1, Version: wire.Version, Action: "version"}, true)
    if err != nil {
        t.Fatal(err)
    }
    t.Logf("rsync selected-source changes: first=%d, unchanged=%d, same-size edit=%d", first.ChangedFiles, unchanged.ChangedFiles, changed.ChangedFiles)
}

func TestRealProjectSourceTree(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh for isolated SSH tests")
    }
    f := newFixture(t)
    root, err := filepath.Abs("../..")
    if err != nil {
        t.Fatal(err)
    }
    plan, err := sources.Select(context.Background(), root, sources.SelectOptions{})
    if err != nil {
        t.Fatal(err)
    }
    binary, err := exec.LookPath("rsync")
    if err != nil {
        t.Fatal(err)
    }
    bootstrap := execution.Bootstrap{Remote: f.client}
    service := sources.Service{Check: f.client, Runner: func(ctx context.Context, target config.Target, arch string, batch bool) (string, error) {
        info, err := bootstrap.Verify(ctx, target, arch, batch)
        return info.Path, err
    }, Send: ssh.Rsync{Client: f.client, Binary: binary}}
    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    result, err := service.Sync(ctx, f.target, "repository", "~/repository-sync", plan, true)
    if err != nil {
        t.Fatal(err)
    }
    f.shell(`test -s "$1/cache/go.mod"; test -s "$1/cache/cmd/loaf/main.go"; test -s "$1/cache/internal/sync/select.go"; test ! -e "$1/cache/docs"; test ! -e "$1/cache/.git"; test ! -e "$1/cache/.cache"; test ! -e "$1/cache/dist"; test ! -e "$1/cache/internal/bundle/assets"`, result.RemoteDir)
    t.Logf("actual repository: %d selected files, %d source bytes", len(plan.Files), plan.Bytes)
}

func TestPackagedSyncPoliciesAndConnectionForms(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh for isolated SSH tests")
    }
    f := newFixture(t)
    project := t.TempDir()
    root := "/home/researcher/packaged sync 中文"
    sourceFile(t, project, "loaf.toml", "remote_dir = '"+root+"'\n[sync]\nmode = 'mirror'\nexclude = ['project.py']\n")
    for _, name := range []string{"train.py", "old.py", "archive.py", "ignored.py", "global.py", "project.py", ".env", "outputs/result", "checkpoints/model.pt"} {
        sourceFile(t, project, name, "working contents")
    }
    sourceFile(t, project, ".gitignore", "ignored.py\n")
    command(t, "git", "-C", project, "init", "-q")
    // An entirely local preview does not need an alias or deploy a runner.
    code, out := cli(t, project, "sync", "--dry-run", "--json")
    if code != 0 {
        t.Fatal(string(out))
    }
    f.shell(`test ! -e "$HOME/.local/share/loaf"; test ! -e "$1"`, root)
    spaced := filepath.Join(f.dir, `SSH 中文 config`, `config 'quoted'`)
    data, err := os.ReadFile(f.config)
    if err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(spaced, data, 0600); err != nil {
        t.Fatal(err)
    }
    for _, args := range [][]string{
        {"machine", "add", "lab", "--ssh", "ssh -F " + ssh.Quote(spaced) + " fixture", "--json"},
        {"machine", "use", "lab", "--json"},
        {"machine", "add", "uri", "--ssh", "ssh -F " + ssh.Quote(f.config) + " ssh://researcher@127.0.0.1:" + f.port, "--json"},
        {"machine", "add", "jump", "--ssh", "ssh -F " + ssh.Quote(f.config) + " jumped", "--json"},
    } {
        code, out := cli(t, project, args...)
        if code != 0 {
            t.Fatal(args, string(out))
        }
    }
    configFile := filepath.Join(project, "config", "loaf", "config.toml")
    file, err := os.OpenFile(configFile, os.O_APPEND|os.O_WRONLY, 0600)
    if err != nil {
        t.Fatal(err)
    }
    _, err = file.WriteString("\n[sync]\nmode = 'update'\nrespect_gitignore = false\nexclude = ['global.py']\n")
    closeErr := file.Close()
    if err != nil || closeErr != nil {
        t.Fatal(err, closeErr)
    }
    syncCLI := func(args ...string) []byte {
        t.Helper()
        code, out := cli(t, project, append([]string{"sync", "--json"}, args...)...)
        if code != 0 {
            t.Fatal(code, string(out))
        }
        return out
    }
    out = syncCLI()
    var result struct {
        Data struct {
            Policy       config.SyncPolicy
            ChangedFiles int `json:"changed_files"`
        }
    }
    if json.Unmarshal(out, &result) != nil || result.Data.Policy.Mode != "mirror" || result.Data.Policy.RespectGitignore {
        t.Fatal(string(out))
    }
    f.shell(`test -f "$1/cache/ignored.py"; test ! -e "$1/cache/.env"; test ! -e "$1/cache/global.py"; test ! -e "$1/cache/project.py"; test ! -e "$1/cache/config"; test ! -e "$1/cache/state"; test ! -e "$1/cache/.git"; test ! -e "$1/cache/outputs"; test ! -e "$1/cache/checkpoints"`, root)
    if err := os.Remove(filepath.Join(project, "old.py")); err != nil {
        t.Fatal(err)
    }
    syncCLI("--mode", "update", "--exclude", "archive.py")
    f.shell(`test -f "$1/cache/old.py"; test -f "$1/cache/archive.py"`, root)
    sourceFile(t, project, "loaf.toml", "remote_dir = '"+root+"'\n[sync]\nmode = 'mirror'\nexclude = ['project.py', 'archive.py']\n")
    syncCLI()
    f.shell(`test ! -e "$1/cache/old.py"; test ! -e "$1/cache/archive.py"`, root)
    for _, alias := range []string{"uri", "jump"} {
        out = syncCLI("--target", alias)
        if json.Unmarshal(out, &result) != nil || result.Data.ChangedFiles != 0 {
            t.Fatal(alias, string(out))
        }
    }
    foreign := "/home/researcher/foreign directory"
    f.shell(`mkdir -p "$1"; printf original >"$1/user-data"`, foreign)
    sourceFile(t, project, "loaf.toml", "remote_dir = '"+foreign+"'\n")
    code, out = cli(t, project, "sync", "--json")
    if code != 1 || !strings.Contains(string(out), `"code":"PROJECT_UNOWNED"`) {
        t.Fatal(code, string(out))
    }
    f.shell(`test "$(cat "$1/user-data")" = original; test ! -e "$1/.loaf-control-v3"`, foreign)
}

func TestInterruptedSyncKeepsCacheUnavailableAndReleasesLock(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh for isolated SSH tests")
    }
    f := newFixture(t)
    project := t.TempDir()
    sourceFile(t, project, "large.bin", strings.Repeat("data", 256*1024))
    sourceFile(t, project, "train.py", "print(1)\n")
    binary, err := exec.LookPath("rsync")
    if err != nil {
        t.Fatal(err)
    }
    slow, _ := transportProxy(t, transportFault{Bandwidth: "64"})
    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    bootstrap := execution.Bootstrap{Remote: f.client}
    report, err := f.client.Check(ctx, f.target, "~/interrupted", true)
    if err != nil {
        t.Fatal(err)
    }
    runner, err := bootstrap.Verify(ctx, f.target, report.Arch, true)
    if err != nil {
        t.Fatal(err)
    }
    root := "/home/researcher/interrupted"
    regular := ssh.Rsync{Client: f.client, Binary: binary}
    if _, err := regular.Sync(ctx, f.target, runner.Path, project, ssh.SyncInput{Root: root, ProjectID: "interrupted", RunID: "existing", Mode: "mirror", Paths: []string{"train.py"}}, true); err != nil {
        t.Fatal(err)
    }
    existing := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "launch", Root: root, ProjectID: "interrupted", RunID: "existing", Args: []string{"/bin/sh", "-c", "echo ready; while [ ! -f release ]; do sleep .05; done; exit 7"}}
    if record, err := f.client.Control(ctx, f.target, runner.Path, existing, true); err != nil || record.Status != "running" {
        t.Fatal(record, err)
    }
    sourceFile(t, project, "train.py", "print(2)\n")
    input := ssh.SyncInput{Root: root, ProjectID: "interrupted", Mode: "mirror", Paths: []string{"large.bin", "train.py"}}
    transferCtx, abort := context.WithCancel(ctx)
    defer abort()
    done := make(chan error, 1)
    go func() {
        _, err := (ssh.Rsync{Client: f.client, Binary: slow.Rsync}).Sync(transferCtx, f.target, runner.Path, project, input, true)
        done <- err
    }()
    wait(t, 10*time.Second, func() bool {
        return f.remoteSQL(root, "SELECT complete FROM sync_state WHERE singleton=1") == "0"
    })
    _, err = (ssh.Rsync{Client: f.client, Binary: binary}).Sync(ctx, f.target, runner.Path, project, input, true)
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "PROJECT_BUSY" {
        t.Fatal("concurrent sync entered", err)
    }
    blockedInput := input
    blockedInput.RunID = "blocked"
    _, err = (ssh.Rsync{Client: f.client, Binary: binary}).Sync(ctx, f.target, runner.Path, project, blockedInput, true)
    if !errors.As(err, &failure) || failure.Code != "PROJECT_BUSY" {
        t.Fatal("run preparation entered during sync", err)
    }
    abort()
    select {
    case err := <-done:
        if !errors.As(err, &failure) || failure.Code != "SYNC_CANCELED" {
            t.Fatal(err)
        }
    case <-time.After(5 * time.Second):
        t.Fatal("cancel did not close sender and SSH")
    }
    if f.remoteSQL(root, "SELECT complete FROM sync_state WHERE singleton=1") != "0" {
        t.Fatal("aborted sync falsely committed completion")
    }
    request := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "launch", Root: root, ProjectID: "interrupted", RunID: "blocked", Args: []string{"/bin/true"}}
    if _, err := f.client.Control(ctx, f.target, runner.Path, request, true); err == nil || err.Error() != "RUN_NOT_FOUND" {
        t.Fatal("unprepared run launched after aborted sync", err)
    }
    f.shell(`test ! -e "$1/runs/blocked"`, root)
    wait(t, 5*time.Second, func() bool {
        return exec.Command("docker", "exec", f.id, "/bin/sh", "-c", "! pgrep -u researcher -x rsync").Run() == nil
    })
    existing.Action = "status"
    if record, err := f.client.Control(ctx, f.target, runner.Path, existing, true); err != nil || record.Status != "running" {
        t.Fatal("cancel affected an accepted run", record, err)
    }
    if _, err := (ssh.Rsync{Client: f.client, Binary: binary}).Sync(ctx, f.target, runner.Path, project, input, true); err != nil {
        t.Fatal(err)
    }
    if f.remoteSQL(root, "SELECT complete FROM sync_state WHERE singleton=1") != "1" {
        t.Fatal("sync did not commit completion")
    }
    f.shell(`test -s "$1/cache/large.bin"`, root)
    f.shell(`grep -q 'print(1)' "$1/runs/existing/work/train.py"; grep -q 'print(2)' "$1/cache/train.py"; touch "$1/runs/existing/work/release"`, root)
    wait(t, 5*time.Second, func() bool {
        record, err := f.client.Control(ctx, f.target, runner.Path, existing, true)
        return err == nil && record.Status == "failed" && record.ExitCode != nil && *record.ExitCode == 7
    })
}

func TestSyncGuardrailsAndExcludeNegation(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    remoteRoot := "/home/researcher/sync-guardrails"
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

func TestSyncUploadPreservesSharedFilesAndRunEnvironmentPrivacy(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t) // Isolates HOME and USERPROFILE for every CLI invocation.
    project := stopProject(t, f)
    sourceFile(t, project, "loaf.toml", "shared_dirs = ['data']\n[run.env]\nINPUT_FILE = 'unused-default'\n")
    f.shell(`mkdir -p "$HOME/.local/bin"
cat >"$HOME/.local/bin/nvidia-smi" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >>"$HOME/nvidia-probe.log"
EOF
chmod 755 "$HOME/.local/bin/nvidia-smi"`)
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
    if code, out := cli(t, project, "sync", "--json"); code != 0 {
        t.Fatalf("sync: exit=%d %s", code, out)
    }
    f.shell(`test ! -e "$HOME/nvidia-probe.log"`)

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
