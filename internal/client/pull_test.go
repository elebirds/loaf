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
    if err := os.WriteFile(filepath.Join(root, "loaf.toml"), []byte("[broken"), 0600); err != nil {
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
    c := &Projects{Config: store, State: state, CWD: cwd, Runs: &execution.Service{Index: state}, Puller: puller, Settings: config.Global{Targets: map[string]config.Target{"saved": {Destination: "replacement"}}}}
    return c, refs, puller
}

func TestPullUsesSavedBindingAndLiteralPaths(t *testing.T) {
    c, refs, puller := pullPlanFixture(t)
    id := refs[0].ID
    for _, in := range []PullInput{
        {ID: id},
        {ID: id, Into: new("../export"), Paths: []string{"outputs/中文 space,comma[1]*?"}, Checksum: new(false)},
    } {
        var events []Progress
        result, err := c.Pull(t.Context(), in, func(event Progress) { events = append(events, event) })
        if err != nil || result == nil || result.RunID != id || result.Policy.Checksum || len(events) != 1 || events[0].RunID != id {
            t.Fatal(result, events, err)
        }
        parent := filepath.Join(filepath.Dir(c.CWD), "loaf-results")
        if in.Into != nil {
            parent = filepath.Join(c.CWD, *in.Into)
        }
        if result.Destination != filepath.Join(parent, id) || puller.refs[len(puller.refs)-1].Connection.Destination != "original" {
            t.Fatal(result, puller.refs)
        }
        if in.Paths != nil && !reflect.DeepEqual(result.Paths, in.Paths) {
            t.Fatal(result.Paths)
        }
    }
}

func TestAutomaticPullIgnoresLaterProjectChanges(t *testing.T) {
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

    observe := remote.observe
    remote.observe = func(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (wire.Observation, error) {
        setBase("second")
        return observe(ctx, target, runner, req, batch)
    }
    result, err := c.Run(t.Context(), RunInput{Target: new("gpu"), Args: []string{"true"}, Wait: true, Pull: true}, RunFeedback{})
    if err != nil || result.Run == nil || result.Run.Pull == nil {
        t.Fatal(result, err)
    }
    id := result.Run.ID
    if result.Run.Pull.Destination != filepath.Join(root, "loaf-results", id) {
        t.Errorf("run changed its download directory: %s", result.Run.Pull.Destination)
    }
    waited, err := c.Wait(t.Context(), WaitInput{ID: id, Timeout: new(time.Second), Pull: true})
    if err != nil || waited.ID == "" || waited.Pull == nil || waited.Pull.Destination != filepath.Join(root, "loaf-results", id) {
        t.Errorf("wait changed its download directory: %+v %v", waited, err)
    }
    pulled, err := c.Pull(t.Context(), PullInput{ID: id}, nil)
    if err != nil || pulled == nil || pulled.Destination != filepath.Join(root, "loaf-results", id) {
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
        Target: new("gpu"), Wait: true, Pull: true, Into: new("run-downloads"), Args: []string{"true"},
    }, RunFeedback{})
    if err != nil || launched.Run == nil || launched.Run.Pull == nil {
        t.Fatalf("run pull failed: %+v %v", launched.Run, err)
    }
    id := launched.Run.ID
    if got, want := launched.Run.Pull.Destination, filepath.Join(cwd, "run-downloads", id); got != want {
        t.Fatalf("run --into: got %q, want %q", got, want)
    }
    waited, err := c.Wait(t.Context(), WaitInput{
        ID: id, Timeout: new(time.Second), Pull: true, Into: new("wait-downloads"),
    })
    if err != nil || waited.ID == "" || waited.Pull == nil {
        t.Fatalf("wait pull failed: %+v %v", waited, err)
    }
    if got, want := waited.Pull.Destination, filepath.Join(cwd, "wait-downloads", id); got != want {
        t.Fatalf("wait --into: got %q, want %q", got, want)
    }
}

func TestPullNeedsExplicitDirectoryWhenOriginalRootMoved(t *testing.T) {
    c, refs, _ := pullPlanFixture(t)
    root := filepath.Dir(c.CWD)
    c.CWD = t.TempDir()
    if err := os.Rename(root, filepath.Join(t.TempDir(), "moved")); err != nil {
        t.Fatal(err)
    }
    in := PullInput{ID: refs[0].ID, Checksum: new(true)}
    if _, err := c.Pull(t.Context(), in, nil); err == nil {
        t.Fatal("recreated missing root")
    }
    in.Into = new("exports")
    plan, err := c.Pull(t.Context(), in, nil)
    if err != nil || !plan.Policy.Checksum {
        t.Fatal(plan, err)
    }
}

func TestPullRejectsInvalidInputsWithoutTransfer(t *testing.T) {
    c, refs, puller := pullPlanFixture(t)
    for _, in := range []PullInput{
        {ID: refs[0].ID, Into: new("")},
        {ID: refs[0].ID, Paths: []string{"../escape"}},
        {ID: refs[0].ID, Paths: []string{}},
        {ID: refs[0].ID, Into: new(filepath.Dir(c.CWD))},
        {ID: refs[0].ID, Into: new(filepath.VolumeName(c.CWD) + string(filepath.Separator))},
        {},
    } {
        result, err := c.Pull(t.Context(), in, nil)
        if err == nil || result != nil || len(puller.refs) != 0 {
            t.Fatal("invalid selection reported or started downloads", in, result, err)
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

func TestMixedProjectsKeepBindingsAndIgnoreProjectPreferences(t *testing.T) {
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
    for _, in := range []PullInput{{ID: refs[0].ID, Into: &firstRoot}, {ID: other.ID, Into: &secondRoot}, {ID: other.ID, Into: &c.CWD}} {
        if _, err := c.Pull(t.Context(), in, nil); testFaultCode(err) != "UNSAFE_PATH" || len(puller.refs) > 0 {
            t.Fatal("unsafe destination", in, err, puller.refs)
        }
    }
    if err := os.WriteFile(filepath.Join(firstRoot, "loaf.toml"), []byte("[pull]\nchecksum=true\n"), 0600); err != nil {
        t.Fatal(err)
    }
    for _, id := range ids {
        row, err := c.Wait(t.Context(), WaitInput{ID: id, Timeout: new(time.Second), Pull: true, Into: new("results")})
        if err != nil {
            t.Fatal(err)
        }
        if row.ID != id || row.Pull == nil || row.Pull.RunID != id || row.Pull.Policy.Checksum ||
            row.Pull.Destination != filepath.Join(c.CWD, "results", id) {
            t.Fatal(row, row.Pull)
        }
    }
    if len(puller.refs) != 2 || puller.refs[0].Connection.Destination != "other" || puller.refs[1].Connection.Destination != "original" {
        t.Fatal(puller.refs)
    }
    for _, id := range ids {
        pulled, err := c.Pull(t.Context(), PullInput{ID: id, Into: new("results"), Checksum: new(false)}, nil)
        if err != nil || pulled.RunID != id || pulled.Policy.Checksum {
            t.Fatal(pulled, err)
        }
    }
}
