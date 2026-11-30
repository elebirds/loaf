package main

import (
    "context"
    "fmt"
    "os"
    "os/signal"
    "path/filepath"
    "strings"
    "sync"
    "syscall"

    "github.com/elebirds/loaf/internal/autodl"
    "github.com/elebirds/loaf/internal/cli"
    application "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/credentials"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
    sources "github.com/elebirds/loaf/internal/sync"
    "golang.org/x/term"
)

func main() {
    os.Exit(run())
}

func run() int {
    if ssh.NativeAskpassInvocation(os.Args[1:]) {
        return ssh.AskpassMain(os.Args[1], os.Stdout)
    }
    if len(os.Args) == 3 && os.Args[1] == "__ssh-askpass" {
        return ssh.AskpassMain(os.Args[2], os.Stdout)
    }
    if len(os.Args) == 3 && os.Args[1] == "__ssh-proxy" {
        return runSSHProxy(os.Args[2])
    }
    home, err := os.UserHomeDir()
    if err != nil {
        return 1
    }
    cwd, err := os.Getwd()
    if err != nil {
        return 1
    }
    env := map[string]string{}
    for _, k := range []string{"LOAF_LANG", "LC_ALL", "LC_MESSAGES", "LANG", "TERM", "NO_COLOR"} {
        env[k] = os.Getenv(k)
    }
    var checker application.Checker
    var runner application.RunnerVerifier
    var syncer application.Synchronizer
    var cleaner application.RunCleaner
    var browser application.OutputBrowser
    var puller application.OutputPuller
    var runs *execution.Service
    var operations application.MachineOperations
    var queueRemote application.QueueRemote
    store := config.NewUser(home)
    settings, configErr := store.Load()
    state := local.New(store.StateDir)
    defer state.Close()
    authentication := &cloud.Authentication{Keyring: credentials.Keyring{}, Files: credentials.File{Dir: filepath.Join(store.StateDir, "credentials")}}
    factory := autodl.Factory{
        LookupEnv:   os.LookupEnv,
        ReadSession: authentication.Read,
        SaveSession: authentication.UpdateSession,
    }
    authentication.Authenticate = factory.Login
    cloudService := &cloud.Service{Open: factory.Open, Receipts: cloud.Receipts{Dir: filepath.Dir(state.Path)}}
    connections := ssh.NewConnections()
    defer connections.Close()
    trace := &ssh.Trace{}
    {
        tools, toolErr := ssh.DiscoverTools()
        client := &ssh.Client{Binary: tools.SSH, RsyncBinary: tools.Rsync, Cygpath: tools.Cygpath, ToolError: toolErr, Connections: connections, Trace: trace}
        client.Resolve = cloudConnection(factory.Open)
        for _, account := range settings.Cloud.Accounts {
            if account.Credential.Env != "" {
                client.SensitiveEnv = append(client.SensitiveEnv, account.Credential.Env)
            }
        }
        checker = client
        operations = client
        queueRemote = client
        bootstrap := execution.Bootstrap{Remote: client}
        runner = bootstrap
        rsync := tools.Rsync
        prepare := cachedRunnerPrepare(client, bootstrap)
        sender := ssh.Rsync{Client: client, Binary: rsync}
        runs = &execution.Service{Index: state, Metadata: state, Observations: state, Check: executionCheck{client}, Runner: prepare, Send: sender, Remote: client}
        syncer = sources.Service{Check: client, Runner: prepare, Send: sender}
        cleaner = execution.CleanupService{Runs: runs, Index: state, Remote: client, Runner: prepare}
        browser = execution.OutputBrowser{Remote: client, Runner: prepare}
        puller = sources.PullService{Remote: client, Runner: prepare, Receive: sender}
    }
    ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
    defer cancel()
    app := application.New(application.Dependencies{
        Config: store, State: state, Trace: trace, Cloud: cloudService, Auth: authentication,
        Runs: runs, Checker: checker, Runner: runner, Syncer: syncer, Outputs: browser,
        Puller: puller, Cleaner: cleaner, Operations: operations, LookupEnv: os.LookupEnv, CWD: cwd,
    }, settings)
    app.Queue = application.NewQueueService(app.Projects, queueRemote)
    return cli.Execute(ctx, os.Args[1:], cli.Options{
        App: app, Language: settings.Language, InitError: configErr, Trace: trace,
        ReadPassword: terminalPassword, Env: env, In: os.Stdin, Out: os.Stdout, Err: os.Stderr,
        TerminalError: term.IsTerminal(int(os.Stderr.Fd())),
        Interactive:   term.IsTerminal(int(os.Stdin.Fd())),
    })
}

func runnerTargetKey(target config.Target) string {
    var b strings.Builder
    b.WriteString(target.Destination)
    b.WriteByte('\x00')
    b.WriteString(strings.Join(target.Args, "\x1f"))
    if target.Cloud != nil {
        ref := target.Cloud.Ref
        b.WriteByte('\x00')
        b.WriteString(ref.Provider)
        b.WriteByte(':')
        b.WriteString(ref.Account)
        b.WriteByte(':')
        b.WriteString(ref.Product)
        b.WriteByte(':')
        b.WriteString(ref.ID)
    }
    return b.String()
}

// cachedRunnerPrepare verifies the remote runner at most once per target+arch
// within a single CLI process invocation.
func cachedRunnerPrepare(client *ssh.Client, bootstrap execution.Bootstrap) func(context.Context, config.Target, string, bool) (string, error) {
    return cachedRunnerPrepareWith(client.RunnerArch, bootstrap.Verify)
}

func cachedRunnerPrepareWith(
    runnerArch func(context.Context, config.Target, bool) (string, error),
    verify func(context.Context, config.Target, string, bool) (execution.RunnerInfo, error),
) func(context.Context, config.Target, string, bool) (string, error) {
    var archCache sync.Map
    var pathCache sync.Map
    return func(ctx context.Context, target config.Target, arch string, batch bool) (string, error) {
        tKey := runnerTargetKey(target)
        if arch == "" {
            if cached, ok := archCache.Load(tKey); ok {
                arch = cached.(string)
            } else {
                var err error
                arch, err = runnerArch(ctx, target, batch)
                if err != nil {
                    return "", err
                }
                archCache.Store(tKey, arch)
            }
        }
        pKey := tKey + "\x00" + arch
        if cached, ok := pathCache.Load(pKey); ok {
            return cached.(string), nil
        }
        info, err := verify(ctx, target, arch, batch)
        if err != nil {
            return "", err
        }
        if info.Path != "" {
            pathCache.Store(pKey, info.Path)
            archCache.Store(tKey, arch)
        }
        return info.Path, nil
    }
}

// executionCheck limits automatic checks to the current operation's prerequisites.
type executionCheck struct{ client *ssh.Client }

func (c executionCheck) Check(ctx context.Context, target config.Target, dir string, batch bool) (ssh.Report, error) {
    return c.client.Preflight(ctx, target, dir, batch)
}

// runSSHProxy serves OpenSSH ProxyCommand by piping stdin/stdout to the target's
// resolved TCP endpoint without emitting any text to stdout.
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
    authentication := &cloud.Authentication{Keyring: credentials.Keyring{}, Files: credentials.File{Dir: filepath.Join(store.StateDir, "credentials")}}
    factory := autodl.Factory{
        LookupEnv:   os.LookupEnv,
        ReadSession: authentication.Read,
        SaveSession: authentication.UpdateSession,
    }
    authentication.Authenticate = factory.Login
    client := &ssh.Client{Resolve: cloudConnection(factory.Open)}
    ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
    defer cancel()
    if err := client.Proxy(ctx, target, os.Stdin, os.Stdout); err != nil {
        fmt.Fprintf(os.Stderr, "loaf __ssh-proxy: %v\n", err)
        return 1
    }
    return 0
}
