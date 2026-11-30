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

func TestPreviewAndSubmissionShareExecutionNormalization(t *testing.T) {
    for _, explicit := range []bool{false, true} {
        service, in, _, remote := executionFixture(t)
        in.File.Run.Command = "printf configured"
        in.File.Run.Setup = "printf setup"
        in.File.Run.Env = map[string]string{"Z_LAST": "private", "A_FIRST": "also-private"}
        in.File.Outputs.Paths = []string{"outputs/", "metrics", "outputs"}
        if !explicit {
            in.Args = nil
        }
        spec, err := ResolveExecution(in.File, in.Args)
        if err != nil {
            t.Fatal(err)
        }
        submitted, err := service.Submit(context.Background(), in, nil)
        if err != nil || !slices.Equal(remote.request.Args, spec.Args) || remote.request.Setup != spec.Setup || !maps.Equal(remote.request.Env, spec.Env) || !slices.Equal(submitted.Ref.Outputs, spec.Outputs) {
            t.Fatal(spec, submitted, remote.request, err)
        }
        if !slices.Equal(spec.Outputs, []string{"outputs", "metrics"}) || !slices.Equal(spec.EnvironmentKeys(), []string{"A_FIRST", "Z_LAST"}) {
            t.Fatal(spec)
        }
        if !explicit && !slices.Equal(spec.Args, []string{"/bin/sh", "-c", in.File.Run.Command}) {
            t.Fatal(spec.Args)
        }
        in.File.Run.Env["Z_LAST"] = "changed"
        in.File.Outputs.Paths[0] = "changed"
        if spec.Env["Z_LAST"] != "private" || spec.Outputs[0] != "outputs" {
            t.Fatal("resolved execution aliases input storage", spec)
        }
    }
    service, in, _, _ := executionFixture(t)
    in.File.Shared = []string{"data/", ".venv", "data"}
    spec, err := ResolveExecution(in.File, in.Args)
    if err != nil || !slices.Equal(spec.Outputs, []string{"outputs"}) || !slices.Equal(spec.SharedDirs, []string{"data", ".venv"}) {
        t.Fatal(spec, err)
    }
    if _, err := service.Submit(context.Background(), in, nil); err != nil {
        t.Fatal("existing Submit File/Args contract changed", err)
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
