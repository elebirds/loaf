package client

import (
    "context"
    "io"
    "path/filepath"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

func isolatedHome(t *testing.T) string {
    t.Helper()
    home := t.TempDir()
    t.Setenv("HOME", home)
    t.Setenv("USERPROFILE", home)
    return home
}

type execStub struct {
    MachineOperations
    exec func(context.Context, config.Target, ssh.ExecInput, io.Reader, io.Writer, io.Writer) (ssh.ExecResult, error)
}

func (s execStub) Exec(ctx context.Context, target config.Target, in ssh.ExecInput, stdin io.Reader, stdout, stderr io.Writer) (ssh.ExecResult, error) {
    return s.exec(ctx, target, in, stdin, stdout, stderr)
}

type cloudProviderStub struct {
    cloud.Provider
    get func(context.Context, cloud.Ref) (cloud.Instance, error)
}

func (s cloudProviderStub) Get(ctx context.Context, ref cloud.Ref) (cloud.Instance, error) {
    return s.get(ctx, ref)
}

type pullerStub func(context.Context, task.RunRef, string, []string, config.PullPolicy, bool) (sources.PullResult, error)

func (s pullerStub) Pull(ctx context.Context, ref task.RunRef, dest string, paths []string, policy config.PullPolicy, batch bool) (sources.PullResult, error) {
    return s(ctx, ref, dest, paths, policy, batch)
}

type sourceSenderStub struct {
    sources.Sender
    sync func(context.Context, config.Target, string, string, ssh.SyncInput, bool) (ssh.Transfer, error)
}

func (s sourceSenderStub) Sync(ctx context.Context, target config.Target, remote, root string, in ssh.SyncInput, batch bool) (ssh.Transfer, error) {
    return s.sync(ctx, target, remote, root, in, batch)
}

func acceptSourceSync(context.Context, config.Target, string, string, ssh.SyncInput, bool) (ssh.Transfer, error) {
    return ssh.Transfer{}, nil
}

func runCheck(report ssh.Report) checkerStub {
    return func(context.Context, config.Target, string, bool) (ssh.Report, error) {
        return report, nil
    }
}

type remoteStub struct {
    control     func(context.Context, config.Target, string, wire.Request, bool) (*wire.RunRecord, error)
    observe     func(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error)
    statusBatch func(context.Context, config.Target, string, wire.Request, bool) (map[string]*wire.RunRecord, map[string]string, error)
    follow      func(context.Context, config.Target, string, wire.Request, bool, func(wire.LogEvent) error) error
}

func (r remoteStub) Control(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (*wire.RunRecord, error) {
    return r.control(ctx, target, runner, req, batch)
}

func (r remoteStub) Observe(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (wire.Observation, error) {
    return r.observe(ctx, target, runner, req, batch)
}

func (r remoteStub) StatusBatch(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (map[string]*wire.RunRecord, map[string]string, error) {
    return r.statusBatch(ctx, target, runner, req, batch)
}

func (r remoteStub) Follow(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool, emit func(wire.LogEvent) error) error {
    return r.follow(ctx, target, runner, req, batch, emit)
}

func testRunRemote(status, reason string) remoteStub {
    control := func(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (*wire.RunRecord, error) {
        record := &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: status, Reason: reason, Phase: "command", SupervisorPID: 123}
        if status == "succeeded" {
            record.ExitCode = new(0)
        }
        return record, nil
    }
    return remoteStub{
        control: control,
        observe: func(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (wire.Observation, error) {
            record, err := control(ctx, target, runner, req, batch)
            return wire.Observation{Record: record}, err
        },
        statusBatch: func(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (map[string]*wire.RunRecord, map[string]string, error) {
            records := make(map[string]*wire.RunRecord, len(req.RunIDs))
            for _, id := range req.RunIDs {
                item := req
                item.RunID = id
                records[id], _ = control(ctx, target, runner, item, batch)
            }
            return records, nil, nil
        },
        follow: func(context.Context, config.Target, string, wire.Request, bool, func(wire.LogEvent) error) error {
            return nil
        },
    }
}

func remoteStoppingWith(reason string) remoteStub {
    remote := testRunRemote("succeeded", "")
    remote.observe = testRunRemote("stopped", reason).observe
    return remote
}

type cloudProviderFixture struct {
    source       cloud.CloneSource
    offers       []cloud.Offer
    catalogItems []cloud.CatalogItem
    searchPlan   cloud.Plan
    clonePlan    cloud.Plan
    cloneRef     cloud.Ref
    cloneCount   int
    getStatus    func(poll int, ref cloud.Ref) (cloud.Instance, error)
    getPolls     int
    startNoGPU   int
    startErr     error
    stopped      []cloud.Ref
    stopErr      error
    released     []cloud.Ref
    releaseErr   error
}

func (p *cloudProviderFixture) List(context.Context, int) (cloud.Page, error) {
    return cloud.Page{}, nil
}

func (p *cloudProviderFixture) Get(_ context.Context, r cloud.Ref) (cloud.Instance, error) {
    p.getPolls++
    if p.getStatus != nil {
        return p.getStatus(p.getPolls, r)
    }
    return cloud.Instance{Ref: r, Status: "running", Region: p.source.Region, CloneDataStatus: "succeeded"}, nil
}

func (p *cloudProviderFixture) Connection(context.Context, cloud.Ref) (cloud.Connection, error) {
    return cloud.Connection{Host: "gpu.example.com", Port: 22, User: "root"}, nil
}

func (p *cloudProviderFixture) Create(context.Context, cloud.Plan, *cloud.Offer) (cloud.Ref, error) {
    return cloud.Ref{Provider: "autodl", Product: "standard", Account: "demo", ID: "created-1"}, nil
}

func (p *cloudProviderFixture) Start(context.Context, cloud.Ref) error { return p.startErr }

func (p *cloudProviderFixture) StartWithOptions(_ context.Context, _ cloud.Ref, opts cloud.StartOptions) error {
    if opts.NoGPU {
        p.startNoGPU++
    }
    return p.startErr
}

func (p *cloudProviderFixture) Stop(_ context.Context, r cloud.Ref) error {
    p.stopped = append(p.stopped, r)
    return p.stopErr
}

func (p *cloudProviderFixture) Release(_ context.Context, r cloud.Ref) error {
    p.released = append(p.released, r)
    return p.releaseErr
}

func (p *cloudProviderFixture) Search(_ context.Context, plan cloud.Plan, _, _ int) (cloud.InventoryPage, error) {
    p.searchPlan = plan
    return cloud.InventoryPage{Offers: p.offers, Examined: len(p.offers), Complete: true}, nil
}

func (p *cloudProviderFixture) Catalog(_ context.Context, _ cloud.CatalogInput) (cloud.CatalogPage, error) {
    return cloud.CatalogPage{Items: p.catalogItems, Examined: len(p.catalogItems), Complete: true}, nil
}

func (p *cloudProviderFixture) CloneSource(_ context.Context, r cloud.Ref) (cloud.CloneSource, error) {
    s := p.source
    s.Instance = r
    return s, nil
}

func (p *cloudProviderFixture) Clone(_ context.Context, plan cloud.Plan, _ *cloud.Offer) (cloud.Ref, error) {
    p.cloneCount++
    p.clonePlan = plan
    if p.cloneRef.ID != "" {
        return p.cloneRef, nil
    }
    return cloud.Ref{Provider: "autodl", Product: "standard", Account: plan.Clone.Instance.Account, ID: "new-clone"}, nil
}

type cloudBindOps struct {
    MachineOperations
    stdout       string
    err          error
    lastIn       ssh.ExecInput
    calls        int
    authorizeKey func(context.Context, config.Target, ssh.ExecInput, io.Reader) error
}

func (o *cloudBindOps) Exec(ctx context.Context, target config.Target, in ssh.ExecInput, stdin io.Reader, stdout, _ io.Writer) (ssh.ExecResult, error) {
    o.calls++
    o.lastIn = in
    if stdin != nil && o.authorizeKey != nil {
        if err := o.authorizeKey(ctx, target, in, stdin); err != nil {
            return ssh.ExecResult{Status: "failed"}, err
        }
    }
    if o.stdout != "" && stdout != nil {
        _, _ = io.WriteString(stdout, o.stdout)
    }
    if o.err != nil {
        return ssh.ExecResult{Status: "unconfirmed"}, o.err
    }
    zero := 0
    return ssh.ExecResult{Status: "succeeded", ExitCode: &zero}, nil
}

func cloudResourcesFixture(t *testing.T, p cloud.Provider, ops MachineOperations) (*Resources, cloud.Account, cloud.Binding) {
    t.Helper()
    home := isolatedHome(t)
    root := t.TempDir()
    store := config.New(root, filepath.Join(root, "cfg"), filepath.Join(root, "state"))
    acc := cloud.Account{
        Provider:       "autodl",
        DefaultProduct: "standard",
        Credential:     cloud.CredentialRef{Mode: "session", Env: "TEST_TOKEN"},
    }
    if err := store.AddCloudAccount(context.Background(), "demo", acc, true, true); err != nil {
        t.Fatal(err)
    }
    oldBinding := cloud.Binding{
        Ref:      cloud.Ref{Provider: "autodl", Product: "standard", Account: "demo", ID: "old-src"},
        Settings: acc,
    }
    if err := store.Add(context.Background(), "gpu", config.Target{Cloud: &oldBinding, RemoteBase: DefaultRemoteBase}, true); err != nil {
        t.Fatal(err)
    }
    settings, err := store.Load()
    if err != nil {
        t.Fatal(err)
    }
    r := &Resources{
        Config:     store,
        Settings:   settings,
        Operations: ops,
        CWD:        t.TempDir(),
        HomeDir:    home,
        ReadyWait:  func(context.Context, time.Duration) error { return nil },
        Cloud: &cloud.Service{
            Open:     func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return p, nil },
            Receipts: cloud.Receipts{Dir: filepath.Join(root, "receipts")},
            Wait:     func(context.Context, time.Duration) error { return nil },
        },
    }
    return r, acc, oldBinding
}

type checkerStub func(context.Context, config.Target, string, bool) (ssh.Report, error)

func (f checkerStub) Check(ctx context.Context, target config.Target, directory string, batch bool) (ssh.Report, error) {
    return f(ctx, target, directory, batch)
}

type runnerVerifyStub func(context.Context, config.Target, string, bool) (execution.RunnerInfo, error)

func (f runnerVerifyStub) Verify(ctx context.Context, target config.Target, arch string, batch bool) (execution.RunnerInfo, error) {
    return f(ctx, target, arch, batch)
}
