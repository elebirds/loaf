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
    "github.com/elebirds/loaf/internal/wire"
)

func TestFinishedCloudRunSuggestsConfirmedShutdownByID(t *testing.T) {
    v := execution.View{ID: "r_000000000000000000000001", Status: "succeeded", Target: "gpu"}
    v.Ref.Connection.Cloud = &cloud.Binding{}
    actions, err := runNextActions(v, false)
    if err != nil || len(actions) != 2 || actions[0].Kind != "pull" || actions[1].Kind != "stop_instance" || !actions[1].RequiresConfirmation ||
        !slices.Equal(actions[1].Command, []string{"loaf", "cloud", "stop", "--run", v.ID}) {
        t.Fatal(actions, err)
    }
    if actions, err := runNextActions(v, true); err != nil || len(actions) != 1 || actions[0].Kind != "pull" {
        t.Fatal(actions, err)
    }
    v.Status = "stopped"
    if actions, err := runNextActions(v, false); err != nil || len(actions) != 1 || actions[0].Kind != "logs" {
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
        {name: "lost-enqueue", view: execution.View{Status: "queued", Submission: "uncertain", QueueRequestID: "q_1"}, want: [][]string{{"loaf", "status", id}}},
        {name: "lost-prepare", view: execution.View{Status: "unknown", Submission: "preparing", QueueRequestID: "q_1"}, want: [][]string{{"loaf", "status", id}}},
        {name: "query-failed", view: execution.View{Status: "unknown", QueryError: "SSH_FAILED"}, want: [][]string{{"loaf", "status", id}}},
        {name: "cleaned-success", view: execution.View{Status: "succeeded", CleanedAt: &now}},
        {name: "partial-deletion", view: execution.View{Status: "succeeded", CleanupPending: true}},
    } {
        t.Run(tc.name, func(t *testing.T) {
            tc.view.ID = id
            actions, err := runNextActions(tc.view, false)
            if err != nil || len(actions) != len(tc.want) {
                t.Fatal(actions, err)
            }
            for i, action := range actions {
                if tc.view.Submission == "preparing" && tc.view.QueueRequestID == "" && action.Kind != "status" {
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
        !slices.Equal(preview.Data.EnvironmentKeys, keys) || !slices.Equal(preview.Data.Args, workload) ||
        !slices.Equal(preview.Data.Provenance["environment_keys"], []string{"project", "flag"}) {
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
    args := []string{"run", "--job-key=pilot/1"}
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

func TestBatchWarningsOnlyReportActualGaps(t *testing.T) {
    for _, lang := range []string{"en", "zh-Hans"} {
        locale, _ := i18n.New(lang, nil)
        for _, tc := range []struct {
            data any
            warn bool
        }{
            {data: execution.History{}},
            {data: execution.WaitResult{}},
            {data: execution.History{StateErrors: 1}, warn: true},
            {data: execution.History{Eligible: 2, Examined: 1}, warn: true},
            {data: execution.WaitResult{StateErrors: 1}, warn: true},
            {data: execution.WaitResult{Unexamined: 1}, warn: true},
        } {
            out := &bytes.Buffer{}
            if err := printResult(out, tc.data, locale, true); err != nil {
                t.Fatal(err)
            }
            label := "Local save failures:"
            if lang == "zh-Hans" {
                label = "本地保存失败："
            }
            if strings.Contains(out.String(), label) != tc.warn {
                t.Fatal(tc.data, out)
            }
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

func (r *runRemote) StatusBatch(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (map[string]*wire.RunRecord, map[string]string, error) {
    records := make(map[string]*wire.RunRecord, len(req.RunIDs))
    tails := make(map[string]string, len(req.RunIDs))
    for _, id := range req.RunIDs {
        item := req
        item.RunID = id
        records[id] = r.record(item)
        tails[id] = "中文 log\n"
    }
    return records, tails, nil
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
        code, out, stderr := run(t, o, "--lang", lang, "run", "--wait", "1s", "--json", "--", "python", "a b.py", "--lang", "not-a-cli-flag")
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
    for _, args := range [][]string{{"run", "--json", "python"}, {"run", "--wait", "-1s", "--json"}, {"run", "--queue", "--direct", "--json", "--", "true"}, {"status", "--wait", "1s", "--json"}, {"status", "--limit", "0", "--json"}, {"logs", "--tail", "-1", "--json"}, {"logs", "--target", "lab", "--json"}} {
        code, out, stderr := run(t, o, args...)
        if code != 2 || stderr != "" || !json.Valid([]byte(out)) {
            t.Fatal(args, code, out, stderr)
        }
    }
}

func TestRunMaxRuntimeAndWebhookIdentityReachWireAndQueueAutoStopIsRejected(t *testing.T) {
    o, remote := runFixture(t)
    o.Runs.Metadata = o.State
    code, out, stderr := run(t, o, "run", "--wait", "0s", "--max-runtime", "1ns", "--name", "Pilot 1",
        "--job-key", "train/pilot-1", "--webhook", "https://example.invalid/terminal", "--json", "--", "true")
    if code != 0 || stderr != "" || remote.req.MaxRuntimeMillis != 1 || remote.req.JobKey != "train/pilot-1" ||
        remote.req.Name != "Pilot 1" || remote.req.Target != "lab" || remote.req.WebhookURL != "https://example.invalid/terminal" {
        t.Fatal(code, out, stderr, remote.req)
    }
    launched := remote.req.RunID
    for _, input := range []struct{ flag, value, message string }{
        {"--max-runtime", "169h", "168h"},
        {"--max-runtime", "bad", "168h"},
        {"--queue", "--auto-stop", "A queued run cannot stop a shared machine"},
    } {
        code, out, stderr = run(t, o, "run", "--lang", "en", input.flag, input.value, "--json", "--", "true")
        if code != 2 || stderr != "" || !strings.Contains(out, input.message) || remote.req.RunID != launched {
            t.Fatal(input, code, out, stderr, remote.req)
        }
    }
}

func TestPartialStatusKeepsSuccessfulRows(t *testing.T) {
    o, remote := runFixture(t)
    for _, root := range []string{"/remote/original", "/remote/another"} {
        o.Runs.Check = checkReport(ssh.Report{Arch: "aarch64", RemoteDir: root})
        if code, out, stderr := run(t, o, "run", "--json", "--", "python", "train.py"); code != 0 {
            t.Fatal(code, out, stderr)
        }
    }
    remote.failID = remote.req.RunID
    code, out, stderr := run(t, o, "status", "--json")
    var response struct {
        Data  execution.History `json:"data"`
        Error errorView         `json:"error"`
    }
    if err := json.Unmarshal([]byte(out), &response); err != nil || code != 1 || stderr != "" || response.Error.Code != "QUERY_PARTIAL" || len(response.Data.Runs) != 2 {
        t.Fatal(code, out, stderr, err)
    }
    successes, unreachable := 0, 0
    for _, v := range response.Data.Runs {
        if v.QueryError != "" {
            unreachable++
            if v.Status != "unknown" {
                t.Fatal(v)
            }
        } else {
            successes++
        }
    }
    if successes != 1 || unreachable != 1 {
        t.Fatal(out)
    }
}

func TestHumanWaitStreamsWithoutDuplicateTail(t *testing.T) {
    o, remote := runFixture(t)
    code, out, stderr := run(t, o, "--lang", "zh-Hans", "run", "--wait", "1s", "--", "python", "train.py")
    if code != 0 || strings.Count(out, "中文 log") != 1 || !strings.Contains(out, "失败") || !strings.Contains(stderr, "正在同步") || !strings.Contains(stderr, "远端已接管") {
        t.Fatal(code, out, stderr)
    }
    // Project wait preferences are honored, explicit 0s overrides them.
    os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("[run]\nwait = '1s'\ncommand = 'python train.py'\n"), 0600)
    code, out, stderr = run(t, o, "run", "--wait", "0s", "--json")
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

func TestRunPreviewIncludesExplicitSubmissionPolicy(t *testing.T) {
    o, _ := runFixture(t)
    code, out, stderr := run(t, o, "run", "--dry-run", "--auto-stop", "--allow-large", "--checksum=true", "--webhook", "https://example.com/hook", "--json", "--", "python", "train.py")
    var previewEnv struct {
        OK   bool                 `json:"ok"`
        Data execution.RunPreview `json:"data"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &previewEnv) != nil || !previewEnv.OK || !previewEnv.Data.AutoStop || previewEnv.Data.Webhook != "https://example.com/hook" || !previewEnv.Data.Source.Policy.Checksum {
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
    _ = os.WriteFile(o.Config.ConfigFile, append(global, []byte("\n[run]\nwait='30s'\nmax_runtime='3h'\n[sync]\nmode='update'\nrespect_gitignore=false\n[pull]\nchecksum=true\n")...), 0600)
    _ = os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("target='lab'\n[run]\ncommand='printf done'\nsetup='true'\nmax_runtime='1h'\n[run.env]\nPRIVATE='must-not-print-value'\n[outputs]\npaths=['custom']\n[pull]\nchecksum=false\n"), 0600)
    _ = os.WriteFile(filepath.Join(o.CWD, "actual.py"), []byte("print('x')"), 0600)
    _ = os.WriteFile(filepath.Join(o.CWD, ".env"), []byte("credential-secret"), 0600)
    o.Runs = nil
    o.Checker = nil
    code, out, stderr = run(t, o, "run", "--dry-run", "--wait", "0s", "--max-runtime", "0s", "--json")
    var r struct {
        Data execution.RunPreview `json:"data"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &r) != nil || !r.Data.DryRun || r.Data.ExistingProjectID != "" || r.Data.WaitMillis != 0 ||
        r.Data.MaxRuntimeMillis != 0 || !strings.Contains(out, `"max_runtime_millis":0`) || strings.Join(r.Data.Provenance["max_runtime"], "") != "flag" ||
        r.Data.Pull.Checksum || r.Data.Provenance["wait"][0] != "flag" || r.Data.Provenance["sync.mode"][0] != "user" || r.Data.Provenance["pull.checksum"][0] != "project" || r.Data.Source.Bytes <= 0 {
        t.Fatal(code, out, stderr)
    }
    for _, secret := range []string{"must-not-print-value", "credential-secret", "host-secret", "credential_ref", "run_id"} {
        if strings.Contains(out, secret) {
            t.Fatal("preview leaked", secret, out)
        }
    }
    if _, err := os.Stat(o.State.Path); !os.IsNotExist(err) {
        t.Fatal("preview created state", err)
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr = run(t, o, "run", "--dry-run", "--lang", lang, "--", "echo", "literal")
        if code != 0 || stderr != "" || !strings.Contains(out, "literal") || !strings.Contains(out, "1h0m0s") {
            t.Fatal(code, out, stderr)
        }
    }
    _ = os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("target='lab'"), 0600)
    code, out, stderr = run(t, o, "run", "--dry-run", "--json")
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
    code, out, stderr := run(t, o, "run", "--wait", "0s", "--", "echo", "-i", "--interactive", "--json")
    if code != 0 || out == "" || !checked || remote.launches != 1 || len(remote.req.Args) != 4 || strings.Join(remote.req.Args, "|") != "echo|-i|--interactive|--json" {
        t.Fatal(code, out, stderr, remote.req.Args, remote.launches)
    }
}

func TestRunSyncFailureExplainsOriginalAttempt(t *testing.T) {
    for _, lang := range []string{"en", "zh-Hans"} {
        for _, fixed := range []bool{true, false} {
            o, remote := runFixture(t)
            if fixed {
                if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("remote_dir='/remote/project'\n"), 0600); err != nil {
                    t.Fatal(err)
                }
            }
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
                reply.Error.FailureKind != "configuration" || reply.Data.ID == "" || reply.Data.Reason != "NOT_SUBMITTED" || reply.Data.Submission != "preparing" ||
                reply.Error.Code != "PROJECT_MISMATCH" || reply.Error.Stage != "sync" || reply.Error.Detail != "diagnostic" ||
                len(reply.Actions) != 0 || strings.Contains(out, "private-argument") || strings.Contains(out, "SSH") {
                t.Fatal(lang, code, out, stderr)
            }
            noLaunch, remove, useNewKey := "No launch request", "Remove remote_dir", "new key"
            if lang == "zh-Hans" {
                noLaunch, remove, useNewKey = "未发送启动请求", "移除", "新键"
            }
            hint := reply.Error.Hint
            if !strings.Contains(reply.Error.Message, noLaunch) || !strings.Contains(hint, "remote_dir") ||
                strings.Contains(hint, remove) != fixed || strings.Contains(hint, useNewKey) != fixed ||
                fixed && (!strings.Contains(hint, "pilot") || !strings.Contains(hint, reply.Data.ID)) {
                t.Fatal(out)
            }
            code, out, stderr = run(t, o, "--lang", lang, "run", "--", "private-argument")
            if code != 1 || !strings.Contains(stderr, noLaunch) || strings.Contains(out, "loaf status") || strings.Contains(out, "unknown") || strings.Contains(out, "未知") {
                t.Fatal(lang, code, out, stderr)
            }
            code, out, stderr = run(t, o, "status", reply.Data.ID, "--local", "--json")
            if code != 0 || stderr != "" || strings.Contains(out, "NOT_SUBMITTED") || !strings.Contains(out, reply.Data.ID) {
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
    code, out, stderr = run(t, o, "status", lost.Data.ID, "--json")
    var checked response
    if code != 1 || stderr != "" || json.Unmarshal([]byte(out), &checked) != nil || checked.Error.Code != "PROJECT_MISMATCH" ||
        checked.Error.Stage != "observe" || checked.Data.Submission != "uncertain" || checked.Data.QueryError != "PROJECT_MISMATCH" ||
        strings.Contains(out, "SSH") || strings.Contains(out, "NOT_SUBMITTED") || strings.Contains(out, "new key") ||
        len(checked.Actions) != 1 || strings.Join(checked.Actions[0].Command, " ") != "loaf status "+lost.Data.ID+" --local" {
        t.Fatal(code, out, stderr)
    }
}
