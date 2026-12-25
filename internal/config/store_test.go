package config

import (
    "context"
    "errors"
    "os"
    "os/exec"
    "path/filepath"
    "testing"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/testutil"
)

func testStore(t *testing.T) *Store { t.Helper(); return New(t.TempDir(), "", "") }

func TestSelectionsAndPrecedence(t *testing.T) {
    s := testStore(t)
    ctx := context.Background()
    for _, name := range []string{"a", "b", "c"} {
        if err := s.Add(ctx, name, Target{Destination: name, RemoteBase: "~/projects"}, false); err != nil {
            t.Fatal(err)
        }
    }
    cfg, err := s.Load()
    if err != nil {
        t.Fatal(err)
    }
    for _, tc := range []struct{ explicit, personal, want string }{{"c", "a", "c"}, {"", "a", "a"}} {
        name, _, err := Resolve(tc.explicit, Project{Target: tc.personal}, cfg)
        if err != nil || name != tc.want {
            t.Fatalf("%+v: %q %v", tc, name, err)
        }
    }
    if _, _, err := Resolve("", Project{}, cfg); err == nil {
        t.Fatal("inherited a different project's target")
    }
    if err := s.Add(ctx, "a", Target{Destination: "new", RemoteBase: "~/new"}, false); err == nil {
        t.Fatal("overwrote alias")
    }
    if err := s.Add(ctx, "a", Target{Destination: "new", RemoteBase: "~/new"}, true); err != nil {
        t.Fatal(err)
    }
    testutil.Private(t, s.ConfigFile, false)
}

func TestDiscovery(t *testing.T) {
    root := t.TempDir()
    child := filepath.Join(root, "space 中文", "child")
    if err := os.MkdirAll(child, 0700); err != nil {
        t.Fatal(err)
    }
    if err := exec.Command("git", "init", "-q", root).Run(); err != nil {
        t.Fatal(err)
    }
    got, _, err := Discover(context.Background(), child)
    realRoot, _ := filepath.EvalSymlinks(root)
    if err != nil || got != realRoot {
        t.Fatalf("git root %q %v", got, err)
    }
    configRoot := filepath.Dir(child)
    if err := os.WriteFile(filepath.Join(configRoot, "loaf.toml"), []byte("[run]\ncommand='python train.py'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    got, c, err := Discover(context.Background(), child)
    realRoot, _ = filepath.EvalSymlinks(configRoot)
    if err != nil || got != realRoot || c.Run.Command != "python train.py" {
        t.Fatalf("toml root %q %+v %v", got, c, err)
    }
}

func TestRemotePaths(t *testing.T) {
    for _, s := range []string{"/", "///", "/.", "~/", "~//", "~/../other", "/tmp/../etc", "relative", "/tmp\nother"} {
        if ValidRemotePath(s) {
            t.Errorf("accepted %q", s)
        }
    }
    for _, s := range []string{"~/projects", "/tmp/a space/中文"} {
        if !ValidRemotePath(s) {
            t.Errorf("rejected %q", s)
        }
    }
}

func TestProjectNotifyRejectsBearerEnvAndValidateNotifyChecksFormat(t *testing.T) {
    root := t.TempDir()
    if err := os.WriteFile(filepath.Join(root, "loaf.toml"), []byte("[notify]\nwebhook = 'https://hooks.example.com/x'\nbearer_env = 'SECRET_KEY'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    if _, _, err := Discover(context.Background(), root); err == nil {
        t.Fatal("project loaf.toml accepted bearer_env")
    }
    if err := ValidateNotify(NotifySettings{BearerEnv: "BAD-ENV"}); err == nil {
        t.Fatal("ValidateNotify accepted invalid bearer_env without webhook")
    }
    if err := ValidateNotify(NotifySettings{BearerEnv: "VALID_TOKEN_1"}); err != nil {
        t.Fatalf("ValidateNotify rejected valid bearer_env without webhook: %v", err)
    }
}

func TestDiscoverPropagatesContextCancellationAndStoreLoadValidatesTargets(t *testing.T) {
    ctx, cancel := context.WithCancel(context.Background())
    cancel()
    if _, _, err := Discover(ctx, t.TempDir()); !errors.Is(err, context.Canceled) {
        t.Fatalf("expected context.Canceled from Discover, got %v", err)
    }
    s := testStore(t)
    if err := os.MkdirAll(filepath.Dir(s.ConfigFile), 0700); err != nil {
        t.Fatal(err)
    }
    for _, body := range []string{
        "format_version = 1\n[targets.'bad name']\ndestination = 'host'\nremote_base = '~/projects'\n",
        "format_version = 1\n[targets.lab]\ndestination = 'host'\nremote_base = 'relative'\n",
        "format_version = 1\n[targets.lab]\nremote_base = '~/projects'\n",
        "format_version = 1\n[targets.gpu]\ndestination = 'host'\nremote_base = '~/projects'\n[targets.gpu.cloud.instance]\nprovider = 'autodl'\nproduct = 'standard'\naccount = 'demo'\nid = 'inst-1'\n[targets.gpu.cloud.account_settings]\nprovider = 'autodl'\ndefault_product = 'standard'\n[targets.gpu.cloud.account_settings.credential]\nmode = 'session'\nenv = 'TOK'\n",
    } {
        if err := os.WriteFile(s.ConfigFile, []byte(body), 0600); err != nil {
            t.Fatal(err)
        }
        if _, err := s.Load(); err == nil {
            t.Fatalf("Store.Load accepted invalid target config:\n%s", body)
        }
    }
}

func TestStoreAddPreservesRunModeForSameCloudInstanceOnly(t *testing.T) {
    s := testStore(t)
    ctx := context.Background()
    acc := cloud.Account{Provider: "autodl", DefaultProduct: "standard", Credential: cloud.CredentialRef{Mode: "session", Env: "TOK"}}
    b1 := cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "demo", ID: "inst-1"}, Settings: acc}
    b2 := cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "demo", ID: "inst-2"}, Settings: acc}
    if err := s.Add(ctx, "gpu", Target{Cloud: &b1, RemoteBase: "~/projects"}, false); err != nil {
        t.Fatal(err)
    }
    if err := s.SetRunMode(ctx, "gpu", RunQueue); err != nil {
        t.Fatal(err)
    }
    // Re-binding the exact same cloud instance (e.g., updating RemoteBase) preserves RunQueue.
    if err := s.Add(ctx, "gpu", Target{Cloud: &b1, RemoteBase: "/root/autodl-tmp/loaf/projects"}, true); err != nil {
        t.Fatal(err)
    }
    cfg, err := s.Load()
    if err != nil || cfg.RunMode("gpu") != RunQueue {
        t.Fatalf("same-instance rebind cleared run_mode: %+v %v", cfg.RunModes, err)
    }
    // Replacing with a different cloud instance clears RunQueue.
    if err := s.Add(ctx, "gpu", Target{Cloud: &b2, RemoteBase: "/root/autodl-tmp/loaf/projects"}, true); err != nil {
        t.Fatal(err)
    }
    cfg, err = s.Load()
    if err != nil || cfg.RunMode("gpu") != RunDirect {
        t.Fatalf("different-instance replace kept old run_mode: %+v %v", cfg.RunModes, err)
    }
}

func TestRejectRetiredProjectOptions(t *testing.T) {
    root := t.TempDir()
    for _, text := range []string{"target='lab'", "remote_dir='/tmp/x'", "[logs]\ntail=3", "[run]\nwait='3s'", "[sync]\nallow_large=true", "[sync]\nchecksum=true", "[pull]\nchecksum=true", "[notify]\nwebhook='https://example.org'"} {
        if err := os.WriteFile(filepath.Join(root, "loaf.toml"), []byte(text), 0600); err != nil {
            t.Fatal(err)
        }
        if _, _, err := Discover(t.Context(), root); err == nil {
            t.Fatal("accepted retired option", text)
        }
    }
}
