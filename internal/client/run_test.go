package client

import (
    "context"
    "errors"
    "net/http"
    "net/http/httptest"
    "os"
    "path/filepath"
    "sync/atomic"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/state/local"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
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

type stubPuller struct {
    err error
}

func (s stubPuller) Pull(context.Context, task.RunRef, string, []string, config.PullPolicy, bool) (sources.PullResult, error) {
    return sources.PullResult{}, s.err
}

func TestFinalizeRunPreservesInstanceOnPullErrorAndReturnsStopError(t *testing.T) {
    p := &m4MockProvider{}
    r, _, oldBinding := m4ResourcesFixture(t, p, &m4MockOps{})
    state := local.New(r.Config.StateDir)
    defer state.Close()
    settings, err := r.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    projDir := t.TempDir()
    runs := &execution.Service{
        Index: state, Metadata: state, Observations: state,
        Check:  autoStopFakeCheck{},
        Runner: func(context.Context, config.Target, string, bool) (string, error) { return "/remote/runner", nil },
        Send:   autoStopFakeSender{},
        Remote: autoStopFakeRemote{},
    }
    pullErr := errors.New("pull disk full")
    projects := &Projects{
        Config: r.Config, State: state, Settings: settings, Runs: runs, Cloud: r.Cloud, CWD: projDir,
        Puller: stubPuller{err: pullErr},
    }
    target := "gpu"
    wait := "1m"
    res, err := projects.Run(context.Background(), RunInput{
        Target: &target, Wait: &wait, Pull: true, AutoStop: true, Args: []string{"true"}, Policy: CallPolicy{Batch: true},
    }, RunFeedback{})
    if !errors.Is(err, pullErr) || len(p.stopped) != 0 || (res.Run != nil && res.Run.AutoStop != nil) {
        t.Fatalf("pull error must preserve cloud instance without stopping: err=%v stopped=%v autoStop=%+v", err, p.stopped, res.Run)
    }

    // When pull is not requested (or succeeds) and cloud stop fails, stopErr is returned cleanly.
    p2 := &failingStopProvider{m4MockProvider: &m4MockProvider{}, stopErr: &cloud.APIError{Code: "TRANSPORT", Unconfirmed: true}}
    r2, _, _ := m4ResourcesFixture(t, p2.m4MockProvider, &m4MockOps{})
    r2.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return p2, nil }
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
    _ = oldBinding
}

type failingStopProvider struct {
    *m4MockProvider
    stopErr error
}

func (p *failingStopProvider) Stop(context.Context, cloud.Ref) error { return p.stopErr }

type runningRemote struct{}

func (runningRemote) Control(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (*wire.RunRecord, error) {
    return &wire.RunRecord{FormatVersion: 1, Request: req, Status: "running", Phase: "command", SupervisorPID: 42}, nil
}
func (runningRemote) Observe(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
    return wire.Observation{Record: &wire.RunRecord{FormatVersion: 1, Request: req, Status: "running", Phase: "command", SupervisorPID: 42}}, nil
}
func (runningRemote) Follow(context.Context, config.Target, string, wire.Request, bool, func(wire.LogEvent) error) error {
    return nil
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
        Check:  autoStopFakeCheck{},
        Runner: func(context.Context, config.Target, string, bool) (string, error) { return "/remote/runner", nil },
        Send:   autoStopFakeSender{},
        Remote: runningRemote{},
    }
    projects := &Projects{Config: store, State: state, Settings: settings, Runs: runs, CWD: projDir}
    target := "lab"
    submitted, err := projects.Run(context.Background(), RunInput{Target: &target, Args: []string{"sleep", "60"}, Policy: CallPolicy{Batch: true}}, RunFeedback{})
    if err != nil || submitted.Run == nil {
        t.Fatal(submitted, err)
    }
    hookURL := srv.URL
    _, _ = projects.Wait(context.Background(), WaitInput{
        IDs:     []string{submitted.Run.ID},
        Timeout: 50 * time.Millisecond,
        Webhook: &hookURL,
        Policy:  CallPolicy{Batch: true},
    }, nil)
    if webhookHits.Load() != 0 {
        t.Fatalf("emitted %d webhooks for non-terminal timed-out run", webhookHits.Load())
    }
    _ = cloud.Ref{}
}
