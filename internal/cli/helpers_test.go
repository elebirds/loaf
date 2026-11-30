package cli

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "io"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/config"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

type checkStub func(context.Context, config.Target, string, bool) (ssh.Report, error)

func (f checkStub) Check(ctx context.Context, target config.Target, dir string, batch bool) (ssh.Report, error) {
    return f(ctx, target, dir, batch)
}

func checkReport(report ssh.Report) checkStub {
    return func(context.Context, config.Target, string, bool) (ssh.Report, error) {
        return report, nil
    }
}

type pullerStub func(context.Context, task.RunRef, string, []string, config.PullPolicy, bool) (sources.PullResult, error)

func (s pullerStub) Pull(ctx context.Context, ref task.RunRef, dest string, paths []string, policy config.PullPolicy, batch bool) (sources.PullResult, error) {
    return s(ctx, ref, dest, paths, policy, batch)
}

type remoteStub struct {
    execution.Remote
    control func(context.Context, config.Target, string, wire.Request, bool) (*wire.RunRecord, error)
    observe func(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error)
}

func (r remoteStub) Control(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (*wire.RunRecord, error) {
    return r.control(ctx, target, runner, req, batch)
}

func (r remoteStub) Observe(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (wire.Observation, error) {
    return r.observe(ctx, target, runner, req, batch)
}

func parseTestArgv(t *testing.T, argv []string) parsedCommand {
    t.Helper()
    model := &grammar{}
    parser, err := newParser(model)
    if err != nil {
        t.Fatal(err)
    }
    parsed, err := parse(parser, model, argv, bootstrap(parser.Model, argv))
    if err != nil {
        t.Fatalf("parse %q: %v", argv, err)
    }
    return parsed
}

type noInput struct{ t *testing.T }

func (r noInput) Read([]byte) (int, error) {
    r.t.Fatal("finite command attempted to read stdin")
    return 0, io.EOF
}

func decodeTestEnvelope(t *testing.T, out string) envelope {
    t.Helper()
    decoder := json.NewDecoder(strings.NewReader(out))
    var result envelope
    if err := decoder.Decode(&result); err != nil || result.SchemaVersion != 1 {
        t.Fatal(out, err)
    }
    var extra any
    if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
        t.Fatal("stdout contains more than one result", out, err)
    }
    return result
}

func readySSHReport(_ context.Context, _ config.Target, dir string, _ bool) (ssh.Report, error) {
    return ssh.Report{OS: "Linux", Arch: "aarch64", RemoteDir: dir, Writable: true, Issues: []string{}}, nil
}

type testOptions struct {
    client.Dependencies
    Options
}

func fixture(t *testing.T) testOptions {
    t.Helper()
    home := t.TempDir()
    t.Setenv("HOME", home)
    t.Setenv("USERPROFILE", home)
    store := config.New(t.TempDir(), "", "")
    return testOptions{
        Dependencies: client.Dependencies{Config: store, State: local.New(store.StateDir), Checker: checkStub(readySSHReport), CWD: t.TempDir()},
        Options:      Options{Env: map[string]string{"LANG": "C"}, In: strings.NewReader(""), Out: &bytes.Buffer{}, Err: &bytes.Buffer{}},
    }
}

func execute(ctx context.Context, args []string, o testOptions) int {
    settings, err := o.Config.Load()
    o.Options.Language, o.InitError = settings.Language, err
    o.Dependencies.Trace = o.Options.Trace
    o.App = client.New(o.Dependencies, settings)
    return Execute(ctx, args, o.Options)
}

func run(t *testing.T, o testOptions, args ...string) (int, string, string) {
    t.Helper()
    out, errout := &bytes.Buffer{}, &bytes.Buffer{}
    o.Out = out
    o.Err = errout
    code := execute(context.Background(), args, o)
    return code, out.String(), errout.String()
}
