package config

import (
    "context"
    "errors"
    "os"
    "path/filepath"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

func TestExecutionPreferencesAndProjectOnlyCommands(t *testing.T) {
    wait, err := ResolveWait("10s", "0s")
    if err != nil || wait != 0 {
        t.Fatal(wait, err)
    }
    zero := 0
    tail, err := ResolveTail(LogSettings{&zero})
    if err != nil || tail != 0 {
        t.Fatal(tail, err)
    }
    for _, value := range []string{"-1s", "25h", "no"} {
        if _, err := ResolveWait(value); err == nil {
            t.Fatal(value)
        }
    }
    store := testStore(t)
    os.MkdirAll(filepath.Dir(store.ConfigFile), 0700)
    if err := os.WriteFile(store.ConfigFile, []byte("format_version = 1\n[run]\nwait = '10s'\nmax_runtime = '3h'\n[logs]\ntail = 20\n"), 0600); err != nil {
        t.Fatal(err)
    }
    if err := store.Add(context.Background(), "lab", Target{Destination: "lab", RemoteBase: "~/projects"}, false); err != nil {
        t.Fatal(err)
    }
    cfg, err := store.Load()
    if err != nil || cfg.Run.Wait != "10s" || cfg.Run.MaxRuntime != "3h" || cfg.Logs.Tail == nil || *cfg.Logs.Tail != 20 {
        t.Fatal(cfg, err)
    }
    os.WriteFile(store.ConfigFile, []byte("format_version = 1\n[run]\ncommand = 'unsafe global command'\n"), 0600)
    if _, err := store.Load(); err == nil {
        t.Fatal("accepted global command")
    }
    root := t.TempDir()
    os.WriteFile(filepath.Join(root, "loaf.toml"), []byte("[run]\ncommand = 'python train.py'\nsetup = 'uv sync'\nwait = '0s'\nmax_runtime = '2h'\n[run.env]\nEXPERIMENT = 'baseline'\n[logs]\ntail = 0\n"), 0600)
    _, project, err := Discover(context.Background(), root)
    if err != nil || project.Run.Env["EXPERIMENT"] != "baseline" || project.Run.Wait != "0s" || project.Run.MaxRuntime != "2h" {
        t.Fatal(project, err)
    }
}

func TestResolveMaxRuntimePrecedenceAndBounds(t *testing.T) {
    for _, tc := range []struct {
        layers []string
        want   time.Duration
    }{
        {[]string{""}, 0},
        {[]string{"6h", "", "1h"}, time.Hour},
        {[]string{"6h", "0s"}, 0},
        {[]string{"168h"}, 168 * time.Hour},
        {[]string{"1ns"}, time.Nanosecond},
    } {
        got, err := ResolveMaxRuntime(tc.layers...)
        if err != nil || got != tc.want {
            t.Fatalf("ResolveMaxRuntime(%q) = %s, %v; want %s", tc.layers, got, err, tc.want)
        }
    }
    for value, reason := range map[string]string{"-1ms": "out_of_range", "168h1ms": "out_of_range", "later": "invalid_type"} {
        _, err := ResolveMaxRuntime(value)
        var failure *fault.Error
        if !errors.As(err, &failure) || failure.Message != "invalid_max_runtime" || failure.Input == nil ||
            failure.Input.Argument != "--max-runtime" || failure.Input.Reason != reason {
            t.Fatalf("%q got incorrect error: %v", value, err)
        }
    }
}
