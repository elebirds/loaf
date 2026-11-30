package main

import (
    "context"
    "encoding/json"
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
)

type proxyProvider struct {
    cloud.Provider
    connection func(cloud.Ref) (cloud.Connection, error)
}

func (p proxyProvider) Connection(_ context.Context, ref cloud.Ref) (cloud.Connection, error) {
    return p.connection(ref)
}

func proxyFixture(t *testing.T, resolve func(int) cloud.Connection) (config.Target, string, cloud.OpenProvider, *int) {
    t.Helper()
    binding := cloud.Binding{
        Ref:      cloud.Ref{Provider: "autodl", Product: "standard", Account: "main", ID: "inst-1"},
        Settings: cloud.Account{Provider: "autodl", DefaultProduct: "pro", Credential: cloud.CredentialRef{Mode: "session", Env: "TEST_TOKEN"}},
    }
    target := config.Target{Cloud: &binding}
    stateDir := t.TempDir()
    calls := 0
    open := func(_ context.Context, account string, settings cloud.Account, product string) (cloud.Provider, error) {
        if account != binding.Ref.Account || settings != binding.Settings || product != binding.Ref.Product {
            t.Fatal("proxy changed the frozen binding", account, settings, product)
        }
        return proxyProvider{connection: func(ref cloud.Ref) (cloud.Connection, error) {
            if ref != binding.Ref {
                t.Fatal("proxy changed the instance", ref)
            }
            calls++
            return resolve(calls), nil
        }}, nil
    }
    return target, stateDir, open, &calls
}

// Use actual local TCP so the tests also check that the existing stdin/stdout
// forwarding and write half-close survive both the cache and retry paths.
func proxyEcho(t *testing.T, prefix string) cloud.Connection {
    t.Helper()
    listener, err := net.Listen("tcp", "127.0.0.1:0")
    if err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { listener.Close() })
    go func() {
        for {
            conn, err := listener.Accept()
            if err != nil {
                return
            }
            _ = conn.SetDeadline(time.Now().Add(5 * time.Second))
            data, _ := io.ReadAll(conn)
            _, _ = io.WriteString(conn, prefix+string(data))
            _ = conn.Close()
        }
    }()
    addr := listener.Addr().(*net.TCPAddr)
    return cloud.Connection{Host: addr.IP.String(), Port: addr.Port, User: "root", Password: "fixture-password"}
}

func checkProxyEcho(t *testing.T, target config.Target, stateDir string, open cloud.OpenProvider, want string) {
    t.Helper()
    ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
    defer cancel()
    var out strings.Builder
    if err := proxySSH(ctx, target, stateDir, open, strings.NewReader("ping"), &out); err != nil || out.String() != want {
        t.Fatalf("proxy stdout=%q, err=%v; want %q", out.String(), err, want)
    }
}

func TestSSHProxyCacheHitSkipsResolutionAndStoresOnlyEndpoint(t *testing.T) {
    endpoint := proxyEcho(t, "cached:")
    target, stateDir, open, calls := proxyFixture(t, func(int) cloud.Connection { return endpoint })
    before := time.Now()
    checkProxyEcho(t, target, stateDir, open, "cached:ping")
    after := time.Now()
    checkProxyEcho(t, target, stateDir, open, "cached:ping")
    if *calls != 1 {
        t.Fatalf("resolved %d times within the TTL", *calls)
    }
    path := proxyCachePath(stateDir, target.Cloud.Ref)
    raw, err := os.ReadFile(path)
    if err != nil {
        t.Fatal(err)
    }
    var fields map[string]json.RawMessage
    if err := json.Unmarshal(raw, &fields); err != nil || len(fields) != 4 || fields["host"] == nil || fields["port"] == nil || fields["user"] == nil || fields["expires_at"] == nil || strings.Contains(string(raw), endpoint.Password) {
        t.Fatalf("cache should contain only the public endpoint: %s (%v)", raw, err)
    }
    ep, ok := readProxyEndpoint(path)
    if !ok || ep.Host != endpoint.Host || ep.Port != endpoint.Port || ep.User != endpoint.User || ep.ExpiresAt.Before(before.Add(30*time.Second)) || ep.ExpiresAt.After(after.Add(30*time.Second)) {
        t.Fatal("unexpected cached endpoint or TTL", ep, ok)
    }
    if runtime.GOOS != "windows" {
        for name, want := range map[string]os.FileMode{path: 0600, filepath.Dir(path): 0700} {
            got, err := os.Stat(name)
            if err != nil || got.Mode().Perm() != want {
                t.Fatalf("cache mode for %s: %v (%v); want %o", name, got, err, want)
            }
        }
    }
}

func TestSSHProxyExpiredCacheRefreshes(t *testing.T) {
    old := proxyEcho(t, "old:")
    fresh := proxyEcho(t, "fresh:")
    target, stateDir, open, calls := proxyFixture(t, func(call int) cloud.Connection {
        if call == 1 {
            return old
        }
        return fresh
    })
    checkProxyEcho(t, target, stateDir, open, "old:ping")
    path := proxyCachePath(stateDir, target.Cloud.Ref)
    raw, err := json.Marshal(proxyEndpoint{Host: old.Host, Port: old.Port, User: old.User, ExpiresAt: time.Now().Add(-time.Second)})
    if err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(path, raw, 0600); err != nil {
        t.Fatal(err)
    }
    checkProxyEcho(t, target, stateDir, open, "fresh:ping")
    checkProxyEcho(t, target, stateDir, open, "fresh:ping")
    if *calls != 2 {
        t.Fatalf("expected a single refresh after expiry, got %d resolves overall", *calls)
    }
}

func TestSSHProxyFailedCachedDialInvalidatesAndRetries(t *testing.T) {
    fresh := proxyEcho(t, "retried:")
    dead, err := net.Listen("tcp", "127.0.0.1:0")
    if err != nil {
        t.Fatal(err)
    }
    addr := dead.Addr().(*net.TCPAddr)
    stale := cloud.Connection{Host: addr.IP.String(), Port: addr.Port, User: "root"}
    if err := dead.Close(); err != nil {
        t.Fatal(err)
    }
    var path string
    target, stateDir, open, calls := proxyFixture(t, func(int) cloud.Connection {
        if _, err := os.Stat(path); !os.IsNotExist(err) {
            t.Fatal("stale endpoint was not removed before refreshing", err)
        }
        return fresh
    })
    path = proxyCachePath(stateDir, target.Cloud.Ref)
    cacheProxyEndpoint(path, stale)
    checkProxyEcho(t, target, stateDir, open, "retried:ping")
    checkProxyEcho(t, target, stateDir, open, "retried:ping")
    if *calls != 1 {
        t.Fatalf("expected one resolve to replace the dead endpoint, got %d", *calls)
    }
}
