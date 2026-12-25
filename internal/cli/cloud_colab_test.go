package cli

import (
    "context"
    "encoding/json"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

type cliColabProvider struct {
    cloudProvider
    created  bool
    released bool
    pings    int
}

func (p *cliColabProvider) MinPollInterval() time.Duration     { return 30 * time.Second }
func (p *cliColabProvider) DefaultPollInterval() time.Duration { return 60 * time.Second }
func (p *cliColabProvider) MaxPollBackoff() time.Duration      { return 10 * time.Minute }
func (p *cliColabProvider) Catalog(_ context.Context, in cloud.CatalogInput) (cloud.CatalogPage, error) {
    if in.Category != "gpu" {
        return cloud.CatalogPage{}, &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
    }
    return cloud.CatalogPage{
        Account: "ultra", Product: "api", Category: "gpu", Complete: true, Examined: 2,
        Items: []cloud.CatalogItem{{ID: "H100", Name: "H100", Kind: "gpu"}, {ID: "G4", Name: "G4", Kind: "gpu"}},
    }, nil
}
func (p *cliColabProvider) AccountInfo(context.Context) (cloud.AccountInfo, error) {
    bal := 1200.0
    return cloud.AccountInfo{Provider: "colab", SubscriptionTier: "pro_plus", ComputeUnitsBalance: &bal}, nil
}
func (p *cliColabProvider) CreateDirect(context.Context, cloud.Plan, string, func(string) error) (cloud.Ref, error) {
    p.created = true
    return cloud.Ref{Provider: "colab", Product: "api", Account: "ultra", ID: "rt-cli-1"}, nil
}
func (p *cliColabProvider) Get(_ context.Context, ref cloud.Ref) (cloud.Instance, error) {
    if !p.created || p.released {
        return cloud.Instance{}, &cloud.APIError{Code: "INSTANCE_NOT_FOUND"}
    }
    now := time.Now().UTC()
    return cloud.Instance{
        Ref: ref, Name: ref.ID, Status: "running", NativeStatus: "RUNNING",
        GPUModel: "H100", GPUCount: 1, AcceleratorVariant: "gpu", MachineShape: "highmem",
        ProxyURL:   "https://rt.prod.colab.dev",
        Kernels:    &cloud.KernelSummary{Count: 1, BusyCount: 1, Connections: 1, LastActivity: &now},
        ObservedAt: now,
    }, nil
}
func (p *cliColabProvider) Proxy(context.Context, cloud.Ref) (cloud.ProxyConnection, error) {
    exp := time.Now().Add(time.Hour).UTC()
    return cloud.ProxyConnection{URL: "https://rt.prod.colab.dev", Token: "tok-secret-xyz", ExpiresAt: &exp}, nil
}
func (p *cliColabProvider) KeepAlive(context.Context, cloud.Ref) (cloud.KeepAliveResult, error) {
    p.pings++
    return cloud.KeepAliveResult{TunnelPinged: true, TokenRefreshed: true, ObservedAt: time.Now().UTC()}, nil
}
func (p *cliColabProvider) Release(context.Context, cloud.Ref) error {
    p.released = true
    return nil
}

func TestCLIColabDualBackendAccountAcquireCredentialsAndKeepAlive(t *testing.T) {
    o := fixture(t)
    cp := &cliColabProvider{}
    svc := testCloudService(o.Config, func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return cp, nil })
    svc.Wait = func(ctx context.Context, _ time.Duration) error { return context.DeadlineExceeded }
    o.Cloud = svc

    // 1. Add Colab ADC account targeting v1beta API.
    code, out, stderr := run(t, o, "cloud", "account", "add", "ultra", "--provider", "colab", "--auth", "adc", "--quota-project", "my-colab-proj", "--default", "--json")
    if code != 0 || stderr != "" {
        t.Fatalf("account add failed: code=%d out=%s err=%s", code, out, stderr)
    }

    // 2. Reject sub-30s poll interval on Colab.
    code, out, _ = run(t, o, "cloud", "acquire", "gpu", "--gpu-model", "H100", "--poll-interval", "2s", "--dry-run", "--json")
    if code == 0 {
        t.Fatalf("expected 2s poll interval on Colab to be rejected: %s", out)
    }

    // 3. Dry-run preview with --pool, --colab-high-mem, --min-ccu-balance.
    code, out, stderr = run(t, o, "cloud", "acquire", "gpu", "--pool", "H100,G4", "--colab-high-mem", "--min-ccu-balance", "100", "--dry-run", "--json")
    if code != 0 || stderr != "" || !strings.Contains(out, `"poll_interval":"60s"`) || !strings.Contains(out, `"high_mem":true`) {
        t.Fatalf("dry-run preview failed: code=%d out=%s err=%s", code, out, stderr)
    }

    // 4. Acquire & bind without SSH.
    code, out, stderr = run(t, o, "cloud", "acquire", "gpu", "--pool", "H100,G4", "--colab-high-mem", "-y", "--json")
    if code != 0 || stderr != "" || !strings.Contains(out, `"rt-cli-1"`) || !strings.Contains(out, `"inspect_credentials"`) {
        t.Fatalf("acquire failed: code=%d out=%s err=%s", code, out, stderr)
    }

    // 5. Credentials redact token by default and reveal with --show-token.
    code, out, _ = run(t, o, "cloud", "credentials", "gpu", "--json")
    if code != 0 || strings.Contains(out, "tok-secret-xyz") || !strings.Contains(out, "https://rt.prod.colab.dev") {
        t.Fatalf("credentials redaction failed: code=%d out=%s", code, out)
    }
    code, out, _ = run(t, o, "cloud", "credentials", "gpu", "--show-token", "--json")
    if code != 0 || !strings.Contains(out, "tok-secret-xyz") {
        t.Fatalf("credentials reveal failed: code=%d out=%s", code, out)
    }

    // 6. KeepAlive runs once and exits on timer expiry.
    code, out, _ = run(t, o, "cloud", "keepalive", "gpu", "--for", "10m", "--json")
    var env struct {
        OK   bool                   `json:"ok"`
        Data cloud.KeepAliveSummary `json:"data"`
    }
    if code != 0 || json.Unmarshal([]byte(out), &env) != nil || !env.OK || env.Data.Pings != 1 || env.Data.Reason != "expired" {
        t.Fatalf("keepalive failed: code=%d out=%s", code, out)
    }

    // 7. Release destroys runtime.
    code, out, _ = run(t, o, "cloud", "release", "gpu", "-y", "--json")
    if code != 0 || !cp.released {
        t.Fatalf("release failed: code=%d out=%s released=%v", code, out, cp.released)
    }
}
