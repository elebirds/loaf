package main

import (
    "context"
    "crypto/sha256"
    "encoding/json"
    "errors"
    "fmt"
    "io"
    "net"
    "os"
    "os/signal"
    "path/filepath"
    "syscall"
    "time"

    "github.com/elebirds/loaf/internal/autodl"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/credentials"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/privatefs"
    "github.com/elebirds/loaf/internal/ssh"
)

const proxyCacheTTL = 30 * time.Second

// The endpoint cache is independent of SSH authentication and holds no secrets.
type proxyEndpoint struct {
    Host      string    `json:"host"`
    Port      int       `json:"port"`
    User      string    `json:"user"`
    ExpiresAt time.Time `json:"expires_at"`
}

func proxyCachePath(stateDir string, ref cloud.Ref) string {
    key := sha256.Sum256([]byte(ref.Provider + "/" + ref.Product + "/" + ref.Account + "/" + ref.ID))
    return filepath.Join(stateDir, "proxy-cache", fmt.Sprintf("%x.json", key))
}

func readProxyEndpoint(path string) (proxyEndpoint, bool) {
    var ep proxyEndpoint
    if err := privatefs.Check(filepath.Dir(path), true); err != nil {
        return ep, false
    }
    f, err := privatefs.Open(path, false)
    if err != nil {
        return ep, false
    }
    defer f.Close()
    data, err := io.ReadAll(io.LimitReader(f, 4096))
    if err != nil || json.Unmarshal(data, &ep) != nil || ep.Host == "" || ep.User == "" || ep.Port < 1 || ep.Port > 65535 {
        return ep, false
    }
    return ep, time.Now().Before(ep.ExpiresAt)
}

func cacheProxyEndpoint(path string, connection cloud.Connection) {
    dir := filepath.Dir(path)
    if privatefs.MkdirAll(dir) != nil || privatefs.Check(dir, true) != nil {
        return
    }
    data, err := json.Marshal(proxyEndpoint{
        Host: connection.Host, Port: connection.Port, User: connection.User,
        ExpiresAt: time.Now().Add(proxyCacheTTL).UTC(),
    })
    if err == nil {
        _ = privatefs.WriteFileAtomic(path, data)
    }
}

// proxySSH reuses the existing stream transport. Only a cached TCP dial
// failure can retry; once bytes may have been transferred, do not reconnect.
func proxySSH(ctx context.Context, target config.Target, stateDir string, open cloud.OpenProvider, in io.Reader, out io.Writer) error {
    client := &ssh.Client{}
    if target.Cloud == nil {
        return client.Proxy(ctx, target, in, out)
    }
    if err := ssh.Validate(target); err != nil {
        return err
    }
    b := *target.Cloud
    path := proxyCachePath(stateDir, b.Ref)
    if ep, ok := readProxyEndpoint(path); ok {
        connection := cloud.Connection{Host: ep.Host, Port: ep.Port, User: ep.User}
        err := client.Proxy(ctx, resolvedCloudTarget(target, connection), in, out)
        var op *net.OpError
        if ctx.Err() != nil || !errors.As(err, &op) || op.Op != "dial" {
            return err
        }
        _ = os.Remove(path)
    }
    connection, err := resolveCloudConnection(ctx, open, b)
    if err != nil {
        return fault.At(err, "cloud_connection")
    }
    cacheProxyEndpoint(path, connection)
    return client.Proxy(ctx, resolvedCloudTarget(target, connection), in, out)
}

// runSSHProxy serves OpenSSH ProxyCommand without emitting text to stdout.
func runSSHProxy(alias string) int {
    home, err := os.UserHomeDir()
    if err != nil {
        fmt.Fprintf(os.Stderr, "loaf __ssh-proxy: %v\n", err)
        return 1
    }
    store := config.NewUser(home)
    settings, err := store.Load()
    if err != nil {
        fmt.Fprintf(os.Stderr, "loaf __ssh-proxy: %v\n", err)
        return 1
    }
    target, ok := settings.Targets[alias]
    if !ok {
        fmt.Fprintf(os.Stderr, "loaf __ssh-proxy: unknown machine %q\n", alias)
        return 1
    }
    if target.Cloud != nil && target.Cloud.Ref.Provider == "colab" {
        fmt.Fprintf(os.Stderr, "loaf __ssh-proxy: machine %q is a Colab runtime without SSH support\n", alias)
        return 1
    }
    authentication := &cloud.Authentication{Keyring: credentials.Keyring{}, Files: credentials.File{Dir: filepath.Join(store.StateDir, "credentials")}}
    factory := autodl.Factory{
        LookupEnv:   os.LookupEnv,
        ReadSession: authentication.Read,
        SaveSession: authentication.UpdateSession,
    }
    authentication.Authenticate = factory.Login
    ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
    defer cancel()
    if err := proxySSH(ctx, target, store.StateDir, factory.Open, os.Stdin, os.Stdout); err != nil {
        fmt.Fprintf(os.Stderr, "loaf __ssh-proxy: %v\n", err)
        return 1
    }
    return 0
}
