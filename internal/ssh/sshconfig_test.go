package ssh

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "io"
    "net"
    "os"
    "path/filepath"
    "runtime"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/wire"
)

func TestRenderConfigStaticAndCloudTargets(t *testing.T) {
    targets := map[string]config.Target{
        "gpu": {
            RemoteBase: "/root/autodl-tmp/loaf/projects",
            Cloud: &cloud.Binding{
                Ref:      cloud.Ref{Provider: "autodl", Product: "pro", Account: "main", ID: "inst-1"},
                Settings: cloud.Account{Provider: "autodl", DefaultProduct: "pro", Credential: cloud.CredentialRef{Mode: "developer", Env: "AUTODL_TOKEN"}},
            },
        },
        "gpu-custom": {
            Args: []string{"-l", "ubuntu", "-i", "~/.ssh/cloud_ed25519"},
            Cloud: &cloud.Binding{
                Ref:      cloud.Ref{Provider: "autodl", Product: "pro", Account: "main", ID: "inst-2"},
                Settings: cloud.Account{Provider: "autodl", DefaultProduct: "pro", Credential: cloud.CredentialRef{Mode: "developer", Env: "AUTODL_TOKEN"}},
            },
        },
        "lab": {
            Destination: "researcher@10.0.0.5",
            Args:        []string{"-p", "2222", "-i", "/Users/alice/my keys/id_ed25519", "-J", "bastion"},
        },
        "ipv6-url": {
            Destination: "ssh://alice@[::1]:2200",
        },
        "existing-alias": {
            Destination: "existing-alias",
        },
    }
    got := RenderConfig(targets, "/usr/local/bin/my loaf")
    for _, want := range []string{
        "Host existing-alias\n",
        "Host gpu\n",
        "    User root\n",
        `    ProxyCommand "/usr/local/bin/my loaf" __ssh-proxy gpu` + "\n",
        "    HostKeyAlias loaf-autodl-inst-1\n",
        "    StrictHostKeyChecking accept-new\n",
        "Host gpu-custom\n",
        "    User ubuntu\n",
        `    ProxyCommand "/usr/local/bin/my loaf" __ssh-proxy gpu-custom` + "\n",
        "    HostKeyAlias loaf-autodl-inst-2\n",
        "    IdentityFile ~/.ssh/cloud_ed25519\n",
        "Host ipv6-url\n",
        "    HostName ::1\n",
        "    User alice\n",
        "    Port 2200\n",
        "Host lab\n",
        "    HostName 10.0.0.5\n",
        "    User researcher\n",
        "    Port 2222\n",
        `    IdentityFile "/Users/alice/my keys/id_ed25519"` + "\n",
        "    ProxyJump bastion\n",
    } {
        if !strings.Contains(got, want) {
            t.Errorf("missing %q in rendered config:\n%s", want, got)
        }
    }
    // Must not shadow an existing ~/.ssh/config Host block when alias == destination.
    if strings.Contains(got, "HostName existing-alias") {
        t.Fatalf("emitted redundant HostName for self-alias:\n%s", got)
    }
    // Targets must be emitted in deterministic sorted order.
    if !(strings.Index(got, "Host existing-alias") < strings.Index(got, "Host gpu\n") &&
        strings.Index(got, "Host gpu\n") < strings.Index(got, "Host gpu-custom") &&
        strings.Index(got, "Host gpu-custom") < strings.Index(got, "Host ipv6-url") &&
        strings.Index(got, "Host ipv6-url") < strings.Index(got, "Host lab")) {
        t.Fatalf("targets not sorted:\n%s", got)
    }
    // Percent signs in loaf binary path must be escaped as %% for OpenSSH ProxyCommand.
    pct := RenderConfig(map[string]config.Target{"gpu": targets["gpu"]}, `/opt/100%fast/loaf`)
    if !strings.Contains(pct, `ProxyCommand "/opt/100%%fast/loaf" __ssh-proxy gpu`) {
        t.Fatalf("percent sign not escaped in ProxyCommand:\n%s", pct)
    }
}

func TestWriteConfigIdempotentIncludeAndPermissions(t *testing.T) {
    home := t.TempDir()
    content := RenderConfig(map[string]config.Target{
        "lab": {Destination: "root@10.0.0.1"},
    }, "/usr/local/bin/loaf")

    loafPath, added, err := WriteConfig(home, content)
    if err != nil || !added {
        t.Fatalf("first WriteConfig: path=%q added=%v err=%v", loafPath, added, err)
    }
    wantPath := filepath.Join(home, ".ssh", "config.d", "loaf")
    if loafPath != wantPath {
        t.Fatalf("got path %q, want %q", loafPath, wantPath)
    }
    gotContent, err := os.ReadFile(loafPath)
    if err != nil || string(gotContent) != content {
        t.Fatalf("loaf config mismatch: %q %v", string(gotContent), err)
    }
    if runtime.GOOS != "windows" {
        info, err := os.Stat(loafPath)
        if err != nil || info.Mode().Perm() != 0600 {
            t.Fatalf("loaf config mode = %v, err = %v", info.Mode().Perm(), err)
        }
    }
    mainConfig := filepath.Join(home, ".ssh", "config")
    mainData, err := os.ReadFile(mainConfig)
    if err != nil || !strings.HasPrefix(string(mainData), "Include ~/.ssh/config.d/loaf\n") {
        t.Fatalf("main config = %q err = %v", string(mainData), err)
    }

    // Second write is idempotent and must not duplicate Include.
    _, added2, err := WriteConfig(home, content+"# updated\n")
    if err != nil || added2 {
        t.Fatalf("second WriteConfig: added=%v err=%v", added2, err)
    }
    mainData2, err := os.ReadFile(mainConfig)
    if err != nil || strings.Count(string(mainData2), "Include ~/.ssh/config.d/loaf") != 1 {
        t.Fatalf("duplicate include: %q %v", string(mainData2), err)
    }

    // Prepending to an existing config puts Include above Host blocks and preserves existing lines.
    home2 := t.TempDir()
    sshDir2 := filepath.Join(home2, ".ssh")
    if err := os.MkdirAll(sshDir2, 0700); err != nil {
        t.Fatal(err)
    }
    existing := "Host personal\n    HostName 192.168.1.2\n    Include ~/.ssh/config.d/loaf\n"
    if err := os.WriteFile(filepath.Join(sshDir2, "config"), []byte(existing), 0600); err != nil {
        t.Fatal(err)
    }
    _, added3, err := WriteConfig(home2, content)
    if err != nil || !added3 {
        t.Fatalf("conditional include inside Host should still add top-level Include: added=%v err=%v", added3, err)
    }
    main3, err := os.ReadFile(filepath.Join(sshDir2, "config"))
    if err != nil || !strings.HasPrefix(string(main3), "Include ~/.ssh/config.d/loaf\n\nHost personal\n") {
        t.Fatalf("unexpected main3:\n%s", string(main3))
    }

    // Existing top-level wildcard Include config.d/* is recognized without rewriting ~/.ssh/config.
    home3 := t.TempDir()
    sshDir3 := filepath.Join(home3, ".ssh")
    if err := os.MkdirAll(sshDir3, 0700); err != nil {
        t.Fatal(err)
    }
    wildcard := "Include config.d/*\n\nHost personal\n    HostName 10.0.0.2\n"
    if err := os.WriteFile(filepath.Join(sshDir3, "config"), []byte(wildcard), 0600); err != nil {
        t.Fatal(err)
    }
    _, added4, err := WriteConfig(home3, content)
    if err != nil || added4 {
        t.Fatalf("wildcard Include should be recognized: added=%v err=%v", added4, err)
    }
}

func TestRemoveHostOnlyChangesItsExactBlock(t *testing.T) {
    home := t.TempDir()
    const before = "# preamble\r\nHost before\r\n    HostName before.example\r\n\r\n"
    const removed = "Host lab\r\n    HostName lab.example\r\n    User old\r\n"
    const after = "# Preserved notes\r\nMatch host *.example\r\n    ServerAliveInterval 30\r\n" +
        "Host lab other\r\n    User shared\r\nHost lab-*\r\n    User wildcard\r\nHost LAB\r\n    HostName another.example"
    dest, _, err := WriteConfig(home, before+removed+after)
    if err != nil {
        t.Fatal(err)
    }
    if err := os.Chmod(dest, 0644); err != nil {
        t.Fatal(err)
    }
    if err := RemoveHost(home, "lab"); err != nil {
        t.Fatal(err)
    }
    if got, err := os.ReadFile(dest); err != nil || string(got) != before+after {
        t.Fatalf("other SSH configuration was changed: %q (%v)", got, err)
    }
    info, err := os.Stat(dest)
    if err != nil {
        t.Fatal(err)
    }
    if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
        t.Fatalf("mode=%o, want 0600", info.Mode().Perm())
    }
    if got, err := os.ReadFile(filepath.Join(home, ".ssh", "config")); err != nil || string(got) != managedIncludeLine+"\n" {
        t.Fatalf("main config changed: %q (%v)", got, err)
    }
    if err := RemoveHost(home, "lab"); err != nil {
        t.Fatal(err)
    }
    if afterNoOp, err := os.Stat(dest); err != nil || !os.SameFile(info, afterNoOp) {
        t.Fatalf("removing an absent block rewrote the export: %v", err)
    }
}

func TestRemoveHostDoesNotCreateAnExport(t *testing.T) {
    home := t.TempDir()
    if err := RemoveHost(home, "lab"); err != nil {
        t.Fatal(err)
    }
    if _, err := os.Stat(filepath.Join(home, ".ssh")); !errors.Is(err, os.ErrNotExist) {
        t.Fatalf("removing a host created ~/.ssh: %v", err)
    }

    dest := filepath.Join(home, ".ssh", "config.d", "loaf")
    if err := os.MkdirAll(dest, 0700); err != nil {
        t.Fatal(err)
    }
    if err := RemoveHost(home, "lab"); err != nil {
        t.Fatal(err)
    }
    if info, err := os.Stat(dest); err != nil || !info.IsDir() {
        t.Fatalf("non-regular export path was changed: %v", err)
    }
}

func TestProxyStaticAndCloudTCPBidirectional(t *testing.T) {
    ln, err := net.Listen("tcp", "127.0.0.1:0")
    if err != nil {
        t.Fatal(err)
    }
    defer ln.Close()
    go func() {
        for {
            conn, err := ln.Accept()
            if err != nil {
                return
            }
            go func(c net.Conn) {
                defer c.Close()
                data, _ := io.ReadAll(c)
                _, _ = c.Write([]byte("echo:"))
                _, _ = c.Write(data)
            }(conn)
        }
    }()
    _, port, err := net.SplitHostPort(ln.Addr().String())
    if err != nil {
        t.Fatal(err)
    }

    // Static target proxy
    client := &Client{}
    var out bytes.Buffer
    staticTarget := config.Target{Destination: "root@127.0.0.1", Args: []string{"-p", port}}
    if err := client.Proxy(context.Background(), staticTarget, strings.NewReader("hello-static"), &out); err != nil {
        t.Fatalf("static Proxy failed: %v", err)
    }
    if out.String() != "echo:hello-static" {
        t.Fatalf("got %q, want %q", out.String(), "echo:hello-static")
    }

    // Cloud target proxy resolves live endpoint dynamically
    resolvedCalls := 0
    cloudClient := &Client{
        Resolve: func(_ context.Context, saved config.Target) (config.Target, string, error) {
            resolvedCalls++
            if saved.Cloud == nil || saved.Cloud.Ref.ID != "inst-proxy" {
                return config.Target{}, "", errors.New("unexpected cloud binding")
            }
            return config.Target{Destination: "ssh://root@127.0.0.1:" + port}, "ignored-password", nil
        },
    }
    cloudTarget := config.Target{Cloud: &cloud.Binding{
        Ref:      cloud.Ref{Provider: "autodl", Product: "pro", Account: "demo", ID: "inst-proxy"},
        Settings: cloud.Account{Provider: "autodl", DefaultProduct: "pro", Credential: cloud.CredentialRef{Mode: "developer", Env: "TOKEN"}},
    }}
    out.Reset()
    if err := cloudClient.Proxy(context.Background(), cloudTarget, strings.NewReader("hello-cloud"), &out); err != nil {
        t.Fatalf("cloud Proxy failed: %v", err)
    }
    if resolvedCalls != 1 || out.String() != "echo:hello-cloud" {
        t.Fatalf("calls=%d out=%q", resolvedCalls, out.String())
    }

    // Context cancellation unblocks Proxy promptly
    holdLn, err := net.Listen("tcp", "127.0.0.1:0")
    if err != nil {
        t.Fatal(err)
    }
    defer holdLn.Close()
    accepted := make(chan net.Conn, 1)
    go func() {
        if c, err := holdLn.Accept(); err == nil {
            accepted <- c
        }
    }()
    _, holdPort, _ := net.SplitHostPort(holdLn.Addr().String())
    ctx, cancel := context.WithCancel(context.Background())
    pr, pw := io.Pipe()
    defer pw.Close()
    done := make(chan error, 1)
    go func() {
        done <- client.Proxy(ctx, config.Target{Destination: "127.0.0.1", Args: []string{"-p", holdPort}}, pr, io.Discard)
    }()
    serverConn := <-accepted
    defer serverConn.Close()
    cancel()
    select {
    case err := <-done:
        if !errors.Is(err, context.Canceled) {
            t.Fatalf("got %v, want context.Canceled", err)
        }
    case <-time.After(2 * time.Second):
        t.Fatal("Proxy did not exit promptly after context cancel")
    }
}

func TestClientHealthWithExplicitAndAutoProbedRunner(t *testing.T) {
    if runtime.GOOS == "windows" {
        t.Skip("POSIX fake ssh helper")
    }
    home := t.TempDir()
    t.Setenv("HOME", home)
    fakeSSH := filepath.Join(t.TempDir(), "ssh")
    if err := os.WriteFile(fakeSSH, []byte("#!/bin/sh\nfor argument do command=$argument; done\nexec /bin/sh -c \"$command\"\n"), 0700); err != nil {
        t.Fatal(err)
    }
    client := &Client{Binary: fakeSSH}
    req := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: "/root/autodl-tmp/proj"}

    // Missing runner returns error cleanly when runner == "" without creating files.
    if _, err := client.Health(context.Background(), config.Target{Destination: "fixture"}, "", req, true); err == nil {
        t.Fatal("expected error when runner is not installed")
    }

    // Install fake versioned runner and verify both runner=="" and explicit runner path work.
    runnerPath := filepath.Join(home, ".local", "share", "loaf", "bin", wire.Version, "loaf-runner")
    if err := os.MkdirAll(filepath.Dir(runnerPath), 0700); err != nil {
        t.Fatal(err)
    }
    resp := wire.Response{
        FormatVersion: wire.FormatVersion,
        Version:       wire.Version,
        OK:            true,
        Health: &wire.MachineHealth{
            HasAutoDLTmp: true,
            GPUs:         []wire.GPUInfo{{Index: 0, Name: "RTX 4090", Utilization: 12}},
        },
    }
    encoded, err := json.Marshal(resp)
    if err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(runnerPath, []byte("#!/bin/sh\ncat >/dev/null\nprintf '%s' "+Quote(string(encoded))+"\n"), 0700); err != nil {
        t.Fatal(err)
    }
    for _, rp := range []string{"", runnerPath} {
        health, err := client.Health(context.Background(), config.Target{Destination: "fixture"}, rp, req, true)
        if err != nil || health == nil || !health.HasAutoDLTmp || len(health.GPUs) != 1 || health.GPUs[0].Name != "RTX 4090" {
            t.Fatalf("runner=%q: health=%+v err=%v", rp, health, err)
        }
    }
}
