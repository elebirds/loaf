package client

import (
    "context"
    "errors"
    "os"
    "path/filepath"
    "reflect"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/state/local"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

type recordingPuller struct {
    refs         []task.RunRef
    destinations []string
    policies     []config.PullPolicy
}

func (p *recordingPuller) Pull(_ context.Context, ref task.RunRef, destination string, paths []string, policy config.PullPolicy, _ bool) (sources.PullResult, error) {
    p.refs = append(p.refs, ref)
    p.destinations = append(p.destinations, destination)
    p.policies = append(p.policies, policy)
    return sources.PullResult{RunID: ref.ID, Target: ref.Target, Destination: destination, Paths: paths, Policy: policy}, nil
}

func pullPlanFixture(t *testing.T) (*Projects, []task.RunRef, *recordingPuller) {
    t.Helper()
    root, err := filepath.EvalSymlinks(t.TempDir())
    if err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(root, "loaf.toml"), []byte("[pull]\nbase_dir='project-results'\nchecksum=false\n"), 0600); err != nil {
        t.Fatal(err)
    }
    cwd := filepath.Join(root, "source")
    if err := os.Mkdir(cwd, 0700); err != nil {
        t.Fatal(err)
    }
    store := config.New(t.TempDir(), "", "")
    state := local.New(store.StateDir)
    project, err := state.Select(context.Background(), root, "")
    if err != nil {
        t.Fatal(err)
    }
    refs := []task.RunRef{}
    for _, id := range []string{"r_000000000000000000000001", "r_000000000000000000000002"} {
        attempted := time.Now().UTC()
        ref := task.RunRef{ID: id, ProjectID: project.ID, Target: "saved", Connection: config.Target{Destination: "original", RemoteBase: "~/projects"}, RemoteDir: "/remote/project", Runner: "/helper", Version: wire.Version, Outputs: []string{"outputs", "checkpoints"}, CreatedAt: attempted, AttemptedAt: &attempted, Submission: "submitted"}
        if err := state.SaveRun(context.Background(), ref); err != nil {
            t.Fatal(err)
        }
        refs = append(refs, ref)
    }
    puller := &recordingPuller{}
    c := &Projects{Config: store, State: state, CWD: cwd, Runs: &execution.Service{Index: state}, Puller: puller, Settings: config.Global{Pull: config.PullSettings{BaseDir: "user-results", Checksum: new(true)}, Targets: map[string]config.Target{"saved": {Destination: "replacement"}}}}
    return c, refs, puller
}

func TestPullPlanMatchesEffectivePolicyAndRunDirectories(t *testing.T) {
    c, refs, puller := pullPlanFixture(t)
    plan, err := c.planPull(t.Context(), PullInput{IDs: []string{refs[0].ID}})
    if err != nil {
        t.Fatal(err)
    }
    if plan.selections[0].policy.Checksum || plan.selections[0].destination != filepath.Join(filepath.Dir(c.CWD), "project-results", refs[0].ID) {
        t.Fatal(plan)
    }
    if _, err := os.Stat(plan.selections[0].destination); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("planning wrote a destination", err)
    }
    if len(puller.refs) != 0 {
        t.Fatal("planning downloaded")
    }
    for _, test := range []struct {
        name  string
        input PullInput
    }{
        {"latest with parent", PullInput{Into: new("../export"), Paths: []string{"outputs/中文 space,comma[1]*?"}, Checksum: new(false)}},
        {"batch defaults", PullInput{IDs: []string{refs[0].ID, refs[1].ID}}},
        {"batch isolation", PullInput{IDs: []string{refs[0].ID, refs[1].ID}, Into: new("../comparison")}},
        {"single with parent", PullInput{IDs: []string{refs[0].ID}, Into: new("../comparison")}},
    } {
        t.Run(test.name, func(t *testing.T) {
            plan, err := c.planPull(t.Context(), test.input)
            if err != nil || plan.selections[0].policy.Checksum {
                t.Fatal(plan, err)
            }
            result, err := c.Pull(t.Context(), test.input, nil)
            if err != nil {
                t.Fatal(result, err)
            }
            single := len(test.input.IDs) <= 1
            if (result.Single != nil) != single || (result.Batch != nil) == single {
                t.Fatal("result shape does not match run count", result)
            }
            parent := filepath.Join(filepath.Dir(c.CWD), "project-results")
            if test.input.Into != nil {
                parent = filepath.Join(c.CWD, *test.input.Into)
            }
            start := len(puller.refs) - len(plan.selections)
            for i, row := range plan.selections {
                if row.destination != puller.destinations[start+i] || puller.refs[start+i].Connection.Destination != "original" {
                    t.Fatal(row, puller)
                }
                if row.destination != filepath.Join(parent, row.ref.ID) {
                    t.Fatal(row)
                }
            }
            if test.input.Paths != nil && !reflect.DeepEqual(plan.selections[0].paths, test.input.Paths) {
                t.Fatal(plan.selections[0].paths)
            }
        })
    }
}

func TestAutomaticPullKeepsCallingProjectsSettings(t *testing.T) {
    remote := testRunRemote("succeeded", "")
    c, _ := cloudRunFixture(t, &cloudProviderFixture{}, &remote)
    c.Puller = &recordingPuller{}
    root, err := filepath.EvalSymlinks(c.CWD)
    if err != nil {
        t.Fatal(err)
    }
    setBase := func(base string) {
        t.Helper()
        if err := os.WriteFile(filepath.Join(root, "loaf.toml"), []byte("[pull]\nbase_dir='"+base+"'\n"), 0600); err != nil {
            t.Fatal(err)
        }
    }
    setBase("first")
    observe := remote.observe
    remote.observe = func(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (wire.Observation, error) {
        setBase("second")
        return observe(ctx, target, runner, req, batch)
    }
    result, err := c.Run(t.Context(), RunInput{Target: new("gpu"), Args: []string{"true"}, Wait: new("1m"), Pull: true}, RunFeedback{})
    if err != nil || result.Run == nil || result.Run.Pull == nil {
        t.Fatal(result, err)
    }
    id := result.Run.ID
    if result.Run.Pull.Destination != filepath.Join(root, "first", id) {
        t.Errorf("run changed its download directory: %s", result.Run.Pull.Destination)
    }
    waited, err := c.Wait(t.Context(), WaitInput{IDs: []string{id}, Timeout: time.Second, Pull: true}, func(execution.View) {
        setBase("third")
    })
    if err != nil || waited.Completed != 1 || waited.Runs[0].Pull == nil || waited.Runs[0].Pull.Destination != filepath.Join(root, "second", id) {
        t.Errorf("wait changed its download directory: %+v %v", waited, err)
    }
    pulled, err := c.Pull(t.Context(), PullInput{IDs: []string{id}}, nil)
    if err != nil || pulled.Single == nil || pulled.Single.Destination != filepath.Join(root, "third", id) {
        t.Fatalf("fresh pull ignored current settings: %+v %v", pulled, err)
    }
}

func TestRunAndWaitIntoAlwaysUseRunSubdirectory(t *testing.T) {
    c, _ := cloudRunFixture(t, &cloudProviderFixture{}, testRunRemote("succeeded", ""))
    c.Puller = &recordingPuller{}
    cwd, err := filepath.EvalSymlinks(c.CWD)
    if err != nil {
        t.Fatal(err)
    }
    launched, err := c.Run(t.Context(), RunInput{
        Target: new("gpu"), Wait: new("1m"), Pull: true, Into: new("run-downloads"), Args: []string{"true"},
    }, RunFeedback{})
    if err != nil || launched.Run == nil || launched.Run.Pull == nil {
        t.Fatalf("run pull failed: %+v %v", launched.Run, err)
    }
    id := launched.Run.ID
    if got, want := launched.Run.Pull.Destination, filepath.Join(cwd, "run-downloads", id); got != want {
        t.Fatalf("run --into: got %q, want %q", got, want)
    }
    waited, err := c.Wait(t.Context(), WaitInput{
        IDs: []string{id}, Timeout: time.Second, Pull: true, Into: new("wait-downloads"),
    }, nil)
    if err != nil || waited.Completed != 1 || waited.Runs[0].Pull == nil {
        t.Fatalf("wait pull failed: %+v %v", waited, err)
    }
    if got, want := waited.Runs[0].Pull.Destination, filepath.Join(cwd, "wait-downloads", id); got != want {
        t.Fatalf("wait --into: got %q, want %q", got, want)
    }
}

func TestWaitPullBatchesSuccessfulRunsAndMapsRows(t *testing.T) {
    for _, into := range []*string{nil, new("../wait-results")} {
        c, refs, _ := pullPlanFixture(t)
        t.Cleanup(func() { c.State.Close() })
        c.Runs.Remote = testRunRemote("succeeded", "")
        peer := make(chan struct{})
        c.Puller = pullerStub(func(ctx context.Context, ref task.RunRef, dest string, paths []string, policy config.PullPolicy, _ bool) (sources.PullResult, error) {
            if ref.ID == refs[0].ID {
                select {
                case <-peer:
                case <-ctx.Done():
                    return sources.PullResult{}, ctx.Err()
                }
            } else {
                close(peer)
            }
            return sources.PullResult{RunID: ref.ID, Destination: dest, Paths: paths, Policy: policy}, nil
        })
        ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
        waited, err := c.Wait(ctx, WaitInput{
            IDs: []string{refs[0].ID, refs[1].ID}, Timeout: time.Second, Pull: true, Into: into, Policy: CallPolicy{Batch: true},
        }, nil)
        cancel()
        if err != nil || waited.Completed != 2 {
            t.Fatalf("wait did not batch its pulls: %+v %v", waited, err)
        }
        base := "project-results"
        if into != nil {
            base = "wait-results"
        }
        for i, v := range waited.Runs {
            dest := filepath.Join(filepath.Dir(c.CWD), base, refs[i].ID)
            if v.Pull == nil || v.Pull.RunID != refs[i].ID || v.Pull.Destination != dest {
                t.Fatalf("pull row %d: got %+v, want %q", i, v.Pull, dest)
            }
        }
    }
}

func TestUXFPullDefaultsIndependentLayersAndExplicitFalse(t *testing.T) {
    c, refs, _ := pullPlanFixture(t)
    root := filepath.Dir(c.CWD)
    for _, test := range []struct {
        text, baseDir string
        checksum      bool
    }{
        {"", "user-results", true},
        {"[pull]\nchecksum=false\n", "user-results", false},
        {"[pull]\nbase_dir='another'\n", "another", true},
    } {
        if err := os.WriteFile(filepath.Join(root, "loaf.toml"), []byte(test.text), 0600); err != nil {
            t.Fatal(err)
        }
        p, err := c.planPull(t.Context(), PullInput{IDs: []string{refs[0].ID}})
        if err != nil || p.selections[0].policy.BaseDir != test.baseDir || p.selections[0].policy.Checksum != test.checksum {
            t.Fatal(p, err)
        }
        p, err = c.planPull(t.Context(), PullInput{IDs: []string{refs[0].ID}, Checksum: new(false)})
        if err != nil || p.selections[0].policy.Checksum {
            t.Fatal(p, err)
        }
    }
    c.Settings.Pull = config.PullSettings{}
    if err := os.WriteFile(filepath.Join(root, "loaf.toml"), nil, 0600); err != nil {
        t.Fatal(err)
    }
    p, err := c.planPull(t.Context(), PullInput{IDs: []string{refs[0].ID}})
    if err != nil || p.selections[0].policy.BaseDir != "loaf-results" || p.selections[0].policy.Checksum {
        t.Fatal(p, err)
    }
}

func TestPullPlanPreservesExplicitDestinationOverride(t *testing.T) {
    c, refs, _ := pullPlanFixture(t)
    if err := os.WriteFile(filepath.Join(filepath.Dir(c.CWD), "loaf.toml"), []byte("[pull]\nbase_dir='.'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    in := PullInput{IDs: []string{refs[0].ID}, Into: new("exports")}
    p, err := c.planPull(t.Context(), in)
    if err != nil || p.selections[0].destination != filepath.Join(c.CWD, "exports", refs[0].ID) {
        t.Fatal(p, err)
    }
    if _, err := c.Pull(context.Background(), in, nil); err != nil {
        t.Fatal(err)
    }
    in.Into = nil
    if _, err := c.planPull(t.Context(), in); err == nil {
        t.Fatal("unsafe default accepted")
    }
}

func TestPullPlanRejectsInvalidInputsWithoutTransfer(t *testing.T) {
    c, refs, puller := pullPlanFixture(t)
    for _, in := range []PullInput{
        {IDs: []string{refs[0].ID, refs[1].ID}, Into: new("")},
        {IDs: []string{refs[0].ID}, Into: new("")},
        {IDs: []string{refs[0].ID}, Paths: []string{"../escape"}},
        {IDs: []string{refs[0].ID}, Paths: []string{}},
        {IDs: []string{refs[0].ID}, Into: new(filepath.Dir(c.CWD))},
        {IDs: []string{refs[0].ID}, Into: new("exports"), Concurrency: new(2)},
    } {
        if _, err := c.planPull(t.Context(), in); err == nil {
            t.Fatal("accepted", in)
        }
    }
    if len(puller.refs) != 0 {
        t.Fatal("validation transferred")
    }
}

func TestUXFBatchProgressNamesEachAttemptAndCancellationCoverage(t *testing.T) {
    c, refs, puller := pullPlanFixture(t)
    in := PullInput{IDs: []string{refs[0].ID, refs[1].ID}, Into: new("comparison")}
    events := []Progress{}
    result, err := c.Pull(context.Background(), in, func(event Progress) { events = append(events, event) })
    if err != nil || result.Batch.Completed != 2 || len(events) != 2 {
        t.Fatal(result, events, err)
    }
    for i, event := range events {
        if event.RunID != refs[i].ID || event.Stage != "pull" {
            t.Fatal(events)
        }
    }
    before := len(puller.refs)
    ctx, cancel := context.WithCancel(context.Background())
    cancel()
    result, err = c.Pull(ctx, in, nil)
    if testFaultCode(err) != "PULL_PARTIAL" || result.Batch == nil || result.Batch.Unexamined != 2 || result.Batch.Completed != 0 || result.Batch.Failed != 0 || len(puller.refs) != before {
        t.Fatal(result, err)
    }
    if len(result.Batch.Runs) != len(refs) {
        t.Fatal(result.Batch.Runs)
    }
    for i, row := range result.Batch.Runs {
        if testFaultCode(row.Error) != "NOT_EXAMINED" || row.Result.RunID != refs[i].ID || filepath.Base(row.Result.Destination) != refs[i].ID {
            t.Fatalf("unexamined row must have its own error: %+v", row)
        }
    }
}
func testFaultCode(err error) string {
    var f *fault.Error
    if errors.As(err, &f) {
        return f.Code
    }
    return ""
}

func TestInvalidBatchDoesNotReportDownloads(t *testing.T) {
    c, refs, puller := pullPlanFixture(t)
    ids := []string{refs[0].ID, refs[1].ID}
    for _, in := range []PullInput{
        {IDs: ids, Into: new("comparison"), Paths: []string{"../escape"}},
        {IDs: ids, Into: new(filepath.VolumeName(c.CWD) + string(filepath.Separator))},
    } {
        result, err := c.Pull(t.Context(), in, nil)
        if err == nil || result.Batch != nil || result.Single != nil || len(puller.refs) != 0 {
            t.Fatal("invalid selection reported or started downloads", result, err)
        }
    }
}

func TestMixedProjectsKeepBindingsAndDownloadPreferences(t *testing.T) {
    c, refs, puller := pullPlanFixture(t)
    c.Runs.Remote = testRunRemote("succeeded", "")
    firstRoot := filepath.Dir(c.CWD)
    secondRoot, err := filepath.EvalSymlinks(t.TempDir())
    if err != nil {
        t.Fatal(err)
    }
    second, err := c.State.Select(t.Context(), secondRoot, "")
    if err != nil {
        t.Fatal(err)
    }
    other := refs[1]
    other.ProjectID, other.ID = second.ID, "r_000000000000000000000003"
    other.Connection.Destination, other.RemoteDir = "other", "/remote/other"
    if err := c.State.SaveRun(t.Context(), other); err != nil {
        t.Fatal(err)
    }
    c.CWD, err = filepath.EvalSymlinks(t.TempDir())
    if err != nil {
        t.Fatal(err)
    }
    ids := []string{other.ID, refs[0].ID}
    for _, into := range []string{firstRoot, secondRoot, c.CWD} {
        if _, err := c.Pull(t.Context(), PullInput{IDs: ids, Into: &into}, nil); testFaultCode(err) != "UNSAFE_PATH" || len(puller.refs) > 0 {
            t.Fatal("unsafe batch", into, err, puller.refs)
        }
    }
    in := WaitInput{IDs: ids, Timeout: time.Second, Pull: true, Into: new("results")}
    waited, err := c.Wait(t.Context(), in, func(execution.View) {
        if err := os.WriteFile(filepath.Join(firstRoot, "loaf.toml"), []byte("[pull]\nchecksum=true\n"), 0600); err != nil {
            t.Fatal(err)
        }
    })
    if err != nil || waited.Completed != 2 || len(puller.refs) != 2 {
        t.Fatal(waited, puller, err)
    }
    for i, id := range ids {
        row := waited.Runs[i]
        if row.ID != id || row.Pull == nil || row.Pull.RunID != id || row.Pull.Policy.Checksum != (i == 0) ||
            row.Pull.Destination != filepath.Join(c.CWD, "results", id) {
            t.Fatal(row, row.Pull)
        }
    }
    if puller.refs[0].Connection.Destination != "other" || puller.refs[1].Connection.Destination != "original" {
        t.Fatal(puller.refs)
    }
    pulled, err := c.Pull(t.Context(), PullInput{IDs: ids, Into: new("results"), Checksum: new(false)}, nil)
    if err != nil || pulled.Batch.Completed != 2 || pulled.Batch.Runs[0].Result.Policy.Checksum || pulled.Batch.Runs[1].Result.Policy.Checksum {
        t.Fatal(pulled.Batch, err)
    }
}
