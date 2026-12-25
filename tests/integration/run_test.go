package integration

import (
    "bufio"
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "os"
    "os/exec"
    "path/filepath"
    "strings"
    "sync"
    "testing"
    "time"

    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/wire"
)

func runCLI(t *testing.T, project string, args ...string) execution.View {
    t.Helper()
    code, out := cli(t, project, args...)
    if code != 0 {
        t.Fatalf("%v: %d %s", args, code, out)
    }
    var response struct {
        Data execution.View `json:"data"`
    }
    if err := json.Unmarshal(out, &response); err != nil || response.Data.ID == "" {
        t.Fatal(string(out), err)
    }
    return response.Data
}

func fixtureProjectDir(t *testing.T, project string) string {
    t.Helper()
    code, out := cli(t, project, "machine", "use", "lab", "--json")
    var reply struct {
        Data struct {
            ID string `json:"project_id"`
        }
    }
    if code != 0 || json.Unmarshal(out, &reply) != nil || reply.Data.ID == "" {
        t.Fatal(string(out))
    }
    return "/home/researcher/.local/share/loaf/projects/" + reply.Data.ID
}

func TestProjectRunWaitSetupAndRecovery(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := t.TempDir()
    sourceFile(t, project, "loaf.toml", "[run]\n")
    sourceFile(t, project, "source.txt", "original")
    for _, args := range [][]string{{"machine", "add", "lab", "--ssh", "ssh -F " + ssh.Quote(f.config) + " fixture", "--json"}, {"machine", "use", "lab", "--json"}} {
        if code, out := cli(t, project, args...); code != 0 {
            t.Fatal(code, string(out))
        }
    }
    short := runCLI(t, project, "run", "--wait", "--timeout", "5s", "--json", "--", "/bin/sh", "-c", "printf '中文 ready\\n'; exit 7")
    if short.Status != "failed" || short.ExitCode == nil || *short.ExitCode != 7 || short.Log != nil || short.LogTail != "中文 ready\n" {
        t.Fatalf("short task: %+v", short)
    }
    literal := "space 中文 ; $(touch injected) 'quoted'"
    argv := runCLI(t, project, "run", "--wait", "--timeout", "5s", "--json", "--", "/bin/sh", "-c", `printf '%s' "$1"`, "--", literal)
    argvLog := runCLI(t, project, "logs", argv.ID, "--json").Log
    if argv.Status != "succeeded" || argv.Log != nil || argvLog == nil || argvLog.Text != literal {
        t.Fatalf("argv: %+v", argv)
    }
    f.shell(`test ! -e "$1/runs/$2/work/injected"`, argv.RemoteDir, argv.ID)
    sourceFile(t, project, "loaf.toml", "[run]\nsetup = \"export SETUP_PERSIST=kept; mkdir -p subdir && cd subdir; printf 'setup\\\\n'\"\ncommand = \"printf '%s|%s|%s' \\\"$EXPERIMENT\\\" \\\"${SETUP_PERSIST-unset}\\\" \\\"$(basename \\\"$PWD\\\")\\\"\"\n[run.env]\nEXPERIMENT = 'baseline'\nPRIVATE_VALUE = 'not-in-observations'\n")
    configured := runCLI(t, project, "run", "--wait", "--timeout", "5s", "--json")
    configuredLog := runCLI(t, project, "logs", configured.ID, "--json").Log
    if configured.Status != "succeeded" || configured.Log != nil || configuredLog == nil || !strings.Contains(configuredLog.Text, "baseline|kept|subdir") {
        t.Fatalf("setup: %+v", configured)
    }
    _, out := cli(t, project, "status", configured.ID, "--json")
    if bytes.Contains(out, []byte("not-in-observations")) || bytes.Contains(out, []byte("PRIVATE_VALUE")) {
        t.Fatalf("environment leaked: %s", out)
    }
    sourceFile(t, project, "loaf.toml", "[run]\nsetup = 'echo setup-failed; exit 9'\n")
    failed := runCLI(t, project, "run", "--wait", "--timeout", "5s", "--json", "--", "/bin/sh", "-c", "touch trained")
    if failed.Status != "failed" || failed.ExitCode == nil || *failed.ExitCode != 9 {
        t.Fatalf("setup failure: %+v", failed)
    }
    f.shell(`test ! -e "$1/runs/$2/work/trained"`, failed.RemoteDir, failed.ID)
    sourceFile(t, project, "loaf.toml", "[run]\n")
    sourceFile(t, project, "long.sh", "echo once >> launch-count\necho ready\necho ready >ready-for-wait\nwhile [ ! -f release ]; do sleep .05; done\necho final\nexit 7\n")
    code, out := cli(t, project, "run", "--wait", "--timeout", "200ms", "--json", "--", "/bin/sh", "long.sh")
    var timed struct {
        Data struct {
            execution.View
            TimedOut bool `json:"timed_out"`
        }
        Error struct{ Code string }
    }
    if code != 1 || json.Unmarshal(out, &timed) != nil || timed.Error.Code != "WAIT_TIMEOUT" || !timed.Data.TimedOut || timed.Data.ID == "" || timed.Data.Submission != "submitted" {
        t.Fatalf("long wait: %d %s", code, out)
    }
    long := timed.Data.View
    waitRunFile(t, f, long, "work/ready-for-wait")
    sourceFile(t, project, "long.sh", "echo changed\n")
    if code, out := cli(t, project, "sync", "--json"); code != 0 {
        t.Fatal(code, string(out))
    }
    f.shell(`grep -q 'echo final' "$1/runs/$2/work/long.sh"; grep -q changed "$1/cache/long.sh"; test "$(wc -l <"$1/runs/$2/work/launch-count")" -eq 1`, long.RemoteDir, long.ID)

    foreign := strings.Replace(fixtureProjectDir(t, project), "/.local/share/loaf/projects/", "/foreign/", 1)
    if code, out := cli(t, project, "machine", "add", "other", "--remote-dir", "/home/researcher/foreign", "--ssh", "ssh -F "+ssh.Quote(f.config)+" fixture", "--json"); code != 0 {
        t.Fatal(string(out))
    }
    if code, out := cli(t, project, "machine", "use", "other", "--json"); code != 0 {
        t.Fatal(string(out))
    }
    f.shell(`mkdir -p "$1"; echo keep >"$1/data"`, foreign)
    code, failedOutput := cli(t, project, "run", "--json", "--", "/bin/true")
    var preparation struct {
        Data execution.View `json:"data"`
    }
    if code != 1 || json.Unmarshal(failedOutput, &preparation) != nil || preparation.Data.ID == "" || preparation.Data.Submission != "preparing" {
        t.Fatal(code, string(failedOutput))
    }
    saved := runCLI(t, project, "status", preparation.Data.ID, "--local", "--json")
    if saved.ID != preparation.Data.ID || saved.Submission != "preparing" || saved.Status != "unknown" || saved.Target != "other" {
        t.Fatalf("preparation identity was not retained: %+v", saved)
    }
    latest := runCLI(t, project, "logs", long.ID, "--json")
    if latest.ID != long.ID || latest.Target != "lab" {
        t.Fatalf("latest changed on sync failure: %+v", latest)
    }

    // Cancel a real NDJSON observation after receiving a chunk. The run survives.
    streamCtx, cancelStream := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancelStream()
    cmd := exec.CommandContext(streamCtx, os.Getenv("LOAF_BIN"), "logs", long.ID, "-f", "--json")
    cmd.Dir = project
    cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+filepath.Join(project, "config"), "XDG_STATE_HOME="+filepath.Join(project, "state"), "LOAF_LANG=en")
    interruptibleCommand(cmd)
    pipe, err := cmd.StdoutPipe()
    if err != nil {
        t.Fatal(err)
    }
    var diagnostic bytes.Buffer
    cmd.Stderr = &diagnostic
    if err := cmd.Start(); err != nil {
        t.Fatal(err)
    }
    scanner := bufio.NewScanner(pipe)
    scanner.Buffer(make([]byte, 1024), 2<<20)
    if !scanner.Scan() || !json.Valid(scanner.Bytes()) {
        cancelStream()
        _ = cmd.Wait()
        t.Fatal("no JSON stream chunk", scanner.Err(), diagnostic.String())
    }
    if err := interruptCommand(t, cmd); err != nil {
        t.Fatal(err)
    }
    sawCanceled := false
    for scanner.Scan() {
        if bytes.Contains(scanner.Bytes(), []byte(`"code":"OBSERVATION_CANCELED"`)) {
            sawCanceled = true
        }
    }
    err = cmd.Wait()
    if !sawCanceled || diagnostic.Len() != 0 {
        t.Fatal("cancellation did not preserve JSON observation result", err, diagnostic.String())
    }
    observed := runCLI(t, project, "status", long.ID, "--json")
    if observed.Status != "running" {
        t.Fatalf("log cancellation stopped training: %+v", observed)
    }
    f.shell(`touch "$1/runs/$2/work/release"`, long.RemoteDir, long.ID)
    done := runCLI(t, project, "wait", long.ID, "--timeout", "5s", "--json")
    if done.Status != "failed" || done.ExitCode == nil || *done.ExitCode != 7 || !strings.Contains(done.LogTail, "final") {
        t.Fatalf("retained result: %+v", done)
    }
    code, follow := cliNDJSON(t, project, "logs", long.ID, "-f", "--json")
    if code != 0 || !bytes.Contains(follow, []byte(`"type":"end"`)) || !bytes.Contains(follow, []byte("final")) {
        t.Fatal(code, string(follow))
    }
    t.Log("public packaged CLI: bounded wait, argv, setup failure, source isolation, target binding, canceled follow, retained exit and final NDJSON passed")
}

func cliNDJSON(t *testing.T, project string, args ...string) (int, []byte) {
    t.Helper()
    cmd := exec.Command(os.Getenv("LOAF_BIN"), args...)
    cmd.Dir = project
    cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+filepath.Join(project, "config"), "XDG_STATE_HOME="+filepath.Join(project, "state"), "LOAF_LANG=en")
    out, err := cmd.Output()
    code := 0
    if err != nil {
        var exit *exec.ExitError
        if !errors.As(err, &exit) {
            t.Fatal(err)
        }
        code = exit.ExitCode()
    }
    decoder := json.NewDecoder(bytes.NewReader(out))
    for decoder.More() {
        var v any
        if err := decoder.Decode(&v); err != nil {
            t.Fatal(err, string(out))
        }
    }
    return code, out
}

func TestPreparedLaunchClaimsAndStopDuringSetup(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    bootstrap := execution.Bootstrap{Remote: f.client}
    report, err := f.client.Preflight(ctx, f.target, "~/prepared", true)
    if err != nil {
        t.Fatal(err)
    }
    info, err := bootstrap.Verify(ctx, f.target, report.Arch, true)
    if err != nil {
        t.Fatal(err)
    }
    // Native rsync receives and prepares the run before either activation.
    project := t.TempDir()
    sourceFile(t, project, "source.txt", "original")
    sender := ssh.Rsync{Client: f.client, Binary: "rsync"}
    root := "/home/researcher/prepared 中文"
    input := ssh.SyncInput{Root: root, ProjectID: "project", RunID: "claim", Paths: []string{"source.txt"}}
    if _, err := sender.Sync(ctx, f.target, info.Path, project, input, true); err != nil {
        t.Fatal(err)
    }
    if _, err := sender.Sync(ctx, f.target, info.Path, project, input, true); err == nil {
        t.Fatal("receiver copy failure was hidden by native rsync")
    }
    // Repair the cache dirtied by failed finalization without altering the copy.
    repair := input
    repair.RunID = ""
    if _, err := sender.Sync(ctx, f.target, info.Path, project, repair, true); err != nil {
        t.Fatal(err)
    }
    f.shell(`printf changed >"$1/cache/source.txt"`, root)
    request := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "launch", Root: root, ProjectID: "project", RunID: "claim", Args: []string{"/bin/sh", "-c", "echo once >> count; while [ ! -f release ]; do sleep .05; done"}}
    var wg sync.WaitGroup
    errs := make(chan error, 2)
    for i := 0; i < 2; i++ {
        wg.Add(1)
        go func() {
            defer wg.Done()
            _, err := f.client.Control(ctx, f.target, info.Path, request, true)
            errs <- err
        }()
    }
    wg.Wait()
    close(errs)
    for err := range errs {
        if err != nil && err.Error() != "SUBMISSION_UNKNOWN" {
            t.Fatal(err)
        }
    }
    f.shell(`test "$(cat "$1/runs/claim/work/source.txt")" = original; test "$(wc -l <"$1/runs/claim/work/count")" -eq 1; touch "$1/runs/claim/work/release"`, root)
    input.RunID = "setup-stop"
    if _, err := sender.Sync(ctx, f.target, info.Path, project, input, true); err != nil {
        t.Fatal(err)
    }
    request.RunID = "setup-stop"
    request.Setup = "echo setup-ready; while [ ! -f release-setup ]; do sleep .05; done"
    request.Args = []string{"/bin/sh", "-c", "touch trained"}
    r, err := f.client.Control(ctx, f.target, info.Path, request, true)
    if err != nil || r.Status != "running" {
        t.Fatal(r, err)
    }
    request.Action = "stop"
    if _, err := f.client.Control(ctx, f.target, info.Path, request, true); err != nil {
        t.Fatal(err)
    }
    request.Action = "status"
    wait(t, 5*time.Second, func() bool {
        r, err = f.client.Control(ctx, f.target, info.Path, request, true)
        return err == nil && r.Status == "stopped"
    })
    f.shell(`test ! -e "$1/runs/setup-stop/work/trained"`, root)
}

func TestPackagedCPUExamples(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    packageDir := filepath.Dir(os.Getenv("LOAF_BIN"))
    if _, err := os.Stat(filepath.Join(packageDir, "skills", "loaf", "SKILL.md")); err != nil {
        t.Fatal("packaged Skill missing", err)
    }
    for _, example := range []string{"cpu", "setup"} {
        project := t.TempDir()
        if err := os.CopyFS(project, os.DirFS(filepath.Join(packageDir, "examples", example))); err != nil {
            t.Fatal(err)
        }
        for _, args := range [][]string{{"machine", "add", "lab", "--ssh", "ssh -F " + ssh.Quote(f.config) + " fixture", "--json"}, {"machine", "use", "lab", "--json"}} {
            if code, out := cli(t, project, args...); code != 0 {
                t.Fatal(code, string(out))
            }
        }
        ran := runCLI(t, project, "run", "--wait", "--timeout", "5s", "--json")
        if ran.Status != "succeeded" || ran.ExitCode == nil || *ran.ExitCode != 0 {
            t.Fatalf("example %s: %+v", example, ran)
        }
        f.shell(`test -d "$1/runs/$2/work/outputs"`, ran.RemoteDir, ran.ID)
        listedCode, listed := cli(t, project, "status", "--json")
        if listedCode != 0 || !bytes.Contains(listed, []byte(ran.ID)) {
            t.Fatal(listedCode, string(listed))
        }
        logCode, log := cli(t, project, "logs", ran.ID, "--json")
        if logCode != 0 || !bytes.Contains(log, []byte(ran.ID)) {
            t.Fatal(logCode, string(log))
        }
        pulled := pullCLI(t, project, 0, ran.ID, "--json")
        name, want := "result.txt", "result=42\n"
        if example == "setup" {
            name, want = "experiment.txt", "baseline\n"
        }
        if data, err := os.ReadFile(filepath.Join(pulled.Destination, "outputs", name)); err != nil || string(data) != want {
            t.Fatal("packaged example output unusable", string(data), err)
        }
        if example == "cpu" {
            human := exec.Command(os.Getenv("LOAF_BIN"), "--lang", "zh-Hans", "run", "--wait")
            human.Dir = project
            human.Env = append(os.Environ(), "XDG_CONFIG_HOME="+filepath.Join(project, "config"), "XDG_STATE_HOME="+filepath.Join(project, "state"))
            var output, progress bytes.Buffer
            human.Stdout = &output
            human.Stderr = &progress
            if err := human.Run(); err != nil || !strings.Contains(progress.String(), "正在同步") || !strings.Contains(progress.String(), "远端已接管") || strings.Count(output.String(), "CPU example started") != 1 || !strings.Contains(output.String(), "成功") {
                t.Fatal(err, output.String(), progress.String())
            }
            t.Logf("human Chinese run output:\n%s%s", progress.String(), output.String())
        }
    }
}

func TestRunMaxRuntimeAndSetupArgv(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)

    code, out := cli(t, project, "run", "--dry-run", "--json", "--", "echo", "not-submitted")
    if code != 0 || !bytes.Contains(out, []byte(`"dry_run":true`)) || !bytes.Contains(out, []byte(`"args":["echo","not-submitted"]`)) || bytes.Contains(out, []byte(`"provenance"`)) {
        t.Fatal(code, string(out))
    }
    limited := runCLI(t, project, "run", "--max-runtime", "1s", "--wait", "--timeout", "20s", "--json", "--", "/bin/sleep", "30")
    if limited.Status != "stopped" || limited.Reason != "MAX_RUNTIME_EXCEEDED" || limited.CompletedAt == nil {
        t.Fatalf("Supervisor did not stop the workload at its runtime cap: %+v", limited)
    }

    sourceFile(t, project, "loaf.toml", "[run]\nsetup = \". ./check_args.sh\"\n")
    sourceFile(t, project, "check_args.sh", "if [ \"$#\" -ne 0 ]; then exit 23; fi\nprintf 'setup-zero-args\\n'\n")
    setup := runCLI(t, project, "run", "--wait", "--timeout", "20s", "--json", "--", "/bin/sh", "-c",
        "printf \"ARGS=%s:%s\\n\" \"$1\" \"$2\"", "_", "foo", "bar")
    setupLog := runCLI(t, project, "logs", setup.ID, "--json").Log
    if setup.Status != "succeeded" || setup.Log != nil || setupLog == nil || setupLog.Text != "setup-zero-args\nARGS=foo:bar\n" {
        t.Fatalf("setup ran with leaked argv, or workload argv changed: %+v", setup)
    }

}

// Simulate a restored remote directory owned by another project.
func TestProjectMismatchRecovery(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    owner, other := stopProject(t, f), stopProject(t, f)
    owned, conflict := fixtureProjectDir(t, owner), fixtureProjectDir(t, other)
    if owned == conflict {
        t.Fatal("two local roots shared storage")
    }
    sourceFile(t, owner, "owner.txt", "keep")
    if code, out := cli(t, owner, "sync", "--json"); code != 0 {
        t.Fatal(string(out))
    }
    f.shell(`cp -a "$1" "$2"`, owned, conflict)
    if code, out := cli(t, other, "sync", "--json"); code != 1 || !bytes.Contains(out, []byte(`"code":"PROJECT_MISMATCH"`)) ||
        !bytes.Contains(out, []byte("--remote-dir")) || bytes.Contains(out, []byte("launch request")) {
        t.Fatalf("standalone sync: exit=%d %s", code, out)
    }
    queueCLI(t, other, "enable", "--slots", "1")
    for _, mode := range []string{"direct", "queue"} {
        args := []string{"run", "--job-key", mode, "--json"}
        if mode == "direct" {
            args = append(args, "--direct")
        }
        code, out := cli(t, other, append(args, "--", "/bin/sh", "-c", "touch /home/researcher/should-not-start")...)
        var reply struct {
            Data    execution.View
            Error   struct{ Code, Stage, Message, Hint string }
            Actions []struct {
                Command              []string
                RequiresConfirmation bool `json:"requires_confirmation"`
            }   `json:"next_actions"`
        }
        if code != 1 || json.Unmarshal(out, &reply) != nil || reply.Error.Code != "PROJECT_MISMATCH" || reply.Error.Stage != "sync" ||
            reply.Data.ID == "" || reply.Data.Reason != "NOT_SUBMITTED" || reply.Data.Submission != "preparing" ||
            !strings.Contains(reply.Error.Hint, "--remote-dir") || !strings.Contains(reply.Error.Hint, reply.Data.ID) ||
            !bytes.Contains(out, []byte(`"failure_kind":"configuration"`)) ||
            strings.Contains(string(out), "should-not-start") {
            t.Fatalf("%s: exit=%d %s", mode, code, out)
        }
        id := reply.Data.ID
        if mode == "direct" {
            if len(reply.Actions) != 0 || !strings.Contains(reply.Error.Message, "No launch request") {
                t.Fatal(string(out))
            }
            code, observed := cli(t, other, "status", id, "--json")
            if code != 1 || !bytes.Contains(observed, []byte(`"query_error":"PROJECT_MISMATCH"`)) ||
                bytes.Contains(observed, []byte("SSH")) || bytes.Contains(observed, []byte("NOT_SUBMITTED")) {
                t.Fatalf("a new query cannot attest to an earlier launch: %d %s", code, observed)
            }
        } else {
            if len(reply.Actions) != 1 || !reply.Actions[0].RequiresConfirmation ||
                strings.Join(reply.Actions[0].Command, " ") != "loaf stop "+id || !strings.Contains(reply.Error.Message, "no enqueue request") {
                t.Fatal(string(out))
            }
            stopped := runCLI(t, other, "stop", id, "--json")
            if stopped.ID != id || !stopped.QueueCanceled() {
                t.Fatalf("could not abandon queue preparation: %+v", stopped)
            }
        }
        saved := runCLI(t, other, "status", id, "--local", "--json")
        if saved.ID != id || saved.Reason == "NOT_SUBMITTED" || saved.JobKey != mode {
            t.Fatal(saved)
        }
        if code, out := cli(t, other, "run", "--job-key", mode, "--json", "--", "true"); code != 1 ||
            !bytes.Contains(out, []byte(`"code":"JOB_KEY_EXISTS"`)) || !bytes.Contains(out, []byte(id)) {
            t.Fatal(code, string(out))
        }
    }
    f.shell(`test "$(cat "$1/cache/owner.txt")" = keep && test ! -e /home/researcher/should-not-start && mv "$1" "$1.preserved"`, conflict)
    recovered := runCLI(t, other, "run", "--job-key", "new-attempt", "--wait", "--timeout", "5s", "--json", "--", "/bin/true")
    if recovered.Status != "succeeded" || recovered.RemoteDir != conflict {
        t.Fatalf("expected an independent project directory: %+v", recovered)
    }
}
