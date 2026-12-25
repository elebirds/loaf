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
    store := testStore(t)
    os.MkdirAll(filepath.Dir(store.ConfigFile), 0700)
    if err := os.WriteFile(store.ConfigFile, []byte("format_version = 1\n[run]\nmax_runtime = '3h'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    if err := store.Add(context.Background(), "lab", Target{Destination: "lab", RemoteBase: "~/projects"}, false); err != nil {
        t.Fatal(err)
    }
    cfg, err := store.Load()
    if err != nil || cfg.Run.MaxRuntime != "3h" {
        t.Fatal(cfg, err)
    }
    os.WriteFile(store.ConfigFile, []byte("format_version = 1\n[run]\ncommand = 'unsafe global command'\n"), 0600)
    if _, err := store.Load(); err == nil {
        t.Fatal("accepted global command")
    }
    root := t.TempDir()
    os.WriteFile(filepath.Join(root, "loaf.toml"), []byte("[run]\ncommand = 'python train.py'\nmax_runtime = '2h'\n[run.env]\nEXPERIMENT = 'baseline'\n"), 0600)
    _, project, err := Discover(context.Background(), root)
    if err != nil || project.Run.Env["EXPERIMENT"] != "baseline" || project.Run.MaxRuntime != "2h" {
        t.Fatal(project, err)
    }
    if err := os.WriteFile(filepath.Join(root, "loaf.toml"), []byte("[run]\nsetup = 'uv sync'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    if _, _, err := Discover(t.Context(), root); err == nil {
        t.Fatal("silently ignored a removed setup command")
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
