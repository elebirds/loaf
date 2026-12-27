package client

import (
    "bytes"
    "context"
    "errors"
    "path/filepath"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/state/local"
)

type stubColabClientProvider struct {
    createdID  string
    models     []string
    balance    float64
    released   bool
    pings      int
    proxyToken string
}

func (p *stubColabClientProvider) List(context.Context, int) (cloud.Page, error) {
    if p.released || p.createdID == "" {
        return cloud.Page{Account: "ultra", Product: "tun", Instances: []cloud.Instance{}, Complete: true}, nil
    }
    return cloud.Page{
        Account: "ultra", Product: "tun", Complete: true, Examined: 1,
        Instances: []cloud.Instance{{
            Ref:                cloud.Ref{Provider: "colab", Product: "tun", Account: "ultra", ID: p.createdID},
            Name:               p.createdID,
            Status:             "running",
            NativeStatus:       "ASSIGNED",
            GPUModel:           "G4",
            GPUCount:           1,
            AcceleratorVariant: "gpu",
            MachineShape:       "highmem",
            ObservedAt:         time.Now().UTC(),
        }},
    }, nil
}

func (p *stubColabClientProvider) Get(_ context.Context, ref cloud.Ref) (cloud.Instance, error) {
    if p.released || ref.ID != p.createdID {
        return cloud.Instance{}, &cloud.APIError{Code: "INSTANCE_NOT_FOUND"}
    }
    now := time.Now().UTC()
    return cloud.Instance{
        Ref: ref, Name: ref.ID, Status: "running", NativeStatus: "ASSIGNED",
        GPUModel: "G4", GPUCount: 1, AcceleratorVariant: "gpu", MachineShape: "highmem",
        ProxyURL:   "https://runtime.prod.colab.dev",
        Kernels:    &cloud.KernelSummary{Count: 1, BusyCount: 0, Connections: 1, LastActivity: &now},
        ObservedAt: now,
    }, nil
}

func (p *stubColabClientProvider) Connection(context.Context, cloud.Ref) (cloud.Connection, error) {
    return cloud.Connection{}, &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
}
func (p *stubColabClientProvider) Create(context.Context, cloud.Plan, *cloud.Offer) (cloud.Ref, error) {
    return cloud.Ref{}, &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
}
func (p *stubColabClientProvider) Start(context.Context, cloud.Ref) error {
    return &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
}
func (p *stubColabClientProvider) Stop(context.Context, cloud.Ref) error {
    return &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
}
func (p *stubColabClientProvider) MinPollInterval() time.Duration     { return 30 * time.Second }
func (p *stubColabClientProvider) DefaultPollInterval() time.Duration { return 60 * time.Second }
func (p *stubColabClientProvider) MaxPollBackoff() time.Duration      { return 10 * time.Minute }
func (p *stubColabClientProvider) AccountInfo(context.Context) (cloud.AccountInfo, error) {
    bal := p.balance
    return cloud.AccountInfo{Provider: "colab", SubscriptionTier: "pro_plus", ComputeUnitsBalance: &bal, EligibleModels: []string{"H100", "G4", "A100"}}, nil
}
func (p *stubColabClientProvider) CreateDirect(_ context.Context, plan cloud.Plan, _ string, _ func(string) error) (cloud.Ref, error) {
    m := plan.Requirements.GPUModels[0]
    p.models = append(p.models, m)
    if m == "H100" {
        return cloud.Ref{}, &cloud.APIError{Code: "NO_STOCK", HTTPStatus: 503, NoStock: true}
    }
    p.createdID = "m-s-colab99"
    return cloud.Ref{Provider: "colab", Product: "tun", Account: "ultra", ID: p.createdID}, nil
}
func (p *stubColabClientProvider) Proxy(context.Context, cloud.Ref) (cloud.ProxyConnection, error) {
    exp := time.Now().Add(time.Hour).UTC()
    return cloud.ProxyConnection{URL: "https://runtime.prod.colab.dev", Token: p.proxyToken, ExpiresAt: &exp}, nil
}
func (p *stubColabClientProvider) KeepAlive(context.Context, cloud.Ref) (cloud.KeepAliveResult, error) {
    p.pings++
    return cloud.KeepAliveResult{TunnelPinged: true, TokenRefreshed: true, ObservedAt: time.Now().UTC()}, nil
}
func (p *stubColabClientProvider) Release(context.Context, cloud.Ref) error {
    p.released = true
    return nil
}

func TestColabAcquireProxyBindCredentialsKeepAliveAndSSHGuard(t *testing.T) {
    home := t.TempDir()
    store := config.New(home, filepath.Join(home, "cfg"), filepath.Join(home, "state"))
    prov := &stubColabClientProvider{balance: 1500.0, proxyToken: "secret-proxy-tok"}
    cloudSvc := &cloud.Service{
        Open:     func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return prov, nil },
        Receipts: cloud.Receipts{Dir: filepath.Join(home, "state", "cloud")},
        Wait:     func(context.Context, time.Duration) error { return nil },
    }
    state := local.New(store.StateDir)
    defer state.Close()
    app := New(Dependencies{Config: store, State: state, Cloud: cloudSvc, CWD: home}, config.Global{FormatVersion: 1, Targets: map[string]config.Target{}})

    acc := cloud.Account{Provider: "colab", DefaultProduct: "tun", Credential: cloud.CredentialRef{Mode: "adc"}}
    if _, err := app.Resources.AddCloudAccount(context.Background(), CloudAccountInput{Name: "ultra", Account: acc, Default: true}); err != nil {
        t.Fatalf("AddCloudAccount colab failed: %v", err)
    }

    // Preview is offline and lists Colab-specific pending checks.
    hiMem := true
    minCCU := 100.0
    in := CloudAcquireInput{
        Name: "colab-g4",
        Plan: CloudPlanInput{Explicit: cloud.Profile{
            Pool:  []string{"H100", "G4"},
            Colab: cloud.ColabProfile{HighMem: &hiMem, MinCCUBalance: &minCCU},
        }},
        Limit: 100,
    }
    preview, err := app.Resources.CloudPreview(context.Background(), in)
    if err != nil {
        t.Fatalf("CloudPreview colab failed: %v", err)
    }
    if preview.Plan.PollInterval != "60s" || !strings.Contains(strings.Join(preview.PendingChecks, ","), "proxy") {
        t.Fatalf("unexpected colab preview: %+v", preview)
    }

    // Real acquisition skips SSH probing, binds alias via Proxy readiness, and passes AccountInfo to approval.
    var approvedInfo *cloud.AccountInfo
    in.Yes = false
    res, err := app.Resources.CloudAcquire(context.Background(), in, func(_ context.Context, a CloudApproval) error {
        approvedInfo = a.AccountInfo
        return nil
    }, nil)
    if err != nil {
        t.Fatalf("CloudAcquire colab failed: %v", err)
    }
    if approvedInfo == nil || approvedInfo.ComputeUnitsBalance == nil || *approvedInfo.ComputeUnitsBalance != 1500.0 {
        t.Fatalf("expected AccountInfo balance in approval, got %+v", approvedInfo)
    }
    if res.Binding == nil || res.Binding.Status != "ready" || res.Binding.RemoteBase != ColabRemoteBase {
        t.Fatalf("unexpected colab binding: %+v", res.Binding)
    }
    if len(prov.models) != 2 || prov.models[0] != "H100" || prov.models[1] != "G4" {
        t.Fatalf("unexpected pool fallback sequence: %v", prov.models)
    }

    // Credentials redact proxy token unless explicitly requested and omit SSH connection.
    creds, err := app.Resources.CloudCredentials(context.Background(), CloudInstanceInput{ID: "colab-g4"})
    if err != nil || creds.Connection != nil || creds.Proxy == nil || creds.Proxy.URL != "https://runtime.prod.colab.dev" || creds.ProxyToken != nil {
        t.Fatalf("expected redacted proxy credentials without ssh connection: %+v err=%v", creds, err)
    }
    revealed, err := app.Resources.CloudCredentials(context.Background(), CloudInstanceInput{ID: "colab-g4", ShowPassword: true})
    if err != nil || revealed.ProxyToken == nil || *revealed.ProxyToken != "secret-proxy-tok" {
        t.Fatalf("expected revealed proxy token: %+v err=%v", revealed, err)
    }

    // SSH operations and ssh-config must explicitly guard/skip Colab targets.
    if fresh, err := store.Load(); err == nil {
        app.Machines.Settings = fresh
    }
    if err := app.Machines.SSH(context.Background(), new("colab-g4"), nil, Streams{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}, nil); err == nil {
        t.Fatalf("expected SSH on Colab target to fail")
    } else {
        var f *fault.Error
        if !errors.As(err, &f) || f.Code != "UNSUPPORTED_CAPABILITY" {
            t.Fatalf("expected UNSUPPORTED_CAPABILITY, got %v", err)
        }
    }
    sshCfg, err := app.Machines.SSHConfig(context.Background(), false)
    if err != nil || sshCfg.Targets != 0 || strings.Contains(sshCfg.Content, "Host colab-g4") {
        t.Fatalf("Colab target leaked into SSHConfig: %+v err=%v", sshCfg, err)
    }

    // KeepAlive with ReleaseOnExit requires approval and releases cleanly on cancel.
    ctx, cancel := context.WithCancel(context.Background())
    cloudSvc.Wait = func(context.Context, time.Duration) error {
        cancel()
        return context.Canceled
    }
    ka, err := app.Resources.CloudKeepAlive(ctx, CloudKeepAliveInput{
        ID: "colab-g4", Duration: 30 * time.Minute, ReleaseOnExit: true, Yes: true,
    }, nil)
    if !errors.Is(err, context.Canceled) || ka.Pings != 1 || !prov.released || ka.ReleaseReceipt == nil {
        t.Fatalf("unexpected keepalive result: %+v err=%v released=%v", ka, err, prov.released)
    }
}
