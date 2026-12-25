package run

import (
    "context"
    "errors"
    "maps"
    "slices"
    "testing"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
)

func TestSubmitUsesResolvedExecution(t *testing.T) {
    for _, explicit := range []bool{false, true} {
        service, in, _, remote := executionFixture(t)
        file := config.ProjectFile{Shared: []string{"data/", ".venv", "data"}}
        file.Run.Command = "printf configured"
        file.Run.Setup = "printf setup"
        file.Run.Env = map[string]string{"Z_LAST": "private", "A_FIRST": "also-private"}
        file.Outputs.Paths = []string{"outputs/", "metrics", "outputs"}
        args := []string{"python", "a b.py"}
        if !explicit {
            args = nil
        }
        spec, err := ResolveExecution(file, args)
        if err != nil {
            t.Fatal(err)
        }
        in.Execution = spec
        file.Run.Env["Z_LAST"] = "changed"
        file.Outputs.Paths[0] = "changed"
        if explicit {
            args[0] = "changed"
        }
        submitted, err := service.Submit(context.Background(), in, nil)
        if err != nil || remote.request.Setup != spec.Setup || !maps.Equal(remote.request.Env, spec.Env) || remote.request.Env["Z_LAST"] != "private" ||
            !slices.Equal(submitted.Ref.Outputs, []string{"outputs", "metrics"}) || !slices.Equal(remote.request.SharedDirs, []string{"data", ".venv"}) {
            t.Fatal(spec, submitted, remote.request, err)
        }
        want := []string{"/bin/sh", "-c", file.Run.Command}
        if explicit {
            want = []string{"python", "a b.py"}
        }
        if !slices.Equal(remote.request.Args, want) || !slices.Equal(spec.EnvironmentKeys(), []string{"A_FIRST", "Z_LAST"}) {
            t.Fatal(remote.request.Args, spec.EnvironmentKeys())
        }
    }
}

func TestResolveExecutionRejectsNestedAndOverlappingSharedDirs(t *testing.T) {
    for _, tc := range []struct {
        name    string
        shared  string
        outputs []string
        reason  string
    }{
        {name: "nested", shared: "data/raw", reason: "invalid_value"},
        {name: "default", shared: "outputs", reason: "conflicting_arguments"},
        {name: "same", shared: "outputs", outputs: []string{"outputs/"}, reason: "conflicting_arguments"},
        {name: "beneath", shared: "outputs", outputs: []string{"outputs/sub"}, reason: "conflicting_arguments"},
        {name: "disjoint", shared: "outputs", outputs: []string{"outputs-other/sub"}},
    } {
        t.Run(tc.name, func(t *testing.T) {
            file := config.ProjectFile{Shared: []string{tc.shared}}
            file.Outputs.Paths = tc.outputs
            spec, err := ResolveExecution(file, []string{"true"})
            if tc.reason == "" {
                if err != nil || !slices.Equal(spec.SharedDirs, file.Shared) || !slices.Equal(spec.Outputs, tc.outputs) {
                    t.Fatalf("spec=%+v err=%v", spec, err)
                }
                return
            }
            var f *fault.Error
            if !errors.As(err, &f) || f.Message != "invalid_shared_dir" || f.Input == nil || f.Input.Argument != "shared_dirs" || f.Input.Reason != tc.reason {
                t.Fatalf("want shared_dirs %s, got %v", tc.reason, err)
            }
        })
    }
}
