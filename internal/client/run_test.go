package client

import (
    "context"
    "encoding/json"
    "errors"
    "maps"
    "net/http"
    "net/http/httptest"
    "os"
    "path/filepath"
    "reflect"
    "slices"
    "strings"
    "sync/atomic"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/queue"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/webhook"
    "github.com/elebirds/loaf/internal/wire"
)

// This calls the application API without a parser, renderer, terminal or transport.
func TestRunPreviewResolvesAbsentAndZeroWithoutWritingState(t *testing.T) {
    root := t.TempDir()
    if err := os.WriteFile(filepath.Join(root, "loaf.toml"), []byte("target='project'\n[run]\ncommand='printf done'\nwait='3s'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    store := config.New(t.TempDir(), "", "")
    state := local.New(store.StateDir)
    settings := config.Global{Targets: map[string]config.Target{"project": {Destination: "machine", RemoteBase: "~/projects"}, "flag": {Destination: "other", RemoteBase: "~/projects"}}, Run: config.RunPreferences{Wait: "9s"}}
    app := New(Dependencies{Config: store, State: state, CWD: root}, settings)
    for _, test := range []struct {
        name             string
        wait             *string
        target           *string
        millis           int64
        selected, source string
    }{{name: "absent uses project", millis: 3000, selected: "project", source: "project"}, {name: "explicit zero wins", wait: new("0s"), target: new("flag"), millis: 0, selected: "flag", source: "flag"}} {
        t.Run(test.name, func(t *testing.T) {
            result, err := app.Projects.Run(context.Background(), RunInput{Wait: test.wait, Target: test.target, DryRun: true}, RunFeedback{})
            if err != nil {
                t.Fatal(err)
            }
            if result.Preview == nil || result.Run != nil || result.Preview.WaitMillis != test.millis || result.Preview.Target != test.selected || result.Preview.Provenance["wait"][0] != test.source {
                t.Fatalf("%+v", result.Preview)
            }
        })
    }
    if _, err := os.Stat(state.Path); !errors.Is(err, os.ErrNotExist) {
        t.Fatalf("preview created local state: %v", err)
    }
}

type privateExecutionRemote struct {
    remoteStub
    request wire.Request
}

func (r *privateExecutionRemote) Control(ctx context.Context, t config.Target, runner string, req wire.Request, batch bool) (*wire.RunRecord, error) {
    r.request = req
    return r.remoteStub.Control(ctx, t, runner, req, batch)
}

func (r *privateExecutionRemote) Observe(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
    req.Env = r.request.Env // Even a private transport response is not a View.
    return wire.Observation{
        Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "failed"},
        Log:    wire.LogChunk{Text: strings.Repeat("failed command\n", 120)},
    }, nil
}

func TestInvalidProjectEnvironmentFailsDuringPlanning(t *testing.T) {
    c, _ := cloudRunFixture(t, &cloudProviderFixture{}, testRunRemote("succeeded", ""))
    if err := os.WriteFile(filepath.Join(c.CWD, "loaf.toml"), []byte("[run.env]\nA-B='invalid'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    feedback := RunFeedback{Progress: func(p Progress) { t.Fatal("started remote work", p) }}
    for _, in := range []RunInput{{DryRun: true}, {Direct: new(true)}, {Queue: new(true)}} {
        in.Args = []string{"true"}
        result, err := c.Run(t.Context(), in, feedback)
        var f *fault.Error
        if !errors.As(err, &f) || f.Message != "run_env" || result.Run != nil || result.Preview != nil {
            t.Fatal(result, err)
        }
    }
}

func TestRunEnvironmentIsPrivateAndOverridesProjectDefaults(t *testing.T) {
    remote := &privateExecutionRemote{remoteStub: testRunRemote("succeeded", "")}
    provider := &cloudProviderFixture{}
    c, _ := cloudRunFixture(t, provider, remote)
    cfg := "target='gpu'\n[run]\ncommand='true'\n[run.env]\nTOKEN='project-private-token'\nKEEP='project-only-value'\n"
    if err := os.WriteFile(filepath.Join(c.CWD, "loaf.toml"), []byte(cfg), 0600); err != nil {
        t.Fatal(err)
    }
    c.Runs.Check = runCheck(ssh.Report{Arch: "x86_64", RemoteDir: "/remote/project", RunnerPath: "/verified/runner", RunnerVerified: true})
    c.Runs.Runner = func(context.Context, config.Target, string, bool) (string, error) {
        t.Fatal("direct run repeated runner verification after preflight")
        return "", nil
    }
    progressEvents := []Progress{}
    feedback := RunFeedback{Progress: func(p Progress) { progressEvents = append(progressEvents, p) }}
    in := RunInput{DryRun: true, Env: []string{"TOKEN=old-flag", "TOKEN=private=final", "EMPTY="}}
    preview, err := c.Run(t.Context(), in, feedback)
    if err != nil || preview.Preview == nil || !slices.Equal(preview.Preview.EnvironmentKeys, []string{"EMPTY", "KEEP", "TOKEN"}) ||
        !slices.Equal(preview.Preview.Provenance["environment_keys"], []string{"project", "flag"}) {
        t.Fatalf("environment preview: %+v %v", preview, err)
    }
    in.DryRun = false
    in.Wait = new("1s")
    observed, err := c.Run(t.Context(), in, feedback)
    if err != nil || observed.Run == nil || observed.Run.Ref.Runner != "/verified/runner" || observed.Run.Log == nil ||
        observed.Run.Log.Text != strings.Repeat("failed command\n", 60) || !observed.Run.Log.Truncated || observed.Run.LogTail != "" {
        t.Fatal("expected a bounded, nonduplicated run failure from the preflight runner", err)
    }
    if !maps.Equal(remote.request.Env, map[string]string{"TOKEN": "private=final", "KEEP": "project-only-value", "EMPTY": ""}) {
        t.Fatal("launch lost effective environment overrides")
    }
    public := []any{preview.Preview, observed.Run, progressEvents}
    for _, arg := range []string{"no-equals-private-value", "=missing-name", "9TOKEN=invalid", "A-B=invalid", "X=\x00", " A=whitespace"} {
        var f *fault.Error
        _, err := c.Run(t.Context(), RunInput{DryRun: true, Env: []string{arg}}, RunFeedback{})
        if !errors.As(err, &f) || f.Code != "BAD_CONFIG" || f.Message != "invalid_env" || len(f.Params) > 0 || strings.Contains(f.Error(), arg) {
            t.Fatalf("invalid environment should be rejected without echoing input: %v", err)
        }
    }

    // Re-observe a separate, unobserved run for an explicit wait notification.
    keyed, err := c.Run(t.Context(), RunInput{Env: in.Env, JobKey: new("test/key")}, RunFeedback{})
    if err != nil || keyed.Run == nil {
        t.Fatal(keyed, err)
    }
    duplicate, err := c.Run(t.Context(), RunInput{JobKey: new("test/key")}, RunFeedback{})
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "JOB_KEY_EXISTS" || f.Params["RunID"] != keyed.Run.ID || duplicate.Run == nil || duplicate.Run.ID != keyed.Run.ID {
        t.Fatal("job key conflict did not point to the original run", duplicate, err)
    }
    // Wait is a separate invocation, so it may prepare the helper for saved work.
    c.Runs.Runner = nil
    c.Settings.Notify.AllowInsecureHTTP = true
    messages := make(chan json.RawMessage, 1)
    endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        var body json.RawMessage
        if json.NewDecoder(r.Body).Decode(&body) != nil {
            w.WriteHeader(http.StatusBadRequest)
            return
        }
        messages <- body
        w.WriteHeader(http.StatusNoContent)
    }))
    defer endpoint.Close()
    waited, err := c.Wait(t.Context(), WaitInput{
        IDs: []string{keyed.Run.ID}, Timeout: time.Second, FailFast: true, AutoStop: true, Webhook: &endpoint.URL,
    }, nil)
    if err != nil || !waited.FailedFast || waited.Completed != 1 || len(waited.AutoStops) != 0 || len(provider.stopped) != 0 {
        t.Fatalf("fail-fast should not power off even when all runs are terminal: %+v %v", waited, err)
    }
    select {
    case body := <-messages:
        public = append(public, waited, body)
    default:
        t.Fatal("explicit terminal notification was not sent")
    }
    encoded, err := json.Marshal(public)
    if err != nil {
        t.Fatal(err)
    }
    for _, secret := range []string{"project-private-token", "project-only-value", "old-flag", "private=final"} {
        if strings.Contains(string(encoded), secret) {
            t.Fatal("private environment appeared in a public result, diagnostic, or webhook")
        }
    }
}

func TestPrepareCleanRequiresExplicitIDsBeforeDependencies(t *testing.T) {
    _, err := (&Projects{}).PrepareClean(context.Background(), CleanInput{})
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "BAD_CONFIG" || failure.Message != "argument_count" {
        t.Fatal(err)
    }
}

func TestResolveWebhookBlocksCrossEndpointBearerLeakAndMissingEnv(t *testing.T) {
    env := map[string]string{"MY_SECRET": "top-secret"}
    lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
    global := config.NotifySettings{Webhook: "https://hooks.trusted.example/a", BearerEnv: "MY_SECRET"}

    // 1. Same global URL retains bearer token.
    cfg, err := resolveWebhook(global, config.ProjectNotifySettings{}, nil, lookup)
    if err != nil || cfg.BearerToken != "top-secret" || cfg.URL != global.Webhook {
        t.Fatalf("expected global bearer retained: %+v %v", cfg, err)
    }

    // 2. Project overriding webhook URL clears inherited global bearer_env.
    cfg, err = resolveWebhook(global, config.ProjectNotifySettings{Webhook: "https://hooks.other.example/b"}, nil, lookup)
    if err != nil || cfg.BearerToken != "" || cfg.URL != "https://hooks.other.example/b" {
        t.Fatalf("project override leaked global bearer token: %+v %v", cfg, err)
    }

    // 3. CLI --webhook overriding URL clears inherited global bearer_env.
    other := "https://hooks.cli.example/c"
    cfg, err = resolveWebhook(global, config.ProjectNotifySettings{}, &other, lookup)
    if err != nil || cfg.BearerToken != "" || cfg.URL != other {
        t.Fatalf("flag override leaked global bearer token: %+v %v", cfg, err)
    }

    // 4. Configured bearer_env missing or empty fails loudly instead of sending unauthenticated.
    missing := config.NotifySettings{Webhook: "https://hooks.trusted.example/a", BearerEnv: "UNSET_TOKEN"}
    if _, err := resolveWebhook(missing, config.ProjectNotifySettings{}, nil, lookup); err == nil {
        t.Fatal("expected error when bearer_env is unset")
    }
    env["EMPTY_TOKEN"] = "   "
    empty := config.NotifySettings{Webhook: "https://hooks.trusted.example/a", BearerEnv: "EMPTY_TOKEN"}
    if _, err := resolveWebhook(empty, config.ProjectNotifySettings{}, nil, lookup); err == nil {
        t.Fatal("expected error when bearer_env is blank")
    }
}

func TestAllowLargeFalseOverridesTOML(t *testing.T) {
    root := t.TempDir()
    if err := os.WriteFile(filepath.Join(root, "loaf.toml"), []byte("target='project'\n[run]\ncommand='true'\n[sync]\nallow_large = true\nmax_file_size = '10B'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(root, "big.txt"), []byte("0123456789abcdef"), 0600); err != nil {
        t.Fatal(err)
    }
    store := config.New(t.TempDir(), "", "")
    state := local.New(store.StateDir)
    t.Cleanup(func() { _ = state.Close() })
    settings := config.Global{Targets: map[string]config.Target{"project": {Destination: "machine", RemoteBase: "~/projects"}}}
    app := New(Dependencies{Config: store, State: state, CWD: root}, settings)

    // Without explicit flag, TOML allow_large=true allows big.txt.
    if _, err := app.Projects.Run(context.Background(), RunInput{DryRun: true}, RunFeedback{}); err != nil {
        t.Fatalf("expected TOML allow_large=true to pass: %v", err)
    }
    // Explicit AllowLarge=false overrides TOML and rejects big.txt.
    no := false
    if _, err := app.Projects.Run(context.Background(), RunInput{DryRun: true, AllowLarge: &no}, RunFeedback{}); err == nil {
        t.Fatal("expected AllowLarge=false to override TOML allow_large=true")
    }
    if _, err := app.Projects.Sync(context.Background(), SyncInput{DryRun: true, AllowLarge: &no}, nil); err == nil {
        t.Fatal("expected Sync AllowLarge=false to override TOML allow_large=true")
    }
}

func TestFinalizeRunPreservesInstanceOnPullErrorAndReturnsStopError(t *testing.T) {
    p := &cloudProviderFixture{}
    r, _, oldBinding := cloudResourcesFixture(t, p, &cloudBindOps{})
    state := local.New(r.Config.StateDir)
    defer state.Close()
    settings, err := r.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    projDir := t.TempDir()
    remote := &launchCapture{Remote: testRunRemote("succeeded", ""), cancelErr: errors.New("could not contact runner")}
    runs := &execution.Service{
        Index: state, Metadata: state, Observations: state,
        Check:  runCheck(ssh.Report{Arch: "x86_64", RemoteDir: "/remote/project"}),
        Runner: func(context.Context, config.Target, string, bool) (string, error) { return "/remote/runner", nil },
        Send:   sourceSenderStub{sync: acceptSourceSync},
        Remote: remote,
    }
    pullErr := errors.New("pull disk full")
    projects := &Projects{
        Config: r.Config, State: state, Settings: settings, Runs: runs, Cloud: r.Cloud, CWD: projDir,
        Puller: pullerStub(func(context.Context, task.RunRef, string, []string, config.PullPolicy, bool) (sources.PullResult, error) {
            return sources.PullResult{}, pullErr
        }),
    }
    target := "gpu"
    wait := "1m"
    res, err := projects.Run(context.Background(), RunInput{
        Target: &target, Wait: &wait, Pull: true, Into: new("downloads"), AutoStop: true, Args: []string{"true"}, Policy: CallPolicy{Batch: true},
    }, RunFeedback{})
    if !errors.Is(err, pullErr) || len(p.stopped) != 0 || res.Run == nil || res.Run.AutoStop != nil {
        t.Fatalf("failed pull must skip foreground cloud stop: err=%v stopped=%v autoStop=%+v", err, p.stopped, res.Run)
    }
    if remote.request.Action != wire.ActionCancelAutoStop || remote.request.RunID != res.Run.ID ||
        remote.request.Root != res.Run.Ref.RemoteDir || remote.runner != res.Run.Ref.Runner ||
        remote.target.Cloud == nil || remote.target.Cloud.Ref != oldBinding.Ref {
        t.Fatalf("did not cancel fallback on the frozen runner after pull failure: %+v", remote.request)
    }

    // When pull is not requested (or succeeds) and cloud stop fails, stopErr is returned cleanly.
    p2 := &cloudProviderFixture{stopErr: &cloud.APIError{Code: "TRANSPORT", Unconfirmed: true}}
    r2, _, _ := cloudResourcesFixture(t, p2, &cloudBindOps{})
    settings2, err := r2.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    projects2 := &Projects{
        Config: r2.Config, State: state, Settings: settings2, Runs: runs, Cloud: r2.Cloud, CWD: projDir,
    }
    res2, err := projects2.Run(context.Background(), RunInput{
        Target: &target, Wait: &wait, AutoStop: true, Args: []string{"true"}, Policy: CallPolicy{Batch: true},
    }, RunFeedback{})
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "CLOUD_UNCONFIRMED" || res2.Run == nil || res2.Run.AutoStop == nil || res2.Run.AutoStop.Error != "CLOUD_UNCONFIRMED" {
        t.Fatalf("expected cloud stop error returned cleanly: res=%+v err=%v", res2.Run, err)
    }
}

func TestWaitDoesNotEmitWebhookForNonTerminalTimedOutRuns(t *testing.T) {
    var webhookHits atomic.Int32
    srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        webhookHits.Add(1)
        w.WriteHeader(http.StatusOK)
    }))
    defer srv.Close()

    store := config.New(t.TempDir(), "", "")
    state := local.New(store.StateDir)
    defer state.Close()
    projDir := t.TempDir()
    settings := config.Global{
        Targets: map[string]config.Target{"lab": {Destination: "host", RemoteBase: "~/projects"}},
    }
    runs := &execution.Service{
        Index: state, Metadata: state, Observations: state,
        Check:  runCheck(ssh.Report{Arch: "x86_64", RemoteDir: "/remote/project"}),
        Runner: func(context.Context, config.Target, string, bool) (string, error) { return "/remote/runner", nil },
        Send:   sourceSenderStub{sync: acceptSourceSync},
        Remote: testRunRemote("running", ""),
    }
    projects := &Projects{Config: store, State: state, Settings: settings, Runs: runs, CWD: projDir}
    target := "lab"
    submitted, err := projects.Run(context.Background(), RunInput{Target: &target, Args: []string{"sleep", "60"}, Policy: CallPolicy{Batch: true}}, RunFeedback{})
    if err != nil || submitted.Run == nil {
        t.Fatal(submitted, err)
    }
    hookURL := srv.URL
    waited, err := projects.Wait(context.Background(), WaitInput{
        IDs:     []string{submitted.Run.ID},
        Timeout: 50 * time.Millisecond,
        Webhook: &hookURL,
        Policy:  CallPolicy{Batch: true},
    }, nil)
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "WAIT_TIMEOUT" || !waited.TimedOut || webhookHits.Load() != 0 {
        t.Fatalf("expected timeout without notification: %+v, hits=%d, err=%v", waited, webhookHits.Load(), err)
    }
}

func TestWaitWebhookMustBeExplicitAndDoesNotReplayTerminalRuns(t *testing.T) {
    for _, mode := range []string{"global_config", "project_config", "explicit_empty", "explicit_url", "already_cleaned"} {
        t.Run(mode, func(t *testing.T) {
            messages := make(chan webhook.Payload, 4)
            endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
                var payload webhook.Payload
                if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
                    t.Error(err)
                    w.WriteHeader(http.StatusBadRequest)
                    return
                }
                messages <- payload
                w.WriteHeader(http.StatusNoContent)
            }))
            defer endpoint.Close()

            q, _, _, _, cwd := queueClientFixture(t)
            projects := q.Projects
            projects.Runs.Remote = testRunRemote("running", "")
            switch mode {
            case "global_config", "explicit_empty":
                projects.Settings.Notify = config.NotifySettings{Webhook: endpoint.URL}
            case "project_config":
                toml := "target='lab'\n[run]\ncommand='true'\n[notify]\nwebhook='" + endpoint.URL + "'\n"
                if err := os.WriteFile(filepath.Join(cwd, "loaf.toml"), []byte(toml), 0600); err != nil {
                    t.Fatal(err)
                }
            }
            submitted, err := projects.Run(t.Context(), RunInput{Name: "Pilot 1", JobKey: new("sweep/pilot-1"), Wait: new("0s")}, RunFeedback{})
            if err != nil || submitted.Run == nil {
                t.Fatal(submitted, err)
            }
            ref := submitted.Run.Ref
            if _, err := projects.PS(t.Context(), PSInput{ID: ref.ID}); err != nil {
                t.Fatal(err)
            }
            projects.Runs.Remote = testRunRemote("succeeded", "")
            wait := WaitInput{IDs: []string{ref.ID}, Timeout: time.Second}
            switch mode {
            case "explicit_empty":
                wait.Webhook = new(" ")
            case "explicit_url", "already_cleaned":
                wait.Webhook = &endpoint.URL
            }
            if mode == "already_cleaned" {
                completed := time.Now().UTC()
                cleanup := task.RunCleanup{
                    RequestedAt: completed, CleanedAt: &completed,
                    Summary: wire.RunSummary{Status: "succeeded", CreatedAt: ref.CreatedAt, CompletedAt: &completed, ExitCode: new(0)},
                }
                if err := projects.State.RecordCleanup(t.Context(), ref, &cleanup); err != nil {
                    t.Fatal(err)
                }
            }
            result, err := projects.Wait(t.Context(), wait, nil)
            if err != nil || result.Completed != 1 || result.Runs[0].Status != "succeeded" {
                t.Fatalf("wait did not observe completion: %+v %v", result, err)
            }
            if mode == "explicit_url" {
                select {
                case payload := <-messages:
                    if payload.Event != "run.completed" || payload.RunID != ref.ID || payload.JobKey != ref.JobKey ||
                        payload.Name != "Pilot 1" || payload.Target != "lab" || payload.Status != "succeeded" {
                        t.Fatalf("wrong webhook for completed Run: %+v", payload)
                    }
                default:
                    t.Fatal("explicit wait webhook was not sent")
                }
                if repeat, err := projects.Wait(t.Context(), wait, nil); err != nil || repeat.Completed != 1 {
                    t.Fatal(repeat, err)
                }
            }
            select {
            case payload := <-messages:
                t.Fatalf("unexpected implicit or historical webhook: %+v", payload)
            default:
            }
        })
    }
}

type launchCapture struct {
    execution.Remote
    request   wire.Request
    target    config.Target
    runner    string
    cancelErr error
    checkIdle func(context.Context, config.Target, string) error
}

func (r *launchCapture) Control(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (*wire.RunRecord, error) {
    r.request, r.target, r.runner = req, target, runner
    if req.Action == wire.ActionCheckIdle && r.checkIdle != nil {
        return nil, r.checkIdle(ctx, target, runner)
    }
    if req.Action == wire.ActionCancelAutoStop && r.cancelErr != nil {
        return nil, r.cancelErr
    }
    return r.Remote.Control(ctx, target, runner, req, batch)
}

func cloudRunFixture(t *testing.T, p *cloudProviderFixture, remote execution.Remote) (*Projects, cloud.Binding) {
    t.Helper()
    r, _, binding := cloudResourcesFixture(t, p, &cloudBindOps{})
    state := local.New(r.Config.StateDir)
    t.Cleanup(func() { state.Close() })
    runs := &execution.Service{
        Index: state, Metadata: state, Observations: state, Check: runCheck(ssh.Report{Arch: "x86_64", RemoteDir: "/remote/project"}), Send: sourceSenderStub{sync: acceptSourceSync}, Remote: remote,
        Runner: func(context.Context, config.Target, string, bool) (string, error) { return "/remote/runner", nil },
    }
    return &Projects{Config: r.Config, State: state, Settings: r.Settings, Runs: runs, Cloud: r.Cloud, CWD: r.CWD}, binding
}

func TestRunAutoStopArmsSupervisorWhenCloudWaitDoesNotReachTerminal(t *testing.T) {
    for _, tc := range []struct {
        wait      string
        wantDelay int64
    }{{"1s", 60000}, {"0s", 0}} {
        t.Run(tc.wait, func(t *testing.T) {
            provider := &cloudProviderFixture{}
            remote := &launchCapture{Remote: testRunRemote("running", "")}
            projects, _ := cloudRunFixture(t, provider, remote)
            result, err := projects.Run(t.Context(), RunInput{
                Target: new("gpu"), Wait: &tc.wait, AutoStop: true, Args: []string{"sleep", "60"},
            }, RunFeedback{})
            if err != nil || result.Run == nil || result.Run.Status != "running" || len(provider.stopped) != 0 ||
                !remote.request.AutoStop || remote.request.AutoStopDelayMillis != tc.wantDelay {
                t.Fatalf("auto-stop fallback not armed (or instance stopped too early): outcome=%+v delay=%d remote=%v stops=%v err=%v",
                    result.Run, remote.request.AutoStopDelayMillis, remote.request.AutoStop, provider.stopped, err)
            }
        })
    }
}

func TestRunAutoStopRejectsConfiguredQueueModeButAllowsExplicitDirect(t *testing.T) {
    q, remote, _, _, _ := queueClientFixture(t)
    q.Projects.Settings.RunModes = map[string]config.RunMode{"lab": config.RunQueue}
    in := RunInput{AutoStop: true, DryRun: true}
    _, err := q.Projects.Run(t.Context(), in, RunFeedback{})
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Message != "run_queue_auto_stop_conflict" || len(*remote.order) != 0 {
        t.Fatalf("configured queue mode accepted per-job stop: %v", err)
    }
    in.Direct = new(true)
    result, err := q.Projects.Run(t.Context(), in, RunFeedback{})
    if err != nil || result.Preview == nil || result.Preview.RunMode != config.RunDirect || !result.Preview.AutoStop {
        t.Fatalf("could not explicitly select direct auto-stop: %+v %v", result.Preview, err)
    }
}

func TestRunAndWaitAutoStopOnRuntimeLimitButNotManualStop(t *testing.T) {
    for _, reason := range []string{"MAX_RUNTIME_EXCEEDED", "USER_STOPPED"} {
        t.Run(reason, func(t *testing.T) {
            provider := &cloudProviderFixture{}
            projects, binding := cloudRunFixture(t, provider, remoteStoppingWith(reason))
            result, err := projects.Run(t.Context(), RunInput{Target: new("gpu"), Wait: new("1m"), AutoStop: true, Args: []string{"true"}}, RunFeedback{})
            eligible := reason == "MAX_RUNTIME_EXCEEDED"
            if err != nil || result.Run == nil || result.Run.Reason != reason || (result.Run.AutoStop != nil) != eligible {
                t.Fatalf("direct run eligibility did not match terminal reason: %+v %v", result.Run, err)
            }
            if eligible && !slices.Equal(provider.stopped, []cloud.Ref{binding.Ref}) || !eligible && len(provider.stopped) != 0 {
                t.Fatalf("unexpected direct auto-stop: %v", provider.stopped)
            }
            provider.stopped = nil
            waited, err := projects.Wait(t.Context(), WaitInput{IDs: []string{result.Run.ID}, Timeout: time.Second, AutoStop: true}, nil)
            if err != nil || waited.Completed != 1 || (len(waited.AutoStops) == 1) != eligible {
                t.Fatalf("wait eligibility did not match terminal reason: %+v %v", waited, err)
            }
            if eligible && !slices.Equal(provider.stopped, []cloud.Ref{binding.Ref}) || !eligible && len(provider.stopped) != 0 {
                t.Fatalf("unexpected wait auto-stop: %v", provider.stopped)
            }
        })
    }
}

type stopQueueProbe func(config.Target, string, wire.Request) (queue.Result, error)

func (p stopQueueProbe) QueueControl(_ context.Context, target config.Target, runner string, request wire.Request, _ bool) (queue.Result, error) {
    return p(target, runner, request)
}

func TestRunAutoStopSkipsBusyQueueAndDisarmsFallback(t *testing.T) {
    provider := &cloudProviderFixture{}
    remote := &launchCapture{Remote: testRunRemote("succeeded", "")}
    projects, binding := cloudRunFixture(t, provider, remote)
    probes := 0
    NewQueueService(projects, stopQueueProbe(func(target config.Target, runner string, req wire.Request) (queue.Result, error) {
        probes++
        if target.Cloud == nil || target.Cloud.Ref != binding.Ref || runner != "/remote/runner" || req.Queue.Action != "status" {
            t.Fatalf("queue guard did not use frozen run: %+v %s %+v", target, runner, req.Queue)
        }
        return queue.Result{Status: &queue.Status{TargetID: "target-test", Queued: 1}}, nil
    }))
    result, err := projects.Run(t.Context(), RunInput{Target: new("gpu"), Wait: new("1m"), AutoStop: true, Args: []string{"true"}}, RunFeedback{})
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "QUEUE_NOT_IDLE" || probes != 1 || len(provider.stopped) != 0 ||
        result.Run == nil || result.Run.AutoStop == nil || result.Run.AutoStop.Status != "skipped" ||
        remote.request.Action != wire.ActionCancelAutoStop || remote.request.RunID != result.Run.ID {
        t.Fatalf("did not block both shutdown paths: %+v, probes=%d, cloud stops=%v, last action=%q, err=%v",
            result.Run, probes, provider.stopped, remote.request.Action, err)
    }
}

func TestCloudAutoStopDuringAnotherProjectsSync(t *testing.T) {
    for _, mode := range []string{"run", "wait"} {
        t.Run(mode, func(t *testing.T) {
            ctx := t.Context()
            provider := &cloudProviderFixture{}
            remote := &launchCapture{Remote: testRunRemote("succeeded", "")}
            a, binding := cloudRunFixture(t, provider, remote)
            b, ledger, transfer, _, _ := queueClientFixture(t)
            b.Projects.Settings.Targets["lab"] = config.Target{Cloud: &binding, RemoteBase: "/remote/projects"}
            NewQueueService(a, ledger)
            // The queue counters are both zero until B finishes syncing. The
            // machine probe must also see its unfinished admission.
            remote.checkIdle = func(ctx context.Context, target config.Target, runner string) error {
                busy, err := ledger.store.HasUnfinished(ctx)
                if err != nil || !busy || provider.getPolls == 0 || target.Cloud == nil || target.Cloud.Ref != binding.Ref || runner != "/remote/runner" {
                    t.Fatalf("expected a final check on the original busy instance: busy=%v target=%+v runner=%s err=%v", busy, target, runner, err)
                }
                return &ssh.RemoteError{Code: "MACHINE_NOT_IDLE"}
            }
            checkStop := func() {
                t.Helper()
                input := RunInput{Target: new("gpu"), Args: []string{"true"}}
                if mode == "run" {
                    input.Wait, input.AutoStop = new("1m"), true
                }
                result, err := a.Run(ctx, input, RunFeedback{})
                if result.Run == nil {
                    t.Fatal(err)
                }
                stop := result.Run.AutoStop
                if mode == "wait" {
                    if err != nil {
                        t.Fatal(err)
                    }
                    waited, waitErr := a.Wait(ctx, WaitInput{IDs: []string{result.Run.ID}, Timeout: time.Second, AutoStop: true}, nil)
                    if waited.Completed != 1 || len(waited.AutoStops) != 1 {
                        t.Fatal(waited, waitErr)
                    }
                    stop, err = &waited.AutoStops[0], waitErr
                } else if result.Run.Status != "succeeded" || remote.request.Action != wire.ActionCancelAutoStop {
                    t.Errorf("lost result or did not disarm fallback: %s %s", result.Run.Status, remote.request.Action)
                }
                if err == nil || stop == nil || stop.Status != "skipped" || stop.Error != "MACHINE_NOT_IDLE" || stop.RequestID != "" || len(provider.stopped) != 0 {
                    t.Fatalf("shutdown during sync: %+v, calls=%v, err=%v", stop, provider.stopped, err)
                }
            }
            transfer.onSync = checkStop
            transfer.err = errors.New("sync interrupted")
            result, err := submitQueuedForTest(ctx, b, RunInput{})
            if !errors.Is(err, transfer.err) || result.Run == nil || result.Run.Submission != "preparing" {
                t.Fatal(result, err)
            }
            checkStop() // The unfinished admission still blocks shutdown after the transfer exits.
        })
    }
}

func TestWaitAutoStopChecksQueueOnTheFrozenCloudInstance(t *testing.T) {
    for _, tc := range []struct {
        name             string
        queued, reserved int
        probeError       error
        idleError        error
        wantCode         string
    }{
        {name: "pending", queued: 1, wantCode: "QUEUE_NOT_IDLE"},
        {name: "reserved", reserved: 1, wantCode: "QUEUE_NOT_IDLE"},
        {name: "idle"},
        {name: "not_enabled", probeError: &ssh.RemoteError{Code: "QUEUE_NOT_ENABLED"}},
        {name: "direct_work_without_queue", probeError: &ssh.RemoteError{Code: "QUEUE_NOT_ENABLED"}, idleError: &ssh.RemoteError{Code: "MACHINE_NOT_IDLE"}, wantCode: "MACHINE_NOT_IDLE"},
        {name: "machine_unreachable", idleError: errors.New("connection lost"), wantCode: "SHUTDOWN_UNVERIFIED"},
        {name: "read_failure", probeError: errors.New("connection lost"), wantCode: "QUEUE_STATUS_UNAVAILABLE"},
    } {
        t.Run(tc.name, func(t *testing.T) {
            provider := &cloudProviderFixture{}
            projects, binding := cloudRunFixture(t, provider, testRunRemote("succeeded", ""))
            result, err := projects.Run(t.Context(), RunInput{Target: new("gpu"), Args: []string{"true"}}, RunFeedback{})
            if err != nil || result.Run == nil {
                t.Fatal(result, err)
            }
            replacement := binding
            replacement.Ref.ID = "other-instance"
            projects.Settings.Targets["gpu"] = config.Target{Cloud: &replacement}
            remote := &launchCapture{Remote: projects.Runs.Remote}
            remote.checkIdle = func(_ context.Context, target config.Target, runner string) error {
                if target.Cloud == nil || target.Cloud.Ref != binding.Ref || runner != result.Run.Ref.Runner {
                    t.Fatal("machine idle check followed the replacement alias")
                }
                return tc.idleError
            }
            projects.Runs.Remote = remote
            probes := 0
            NewQueueService(projects, stopQueueProbe(func(target config.Target, runner string, req wire.Request) (queue.Result, error) {
                probes++
                if target.Cloud == nil || target.Cloud.Ref != binding.Ref || runner != result.Run.Ref.Runner ||
                    req.Queue.Action != "status" || req.Queue.HostBinding != queueHostBinding(result.Run.Ref.Connection) {
                    t.Fatalf("did not check the saved cloud target: %+v %q %+v", target, runner, req.Queue)
                }
                if tc.probeError != nil {
                    return queue.Result{}, tc.probeError
                }
                return queue.Result{Status: &queue.Status{TargetID: "target-test", Slots: 1, Queued: tc.queued, Reserved: tc.reserved}}, nil
            }))
            waited, err := projects.Wait(t.Context(), WaitInput{IDs: []string{result.Run.ID}, Timeout: time.Second, AutoStop: true}, nil)
            if waited.Completed != 1 || len(waited.AutoStops) != 1 || probes != 1 {
                t.Fatalf("missing attempted stop or queue status check: %+v probes=%d err=%v", waited, probes, err)
            }
            stop := waited.AutoStops[0]
            if stop.Method != "cloud_api" || stop.Target != "gpu" || stop.Instance != binding.Ref.ID {
                t.Fatalf("auto-stop lost the frozen binding: %+v", stop)
            }
            if tc.wantCode == "" {
                if err != nil || !slices.Equal(provider.stopped, []cloud.Ref{binding.Ref}) || stop.Status != "accepted" {
                    t.Fatalf("idle/nonexistent queue prevented stop: %+v, stops=%v, err=%v", stop, provider.stopped, err)
                }
            } else {
                var failure *fault.Error
                if !errors.As(err, &failure) || failure.Code != tc.wantCode || stop.Status != "skipped" ||
                    stop.Error != tc.wantCode || len(provider.stopped) != 0 {
                    t.Fatalf("unsafe stop despite queue work or unknown queue state: %+v, stops=%v, err=%v", stop, provider.stopped, err)
                }
            }
        })
    }
}

func TestRunAndWaitAutoStopUseCloudPowerOffAPI(t *testing.T) {
    p := &cloudProviderFixture{}
    r, _, oldBinding := cloudResourcesFixture(t, p, &cloudBindOps{})
    state := local.New(r.Config.StateDir)
    defer state.Close()
    if err := r.Config.Add(context.Background(), "static", config.Target{Destination: "user@example.com", RemoteBase: "~/projects"}, true); err != nil {
        t.Fatal(err)
    }
    settings, err := r.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    projDir := t.TempDir()
    runs := &execution.Service{
        Index: state, Metadata: state, Observations: state,
        Check:  runCheck(ssh.Report{Arch: "x86_64", RemoteDir: "/remote/project"}),
        Runner: func(context.Context, config.Target, string, bool) (string, error) { return "/remote/runner", nil },
        Send:   sourceSenderStub{sync: acceptSourceSync},
        Remote: testRunRemote("succeeded", ""),
    }
    projects := &Projects{
        Config: r.Config, State: state, Settings: settings, Runs: runs, Cloud: r.Cloud, CWD: projDir,
        Puller: nil,
    }
    target := "gpu"
    wait := "1m"
    res, err := projects.Run(context.Background(), RunInput{
        Target: &target, Wait: &wait, AutoStop: true, Args: []string{"true"}, Policy: CallPolicy{Batch: true},
    }, RunFeedback{})
    if err != nil || res.Run == nil || res.Run.AutoStop == nil {
        t.Fatalf("run --wait --auto-stop failed: res=%+v err=%v", res, err)
    }
    if res.Run.AutoStop.Method != "cloud_api" || res.Run.AutoStop.Instance != oldBinding.Ref.ID || res.Run.AutoStop.RequestID == "" {
        t.Fatalf("expected cloud_api auto_stop metadata, got %+v", res.Run.AutoStop)
    }
    if !reflect.DeepEqual(p.stopped, []cloud.Ref{oldBinding.Ref}) {
        t.Fatalf("expected cloud Stop API called once, got %v", p.stopped)
    }

    // wait --auto-stop calls cloud Stop API once after waited runs finish.
    p.stopped = nil
    waitRes, err := projects.Wait(context.Background(), WaitInput{
        IDs: []string{res.Run.ID}, Timeout: time.Minute, AutoStop: true, Policy: CallPolicy{Batch: true},
    }, nil)
    if err != nil || len(waitRes.AutoStops) != 1 || waitRes.AutoStops[0].Method != "cloud_api" || !reflect.DeepEqual(p.stopped, []cloud.Ref{oldBinding.Ref}) {
        t.Fatalf("wait --auto-stop failed: res=%+v err=%v stopped=%v", waitRes, err, p.stopped)
    }

    // wait --auto-stop rejects static non-cloud targets upfront.
    staticTarget := "static"
    staticRes, err := projects.Run(context.Background(), RunInput{
        Target: &staticTarget, Args: []string{"true"}, Policy: CallPolicy{Batch: true},
    }, RunFeedback{})
    if err != nil || staticRes.Run == nil {
        t.Fatalf("static run failed: %v", err)
    }
    if _, err := projects.Wait(context.Background(), WaitInput{
        IDs: []string{staticRes.Run.ID}, Timeout: time.Minute, AutoStop: true, Policy: CallPolicy{Batch: true},
    }, nil); err == nil {
        t.Fatal("expected wait --auto-stop to reject static non-cloud target")
    }
}
