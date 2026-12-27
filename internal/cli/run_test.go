package cli

import (
    "bytes"
    "context"
    "encoding/json"
    "fmt"
    "maps"
    "os"
    "path/filepath"
    "reflect"
    "slices"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/i18n"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

func TestFinishedCloudRunSuggestsConfirmedShutdownByID(t *testing.T) {
    v := execution.View{ID: "r_000000000000000000000001", Status: "succeeded", Target: "gpu"}
    v.Ref.Connection.Cloud = &cloud.Binding{}
    p := &presenter{}
    actions, err := p.runNextActions(v, nil)
    if err != nil || len(actions) != 2 || actions[0].Kind != "pull" || actions[1].Kind != "stop_instance" || !actions[1].RequiresConfirmation ||
        !slices.Equal(actions[1].Command, []string{"loaf", "cloud", "stop", "--run", v.ID}) {
        t.Fatal(actions, err)
    }
    if actions, err := (&presenter{outsideProject: true}).runNextActions(v, nil); err != nil || len(actions) != 1 || actions[0].Kind != "pull" {
        t.Fatal(actions, err)
    }
    v.Status = "stopped"
    if actions, err := p.runNextActions(v, nil); err != nil || len(actions) != 1 || actions[0].Kind != "logs" {
        t.Fatal(actions, err)
    }
}

func TestRunNextActionsMatchAvailabilityAndSubmission(t *testing.T) {
    now := time.Now()
    const id = "r_000000000000000000000001"
    for _, tc := range []struct {
        name string
        view execution.View
        want [][]string
    }{
        {name: "running", view: execution.View{Status: "running"}, want: [][]string{{"loaf", "status", id}, {"loaf", "logs", id, "-f"}}},
        {name: "queued", view: execution.View{Status: "queued", Submission: "queued"}, want: [][]string{{"loaf", "wait", id}}},
        {name: "succeeded", view: execution.View{Status: "succeeded"}, want: [][]string{{"loaf", "pull", id}}},
        {name: "failed", view: execution.View{Status: "failed"}, want: [][]string{{"loaf", "logs", id}}},
        {name: "lost", view: execution.View{Status: "lost", Reason: "HOST_REBOOTED"}, want: [][]string{{"loaf", "logs", id}}},
        {name: "preparing", view: execution.View{Submission: "preparing", Status: "unknown"}, want: [][]string{{"loaf", "status", id, "--local"}}},
        {name: "unconfirmed", view: execution.View{Submission: "uncertain", Status: "running"}, want: [][]string{{"loaf", "status", id}}},
        {name: "lost-enqueue", view: execution.View{Status: "queued", Submission: "uncertain", Ref: task.RunRef{QueueTargetID: "queue"}}, want: [][]string{{"loaf", "status", id}}},
        {name: "preparing-queued", view: execution.View{Status: "unknown", Submission: "preparing", Ref: task.RunRef{QueueTargetID: "queue"}}, want: [][]string{{"loaf", "status", id, "--local"}}},
        {name: "query-failed", view: execution.View{Status: "unknown", QueryError: "SSH_FAILED"}, want: [][]string{{"loaf", "status", id}}},
        {name: "cleaned-success", view: execution.View{Status: "succeeded", CleanedAt: &now}},
        {name: "partial-deletion", view: execution.View{Status: "succeeded", CleanupPending: true}},
    } {
        t.Run(tc.name, func(t *testing.T) {
            tc.view.ID = id
            actions, err := (&presenter{}).runNextActions(tc.view, nil)
            if err != nil || len(actions) != len(tc.want) {
                t.Fatal(actions, err)
            }
            for i, action := range actions {
                if tc.view.Submission == "preparing" && action.Kind != "status" {
                    t.Fatal(action)
                }
                if !reflect.DeepEqual(action.Command, tc.want[i]) || action.RequiresConfirmation {
                    t.Fatal(action, tc.want[i])
                }
            }
            for _, lang := range []string{"en", "zh-Hans"} {
                locale, err := i18n.New(lang, nil)
                if err != nil {
                    t.Fatal(err)
                }
                out, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
                p := &presenter{command: "status", locale: locale, out: out, err: diagnostic}
                if code := p.finish(tc.view, nil); code != 0 || diagnostic.Len() != 0 {
                    t.Fatal(code, out, diagnostic)
                }
                for _, argv := range tc.want {
                    display, _ := commandDisplay(argv)
                    if strings.Count(out.String(), display) != 1 {
                        t.Fatal("missing or repeated action", argv, out)
                    }
                }
                if len(tc.want) == 0 && strings.Contains(out.String(), "loaf ") {
                    t.Fatal("reclaimed payload suggested a data operation", out)
                }
            }
        })
    }
}

func TestRunAndSingleStatusJSONShareSuggestedArgv(t *testing.T) {
    for _, lang := range []string{"en", "zh-Hans"} {
        o, remote := runFixture(t)
        for _, args := range [][]string{{"run", "--", "fixture-command"}, {"status"}} {
            if args[0] == "status" {
                args = append(args, remote.req.RunID)
            }
            code, out, diagnostic := run(t, o, append([]string{"--lang", lang, "--json"}, args...)...)
            var result struct {
                Data        execution.View `json:"data"`
                NextActions []nextAction   `json:"next_actions"`
            }
            if err := json.Unmarshal([]byte(out), &result); err != nil || code != 0 || diagnostic != "" {
                t.Fatal(code, out, diagnostic, err)
            }
            if len(result.NextActions) != 1 || !reflect.DeepEqual(result.NextActions[0].Command, []string{"loaf", "logs", result.Data.ID}) {
                t.Fatal("failed task must suggest its own log, not a new submission", out)
            }
        }
    }
}

func TestRunEnvironmentsReachLaunchWithoutAppearingInResults(t *testing.T) {
    o, remote := runFixture(t)
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("[run.env]\nBASE='from-project-private'\nOVERRIDE='old-private'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    flags := []string{"run", "-e", "OVERRIDE=new-private=a,b", "--env=EMPTY=", "--env", "TOKEN=flag-private"}
    workload := []string{"python", "-e", "workload-only", "--env=literal"}
    args := func(extra ...string) []string {
        return slices.Concat(flags, extra, []string{"--"}, workload)
    }
    checkPrivate := func(out, diagnostic string) {
        t.Helper()
        for _, secret := range []string{"from-project-private", "old-private", "new-private", "flag-private"} {
            if strings.Contains(out+diagnostic, secret) {
                t.Fatalf("environment value in public output: %s %s", out, diagnostic)
            }
        }
    }
    code, out, stderr := run(t, o, args("--dry-run", "--json")...)
    var preview struct{ Data execution.RunPreview }
    keys := []string{"BASE", "EMPTY", "OVERRIDE", "TOKEN"}
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &preview) != nil ||
        !slices.Equal(preview.Data.EnvironmentKeys, keys) || !slices.Equal(preview.Data.Args, workload) || strings.Contains(out, `"provenance"`) {
        t.Fatal(code, out, stderr)
    }
    checkPrivate(out, stderr)
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, args("--dry-run", "--lang", lang)...)
        if code != 0 || stderr != "" || !strings.Contains(out, "BASE EMPTY OVERRIDE TOKEN") {
            t.Fatal(code, out, stderr)
        }
        checkPrivate(out, stderr)
    }
    for _, flags := range [][]string{{"--json"}, {"--lang", "en"}} {
        code, out, stderr := run(t, o, args(flags...)...)
        want := map[string]string{"BASE": "from-project-private", "OVERRIDE": "new-private=a,b", "EMPTY": "", "TOKEN": "flag-private"}
        if code != 0 || !maps.Equal(remote.req.Env, want) || !slices.Equal(remote.req.Args, workload) {
            t.Fatal(code, out, stderr, remote.req)
        }
        checkPrivate(out, stderr)
    }
    for _, bad := range []string{"missing-equals-private", "BAD-KEY=malformed-private"} {
        code, out, stderr := run(t, o, "run", "--env="+bad, "--dry-run", "--json", "--", "true")
        if code != 2 || stderr != "" || !strings.Contains(out, `"argument":"--env"`) ||
            strings.Contains(out, "private") {
            t.Fatal(code, out, stderr)
        }
    }
}

func TestRunJobKeyConflictPointsToOriginalRun(t *testing.T) {
    o, remote := runFixture(t)
    o.Runs.Observations = o.State
    args := []string{"run", "--wait", "--job-key=pilot/1"}
    if code, out, diagnostic := run(t, o, slices.Concat(args, []string{"--json", "--", "original"})...); code != 0 || diagnostic != "" {
        t.Fatal(code, out, diagnostic)
    }
    id := remote.req.RunID
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, slices.Concat(args, []string{"--lang", lang, "--json", "--", "duplicate"})...)
        var result struct {
            Error       errorView
            Data        execution.View
            NextActions []nextAction `json:"next_actions"`
        }
        if code != 1 || stderr != "" || json.Unmarshal([]byte(out), &result) != nil ||
            result.Error.Code != "JOB_KEY_EXISTS" || result.Error.ExistingRunID != id || result.Data.ID != id ||
            result.Data.Status != "failed" || result.Data.ExitCode == nil || *result.Data.ExitCode != 7 ||
            len(result.NextActions) != 1 || !slices.Equal(remote.req.Args, []string{"original"}) {
            t.Fatal(code, out, stderr, remote.req)
        }
        action := result.NextActions[0]
        if action.Kind != "status" || action.RequiresConfirmation || !slices.Equal(action.Command, []string{"loaf", "status", id}) {
            t.Fatalf("wrong recovery command: %+v", action)
        }
        code, out, stderr = run(t, o, slices.Concat(args, []string{"--lang", lang, "--", "duplicate"})...)
        if code != 1 || stderr == "" || strings.Count(out, "loaf status "+id) != 1 {
            t.Fatal(code, out, stderr)
        }
    }
}

type runSender struct{ err error }

func (s runSender) Sync(context.Context, config.Target, string, string, ssh.SyncInput, bool) (ssh.Transfer, error) {
    return ssh.Transfer{}, s.err
}

func (runSender) Upload(context.Context, config.Target, string, string, ssh.UploadInput, bool) (ssh.Transfer, error) {
    panic("unexpected upload")
}

type runRemote struct {
    req    wire.Request
    failID string
}

func (r *runRemote) Control(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (*wire.RunRecord, error) {
    r.req = req
    return r.record(req), nil
}
func (r *runRemote) record(req wire.Request) *wire.RunRecord {
    code := 7
    return &wire.RunRecord{FormatVersion: 1, Request: req, Status: "failed", Phase: "command", SupervisorPID: 123, ExitCode: &code}
}
func (r *runRemote) Observe(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
    if req.RunID == r.failID {
        return wire.Observation{}, fault.New("SSH_FAILED", "ssh_failed", nil)
    }
    return wire.Observation{Record: r.record(req), Log: wire.LogChunk{Text: "中文 log\n", Offset: 11}}, nil
}

func (r *runRemote) Follow(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool, emit func(wire.LogEvent) error) error {
    if err := emit(wire.LogEvent{Type: "chunk", Record: r.record(req), Log: wire.LogChunk{Text: "中文 log\n", Offset: 11}}); err != nil {
        return err
    }
    return emit(wire.LogEvent{Type: "end", Record: r.record(req), Log: wire.LogChunk{Offset: 11}})
}

func runFixture(t *testing.T) (testOptions, *runRemote) {
    t.Helper()
    o := fixture(t)
    remote := &runRemote{}
    o.Runs = &execution.Service{Index: o.State, Check: checkReport(ssh.Report{Arch: "aarch64", RemoteDir: "/remote/project"}), Runner: func(context.Context, config.Target, string, bool) (string, error) { return "/remote/runner", nil }, Send: runSender{}, Remote: remote}
    if code, out, stderr := run(t, o, "machine", "add", "lab", "--ssh", "lab", "--json"); code != 0 {
        t.Fatal(out, stderr)
    }
    if code, out, stderr := run(t, o, "machine", "use", "lab", "--json"); code != 0 {
        t.Fatal(out, stderr)
    }
    return o, remote
}

func TestRunPublicContractsAndLiteralArgv(t *testing.T) {
    o, remote := runFixture(t)
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, "--lang", lang, "run", "--wait", "--json", "--", "python", "a b.py", "--lang", "not-a-cli-flag")
        if code != 0 || stderr != "" {
            t.Fatal(code, out, stderr)
        }
        var response struct {
            OK   bool           `json:"ok"`
            Data execution.View `json:"data"`
        }
        if err := json.Unmarshal([]byte(out), &response); err != nil || !response.OK || response.Data.Status != "failed" || response.Data.ExitCode == nil || *response.Data.ExitCode != 7 {
            t.Fatal(out, err)
        }
        if len(remote.req.Args) != 4 || remote.req.Args[1] != "a b.py" || remote.req.Args[3] != "not-a-cli-flag" {
            t.Fatal(remote.req)
        }
        var waited struct{ Data execution.View }
        code, resumed, stderr := run(t, o, "wait", response.Data.ID, "--json")
        if code != 0 || stderr != "" || json.Unmarshal([]byte(resumed), &waited) != nil || waited.Data.ID != response.Data.ID ||
            *waited.Data.TimedOut || waited.Data.Log != nil || response.Data.Log != nil ||
            waited.Data.LogTail != "中文 log\n" || waited.Data.LogTail != response.Data.LogTail || !strings.Contains(out, `"timed_out":false`) {
            t.Fatal(out, resumed, stderr)
        }
        code, out, stderr = run(t, o, "--lang", lang, "logs", remote.req.RunID, "-f", "--json")
        if code != 0 || stderr != "" || len(strings.Split(strings.TrimSpace(out), "\n")) != 2 || !strings.Contains(out, `"type":"end"`) {
            t.Fatal(code, out, stderr)
        }
        for _, command := range []string{"run", "status", "logs"} {
            if code, out, stderr := run(t, o, "--lang", lang, command, "--help"); code != 0 || out == "" || stderr != "" {
                t.Fatal(command, out, stderr)
            } else if command == "logs" && strings.Contains(out, "--target") {
                t.Fatal("query help advertises target redirection", out)
            }
        }
    }
    for _, args := range [][]string{{"run", "--json", "python"}, {"run", "--wait", "-1s", "--json"}, {"run", "--wait=0s", "--json"}, {"run", "--queue", "--direct", "--json", "--", "true"}, {"status", "--wait", "1s", "--json"}, {"status", "--limit", "0", "--json"}, {"logs", "--tail", "-1", "--json"}, {"logs", "--target", "lab", "--json"}} {
        code, out, stderr := run(t, o, args...)
        if code != 2 || stderr != "" || !json.Valid([]byte(out)) {
            t.Fatal(args, code, out, stderr)
        }
    }
}

func configureRunWebhook(t *testing.T, o testOptions) {
    t.Helper()
    global, err := os.ReadFile(o.Config.ConfigFile)
    if err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(o.Config.ConfigFile, append(global, []byte("\n[notify]\nwebhook='https://example.invalid/terminal'\n")...), 0600); err != nil {
        t.Fatal(err)
    }
}

func TestRunMaxRuntimeAndWebhookIdentityReachWire(t *testing.T) {
    o, remote := runFixture(t)
    configureRunWebhook(t, o)
    code, out, stderr := run(t, o, "run", "--max-runtime", "1ns",
        "--job-key", "train/pilot-1", "--json", "--", "true")
    if code != 0 || stderr != "" || remote.req.MaxRuntimeMillis != 1 || remote.req.JobKey != "train/pilot-1" ||
        remote.req.Target != "lab" || remote.req.WebhookURL != "https://example.invalid/terminal" {
        t.Fatal(code, out, stderr, remote.req)
    }
    launched := remote.req.RunID
    for _, input := range []struct{ flag, value, message string }{
        {"--max-runtime", "169h", "168h"},
        {"--max-runtime", "bad", "168h"},
    } {
        code, out, stderr = run(t, o, "run", "--lang", "en", input.flag, input.value, "--json", "--", "true")
        if code != 2 || stderr != "" || !strings.Contains(out, input.message) || remote.req.RunID != launched {
            t.Fatal(input, code, out, stderr, remote.req)
        }
    }
}

func TestHumanWaitShowsFailureTailOnce(t *testing.T) {
    o, remote := runFixture(t)
    code, out, stderr := run(t, o, "--lang", "zh-Hans", "run", "--wait", "--", "python", "train.py")
    if code != 0 || strings.Count(out, "中文 log") != 1 || !strings.Contains(out, "失败") || !strings.Contains(stderr, "正在同步") || !strings.Contains(stderr, "远端已接管") {
        t.Fatal(code, out, stderr)
    }
    os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("[run]\ncommand = 'python train.py'\n"), 0600)
    code, out, stderr = run(t, o, "run", "--json")
    if code != 0 || stderr != "" || strings.Contains(out, `"log"`) {
        t.Fatal(code, out, stderr)
    }
    code, out, stderr = run(t, o, "logs", remote.req.RunID, "--json")
    if code != 0 || stderr != "" || !strings.Contains(out, "中文 log") {
        t.Fatal(code, out, stderr)
    }
    if code, out, stderr = run(t, o, "status", "--json"); code != 0 || stderr != "" || !strings.Contains(out, fmt.Sprintf(`"total":%d`, 2)) {
        t.Fatal(code, out, stderr)
    }
}

func TestRunPriorityIsOptionalAndCannotBypassTheQueue(t *testing.T) {
    o, _ := runFixture(t)
    for _, n := range []int{-1, 0, 10} {
        code, out, stderr := run(t, o, "run", "--dry-run", "--priority", fmt.Sprint(n), "--json", "--", "train", "--priority", "123")
        var result struct{ Data execution.RunPreview }
        if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &result) != nil || result.Data.Priority == nil ||
            *result.Data.Priority != n || !slices.Equal(result.Data.Args, []string{"train", "--priority", "123"}) {
            t.Fatal(code, out, stderr)
        }
    }
    code, out, stderr := run(t, o, "run", "--dry-run", "--priority", "0", "--direct", "--json", "--", "true")
    if code == 0 || !strings.Contains(out, "conflicting_arguments") {
        t.Fatal(code, out, stderr)
    }
}

func TestRunPreviewIncludesExplicitSubmissionPolicy(t *testing.T) {
    o, _ := runFixture(t)
    configureRunWebhook(t, o)
    code, out, stderr := run(t, o, "run", "--dry-run", "--push", "--auto-stop", "--allow-large", "--checksum=true", "--json", "--", "python", "train.py")
    var previewEnv struct {
        OK   bool                 `json:"ok"`
        Data execution.RunPreview `json:"data"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &previewEnv) != nil || !previewEnv.OK || !previewEnv.Data.Push || !previewEnv.Data.AutoStop || !previewEnv.Data.Webhook || strings.Contains(out, "example.invalid") || !previewEnv.Data.Source.Checksum || !previewEnv.Data.Source.AllowLarge {
        t.Fatal(code, out, stderr, previewEnv)
    }
}

func TestRunPreviewIsFullyOfflineRedactedAndPreservesExplicitZero(t *testing.T) {
    o := fixture(t)
    code, out, stderr := run(t, o, "machine", "add", "lab", "--ssh", "host-secret", "--json")
    if code != 0 {
        t.Fatal(out, stderr)
    }
    global, _ := os.ReadFile(o.Config.ConfigFile)
    _ = os.WriteFile(o.Config.ConfigFile, append(global, []byte("\n[run]\nmax_runtime='3h'\n")...), 0600)
    _ = os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("[run]\ncommand='printf done'\nmax_runtime='1h'\n[run.env]\nPRIVATE='must-not-print-value'\n[outputs]\npaths=['custom']\n"), 0600)
    _ = os.WriteFile(filepath.Join(o.CWD, "actual.py"), []byte("print('x')"), 0600)
    _ = os.WriteFile(filepath.Join(o.CWD, ".env"), []byte("credential-secret"), 0600)
    o.Runs = nil
    o.Checker = nil
    code, out, stderr = run(t, o, "run", "--target", "lab", "--dry-run", "--max-runtime", "0s", "--json")
    var r struct {
        Data execution.RunPreview `json:"data"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &r) != nil || !r.Data.DryRun || r.Data.Push || r.Data.Wait ||
        r.Data.MaxRuntimeMillis != 0 || strings.Contains(out, `"max_runtime_millis"`) || strings.Contains(out, `"provenance"`) || r.Data.Source.Bytes <= 0 || r.Data.Source.Files <= 0 {
        t.Fatal(code, out, stderr)
    }
    for _, secret := range []string{"must-not-print-value", "credential-secret", "host-secret", "credential_ref", "run_id", "actual.py", "existing_project_id", "remote_directory", "excluded"} {
        if strings.Contains(out, secret) {
            t.Fatal("preview leaked", secret, out)
        }
    }
    if _, err := os.Stat(o.State.Path); !os.IsNotExist(err) {
        t.Fatal("preview created state", err)
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr = run(t, o, "run", "--target", "lab", "--dry-run", "--push", "--lang", lang, "--", "echo", "literal")
        if code != 0 || stderr != "" || !strings.Contains(out, "literal") || !strings.Contains(out, "1h0m0s") || !strings.Contains(out, map[string]string{"en": "editable remote project", "zh-Hans": "刷新远端调试目录"}[lang]) {
            t.Fatal(code, out, stderr)
        }
    }
    _ = os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("target='lab'"), 0600)
    code, out, stderr = run(t, o, "run", "--target", "lab", "--dry-run", "--json")
    if code != 2 || stderr != "" {
        t.Fatal(code, out, stderr)
    }
}

func TestTerminalRunKeepsProgramFlagsAndAllowsSSHInput(t *testing.T) {
    o, _ := runFixture(t)
    remote := &acceptedObservationFailure{}
    o.Runs.Remote = remote
    checked := false
    o.Runs.Check = checkStub(func(ctx context.Context, target config.Target, dir string, batch bool) (ssh.Report, error) {
        if batch {
            t.Fatal("terminal run disabled native SSH input")
        }
        checked = true
        return readySSHReport(ctx, target, dir, batch)
    })
    o.Interactive, o.In = true, noInput{t}
    code, out, stderr := run(t, o, "run", "--", "echo", "-i", "--interactive", "--json")
    if code != 0 || out == "" || !checked || remote.launches != 1 || len(remote.req.Args) != 4 || strings.Join(remote.req.Args, "|") != "echo|-i|--interactive|--json" {
        t.Fatal(code, out, stderr, remote.req.Args, remote.launches)
    }
}

func TestRunSyncFailureExplainsOriginalAttempt(t *testing.T) {
    for _, lang := range []string{"en", "zh-Hans"} {
        for _, fixed := range []bool{true, false} {
            o, remote := runFixture(t)
            failure := fault.New("PROJECT_MISMATCH", "sync_mismatch", map[string]any{"Detail": "diagnostic"})
            failure.Hint = "sync_directory_hint"
            o.Runs.Send = runSender{err: fault.At(failure, "sync")}
            args := []string{"--lang", lang, "run", "--json"}
            if fixed {
                args = append(args, "--job-key", "pilot")
            }
            code, out, stderr := run(t, o, append(args, "--", "private-argument")...)
            var reply struct {
                Data    execution.View
                Error   errorView
                Actions []nextAction `json:"next_actions"`
            }
            if code != 1 || stderr != "" || json.Unmarshal([]byte(out), &reply) != nil || remote.req.Action != "" ||
                reply.Error.FailureKind != "configuration" || reply.Data.ID == "" || reply.Data.Reason != "NOT_SUBMITTED" || reply.Data.Submission != "not_submitted" ||
                reply.Error.Code != "PROJECT_MISMATCH" || reply.Error.Stage != "sync" || reply.Error.Detail != "diagnostic" ||
                len(reply.Actions) != 0 || strings.Contains(out, "private-argument") || strings.Contains(out, "SSH") {
                t.Fatal(lang, code, out, stderr)
            }
            noLaunch, reuseKey := "No launch request", "reuse job key"
            if lang == "zh-Hans" {
                noLaunch, reuseKey = "未发送启动请求", "复用任务键"
            }
            hint := reply.Error.Hint
            if !strings.Contains(reply.Error.Message, noLaunch) || !strings.Contains(hint, "--remote-dir") ||
                strings.Contains(hint, reuseKey) != fixed ||
                fixed && !strings.Contains(hint, "pilot") {
                t.Fatal(out)
            }
            code, out, stderr = run(t, o, "--lang", lang, "run", "--", "private-argument")
            if code != 1 || !strings.Contains(stderr, noLaunch) || strings.Contains(out, "loaf status") || strings.Contains(out, "unknown") || strings.Contains(out, "未知") {
                t.Fatal(lang, code, out, stderr)
            }
            code, out, stderr = run(t, o, "status", reply.Data.ID, "--local", "--json")
            if code != 0 || stderr != "" || !strings.Contains(out, "NOT_SUBMITTED") || !strings.Contains(out, reply.Data.ID) {
                t.Fatal(code, out, stderr)
            }
        }
    }
}

func TestLostLaunchAndLaterMismatchDoNotAuthorizeRetry(t *testing.T) {
    o, _ := runFixture(t)
    var calls []string
    o.Runs.Remote = remoteStub{
        control: func(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (*wire.RunRecord, error) {
            calls = append(calls, req.Action)
            return nil, context.DeadlineExceeded
        },
        observe: func(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error) {
            return wire.Observation{}, fault.At(&ssh.RemoteError{Code: "PROJECT_MISMATCH"}, "observe")
        },
    }
    type response struct {
        Data    execution.View
        Error   errorView
        Actions []nextAction `json:"next_actions"`
    }
    code, out, stderr := run(t, o, "run", "--job-key", "pilot", "--json", "--", "train")
    var lost response
    if code != 3 || stderr != "" || json.Unmarshal([]byte(out), &lost) != nil || !slices.Equal(calls, []string{"launch", "status"}) ||
        lost.Error.Code != "SUBMISSION_UNKNOWN" || lost.Data.Submission != "uncertain" || lost.Data.ID == "" ||
        len(lost.Actions) != 1 || strings.Join(lost.Actions[0].Command, " ") != "loaf status "+lost.Data.ID || strings.Contains(out, "NOT_SUBMITTED") {
        t.Fatal(calls, code, out, stderr)
    }
    for _, args := range [][]string{{"status", lost.Data.ID, "--json"}, {"wait", lost.Data.ID, "--pull", "--json"}} {
        code, out, stderr = run(t, o, args...)
        var checked response
        if code != 1 || stderr != "" || json.Unmarshal([]byte(out), &checked) != nil || checked.Error.Code != "PROJECT_MISMATCH" ||
            checked.Error.Stage != "observe" || checked.Data.Submission != "uncertain" || checked.Data.QueryError != "PROJECT_MISMATCH" ||
            strings.Contains(out, "SSH") || strings.Contains(out, "NOT_SUBMITTED") || strings.Contains(out, "new key") ||
            len(checked.Actions) != 1 || strings.Join(checked.Actions[0].Command, " ") != "loaf status "+lost.Data.ID+" --local" {
            t.Fatal(code, out, stderr)
        }
    }
}

func TestOnRunVerifiesOriginalMachineAndKeepsCurrentProject(t *testing.T) {
    o, remote, refs := psFixture(t)
    origin := refs[0]
    o.CWD = t.TempDir()
    for _, args := range [][]string{{"machine", "add", "other", "--ssh", "another"}, {"machine", "use", "other"}} {
        if code, out, stderr := run(t, o, args...); code != 0 {
            t.Fatal(code, out, stderr)
        }
    }
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("[run]\ncommand='evaluate'\n[outputs]\npaths=['scores']\n"), 0600); err != nil {
        t.Fatal(err)
    }
    root, _, err := config.Discover(t.Context(), o.CWD)
    if err != nil {
        t.Fatal(err)
    }
    current, err := o.State.Existing(root)
    if err != nil {
        t.Fatal(err)
    }
    var calls []string
    o.Runs.Check = checkStub(func(_ context.Context, target config.Target, dir string, _ bool) (ssh.Report, error) {
        if target.Destination != "original" || dir != current.RemoteDir("~/projects") {
            t.Fatal(target, dir)
        }
        calls = append(calls, "check")
        return ssh.Report{Arch: "aarch64", RemoteDir: "/projects/" + current.ID}, nil
    })
    mismatch := true
    o.Runs.Remote = remoteStub{control: func(_ context.Context, target config.Target, _ string, req wire.Request, _ bool) (*wire.RunRecord, error) {
        if target.Destination != "original" {
            t.Fatal(target)
        }
        calls = append(calls, req.Action)
        if req.Action == "status" {
            if req.RunID != origin.ID || req.Root != origin.RemoteDir || req.ProjectID != origin.ProjectID {
                t.Fatal(req)
            }
            if mismatch {
                req.ProjectID = "another-project"
            }
        } else if req.ProjectID != current.ID || req.Root != "/projects/"+current.ID || !slices.Contains(req.Args, "evaluate") || !slices.Equal(req.Outputs, []string{"scores"}) {
            t.Fatal(req)
        }
        return remote.record(req), nil
    }}
    args := []string{"run", "--on-run", origin.ID, "--json"}
    code, out, stderr := run(t, o, append(args, "--dry-run")...)
    var preview struct{ Data execution.RunPreview }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &preview) != nil || preview.Data.OnRun != origin.ID || preview.Data.Target != origin.Target || strings.Contains(out, "original") || len(calls) != 0 {
        t.Fatal(code, out, stderr, calls)
    }
    if code, out, stderr := run(t, o, "run", "--on-run=", "--json"); code != 2 || stderr != "" || len(calls) != 0 {
        t.Fatal(code, out, stderr, calls)
    }
    if code, out, stderr := run(t, o, append(args, "--target", origin.Target)...); code != 2 || stderr != "" || !strings.Contains(out, "conflicting_arguments") || len(calls) != 0 {
        t.Fatal(code, out, stderr, calls)
    }
    if code, out, stderr := run(t, o, args...); code != 1 || stderr != "" || !strings.Contains(out, "RUN_BINDING_MISMATCH") || !slices.Equal(calls, []string{"check", "status"}) {
        t.Fatal(code, out, stderr, calls)
    }
    if list, err := o.State.Runs(current.ID); err != nil || len(list) != 0 {
        t.Fatal(list, err)
    }
    calls, mismatch = nil, false
    code, out, stderr = run(t, o, args...)
    var result struct{ Data execution.View }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &result) != nil || result.Data.ID == origin.ID || !slices.Equal(calls, []string{"check", "status", "launch"}) {
        t.Fatal(code, out, stderr, calls)
    }
    saved, err := o.State.Run(current.ID, result.Data.ID)
    if err != nil || saved.Connection.Destination != "original" || saved.Target != origin.Target {
        t.Fatal(saved, err)
    }
    if after, err := o.State.Existing(root); err != nil || after.Target != "other" {
        t.Fatal(after, err)
    }
}

type rejectAcceptedSave struct{ execution.RunIndex }

func (i rejectAcceptedSave) SaveRun(ctx context.Context, ref task.RunRef) error {
    if ref.Submission == "submitted" {
        return fault.New("BAD_CONFIG", "run_state", nil)
    }
    return i.RunIndex.SaveRun(ctx, ref)
}

func TestQuietRunReturnsOnlyAcceptedIDs(t *testing.T) {
    o, remote := runFixture(t)
    for _, flag := range []string{"--dry-run", "--pull", "--wait", "--json"} {
        code, out, stderr := run(t, o, "run", "-q", flag, "--", "true")
        if code != 2 || remote.req.Action != "" {
            t.Fatal(flag, code, out, stderr)
        }
        if flag == "--json" {
            if reply := decodeTestEnvelope(t, out); stderr != "" || reply.Error == nil || reply.Error.Reason != "conflicting_arguments" {
                t.Fatal(out, stderr)
            }
        } else if out != "" || !strings.Contains(stderr, "-q") {
            t.Fatal(out, stderr)
        }
    }
    code, out, stderr := run(t, o, "run", "-q", "--trace", "--job-key", "train", "--", "train", "-q", "--json")
    id := remote.req.RunID
    if code != 0 || id == "" || out != id+"\n" || stderr == "" || !slices.Equal(remote.req.Args, []string{"train", "-q", "--json"}) {
        t.Fatal(code, out, stderr, remote.req)
    }
    code, out, stderr = run(t, o, "run", "--quiet", "--job-key", "train", "--", "duplicate")
    if code != 1 || out != "" || !strings.Contains(stderr, "loaf status "+id) || remote.req.RunID != id {
        t.Fatal(code, out, stderr)
    }
    o.Runs.Index = rejectAcceptedSave{o.State}
    code, out, stderr = run(t, o, "run", "-q", "--", "train")
    if code != 2 || out != "" || remote.req.RunID == id || !strings.Contains(stderr, remote.req.RunID) || !strings.Contains(stderr, "local state save failed") || !strings.Contains(stderr, "exit=7") {
        t.Fatal(code, out, stderr)
    }
}

func TestQuietRunKeepsUnconfirmedIDAndRecoveryOnStderr(t *testing.T) {
    o, _ := runFixture(t)
    var actions []string
    var id string
    o.Runs.Remote = remoteStub{control: func(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (*wire.RunRecord, error) {
        if id != "" && id != req.RunID {
            t.Fatal(id, req.RunID)
        }
        id = req.RunID
        actions = append(actions, req.Action)
        return nil, context.DeadlineExceeded
    }}
    code, out, stderr := run(t, o, "run", "-q", "--", "train")
    if code != 3 || out != "" || id == "" || !strings.Contains(stderr, "loaf status "+id) || !slices.Equal(actions, []string{"launch", "status"}) {
        t.Fatal(code, out, stderr, actions)
    }
    o.Runs.Send = runSender{err: fault.New("PROJECT_MISMATCH", "sync_mismatch", nil)}
    code, out, stderr = run(t, o, "run", "-q", "--", "train")
    if code != 1 || out != "" || !strings.Contains(stderr, "No launch request") || !strings.Contains(stderr, "r_") || len(actions) != 2 {
        t.Fatal(code, out, stderr, actions)
    }
}
