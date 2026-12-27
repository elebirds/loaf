package cli

import (
    "context"
    "encoding/json"
    "errors"
    "net/http"
    "net/http/httptest"
    "os"
    "slices"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/webhook"
)

type acquisitionPlanCloud struct {
    *uxCloud
    acquired cloud.Plan
}

func TestCloudAcquireInteractivePoolSkipsGPUModelPrompt(t *testing.T) {
    o, base := uxFixture(t)
    provider := &acquisitionPlanCloud{uxCloud: base}
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return provider, nil }
    o.Interactive = true
    // Region (any), image, don't save a profile, confirm allocation.
    o.In = strings.NewReader("\n1\nno\nyes\n")
    code, out, diagnostic := run(t, o, "--lang", "en", "-i", "cloud", "acquire", "gpu", "--pool", "RTX 4090<=2.60", "--gpu-count", "1", "--wait", "0s")
    if code != 0 || provider.creates != 1 || strings.Contains(diagnostic, "Select GPU models") {
        t.Fatal(code, out, diagnostic, provider.creates)
    }
    req := provider.acquired.Requirements
    if len(req.GPUModels) != 0 || len(req.Pool) != 1 || req.Pool[0].GPUModel != "RTX 4090" || req.Pool[0].MaxComputeHourlyPrice == nil || req.Pool[0].MaxComputeHourlyPrice.Amount != "2.60" {
        t.Fatal(req)
    }
}

func TestCloudRecentImagesKeepNewestDistinctReceipts(t *testing.T) {
    o, _ := uxFixture(t)
    settings, err := o.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    for i, id := range []string{"oldest", "third-newest", "second-newest", "newest", "newest", ""} {
        at := time.Unix(int64(i+1), 0).UTC()
        receipt, err := o.Cloud.Receipts.New(cloud.Receipt{
            Operation: "acquire", Account: "main", Settings: settings.Cloud.Accounts["main"],
            Plan:      cloud.Plan{Product: "standard", AutoDL: cloud.ImageOptions{Image: id}},
            CreatedAt: at, Deadline: at, Status: "not_created",
        })
        if err != nil {
            t.Fatal(err)
        }
        if err := o.Cloud.Receipts.Save(receipt); err != nil {
            t.Fatal(err)
        }
    }
    got := recentCloudImages(&client.Resources{Cloud: o.Cloud})
    if want := []string{"newest", "second-newest", "third-newest"}; !slices.Equal(got, want) {
        t.Fatalf("recent images = %v, want %v", got, want)
    }
}

func (p *acquisitionPlanCloud) Create(ctx context.Context, plan cloud.Plan, offer *cloud.Offer) (cloud.Ref, error) {
    plan.Requirements.GPUModels = slices.Clone(plan.Requirements.GPUModels)
    plan.Requirements.Pool = slices.Clone(plan.Requirements.Pool)
    plan.Requirements.Regions = slices.Clone(plan.Requirements.Regions)
    p.acquired = plan
    return p.uxCloud.Create(ctx, plan, offer)
}

func TestCloudAcquireCompleteInputsReviewWithoutRefillingOrChangingDefaults(t *testing.T) {
    o, base := uxFixture(t)
    provider := &acquisitionPlanCloud{uxCloud: base}
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return provider, nil }
    if code, out, diagnostic := run(t, o, "machine", "add", "original", "--ssh", "old-machine", "--json"); code != 0 {
        t.Fatal(code, out, diagnostic)
    }
    if code, out, diagnostic := run(t, o, "machine", "use", "original", "--json"); code != 0 {
        t.Fatal(code, out, diagnostic)
    }
    o.Interactive = true
    o.In = strings.NewReader("yes\n")
    code, out, diagnostic := run(t, o, "cloud", "acquire", "new-gpu", "-i", "--gpu-model=", "--region=", "--min-cpus=0", "--expand-data-disk=0", "--wait=0s", "--image=base-1", "--max-compute-hourly-price=3", "--progress=none")
    if code != 0 || provider.creates != 1 || strings.Contains(diagnostic, "How would you like") || strings.Contains(diagnostic, "Optional actions") {
        t.Fatal(code, out, diagnostic, provider.creates)
    }
    plan := provider.acquired
    if len(plan.Requirements.GPUModels) != 0 || len(plan.Requirements.Regions) != 0 || plan.Requirements.MinCPUs != 0 || plan.AutoDL.ExpandDataDiskGB != 0 || plan.WaitTimeout != "0s" {
        t.Fatal("review lost explicit empty/zero overrides", plan)
    }
    settings, err := o.Config.Load()
    if err != nil || len(settings.Resources) != 0 || settings.Targets["new-gpu"].Cloud == nil {
        t.Fatal(settings, err)
    }
    root, _, err := config.Discover(context.Background(), o.CWD)
    if err != nil {
        t.Fatal(err)
    }
    project, err := o.State.Existing(root)
    if err != nil || project.Target != "original" {
        t.Fatal("acquisition changed the project's selected machine", project, err)
    }
    if !strings.Contains(out, "loaf machine use new-gpu") {
        t.Fatal("completion omitted the explicit new-machine selection", out)
    }
}

func TestCloudAcquireNoAccountLogsInWithinTheSameNativeSession(t *testing.T) {
    o, logins := authFixture(t)
    for _, name := range []string{"demo", "ordinary"} {
        if err := o.Config.RemoveCloudAccount(context.Background(), name); err != nil {
            t.Fatal(err)
        }
    }
    provider := &uxCloud{}
    o.Cloud.Open = func(_ context.Context, name string, account cloud.Account, product string) (cloud.Provider, error) {
        if name != "main" || account.Credential.Identity.ID != "verified-sub" || product != "standard" {
            t.Fatal("acquisition did not consume the newly saved account", name, account, product)
        }
        return provider, nil
    }
    o.Interactive = true
    o.ReadPassword = func(context.Context) ([]byte, error) { return []byte(" raw password "), nil }
    o.In = strings.NewReader("main\nstudent@master\nyes\n")
    code, out, diagnostic := run(t, o, "cloud", "acquire", "gpu", "-i", "--image=base-1", "--max-compute-hourly-price=3", "--progress=none")
    if code != 0 || *logins != 1 || provider.creates != 1 || strings.Contains(diagnostic, "Accounts and profiles") {
        t.Fatal(code, out, diagnostic, *logins, provider.creates)
    }
    for _, secret := range []string{"raw password", "login-token-private", "device-private"} {
        if strings.Contains(out+diagnostic, secret) {
            t.Fatal("native login secret leaked", secret)
        }
    }
}

func TestCloudAcquireBindingFailureEndsWithOriginalRequest(t *testing.T) {
    o, provider := uxFixture(t)
    o.Interactive = true
    o.In = strings.NewReader("yes\n")
    o.Operations = &fakeOperations{err: errors.New("fixture connection refused")}
    code, out, diagnostic := run(t, o, "cloud", "acquire", "gpu", "-i", "--image=base-1", "--max-compute-hourly-price=3", "--ready-timeout=0s", "--progress=none")
    if code != 1 || provider.creates != 1 || !strings.Contains(out, "loaf cloud bind --request ") || strings.Contains(diagnostic, "Try connecting again") {
        t.Fatal(code, out, diagnostic, provider.creates)
    }
}

type uncertainAcquisitionCloud struct{ *uxCloud }

const orderMessage = "主机暂不可用 token=fixture\n\x1b[31m请稍后再试"

func (p *uncertainAcquisitionCloud) Create(context.Context, cloud.Plan, *cloud.Offer) (cloud.Ref, error) {
    p.creates++
    return cloud.Ref{}, &cloud.APIError{Code: "PROVIDER_REJECTED", RawCode: "OrderFailed", RawMessage: orderMessage, HTTPStatus: 200, Unconfirmed: true}
}

func TestCloudAcquireUnconfirmedEndsWithoutAnotherPurchase(t *testing.T) {
    o, base := uxFixture(t)
    provider := &uncertainAcquisitionCloud{uxCloud: base}
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return provider, nil }
    o.Interactive = true
    o.In = strings.NewReader("yes\n")
    code, out, diagnostic := run(t, o, "cloud", "acquire", "gpu", "-i", "--lang=en", "--image=base-1", "--max-compute-hourly-price=3", "--progress=none")
    if code != 3 || provider.creates != 1 || !strings.Contains(out, "loaf cloud requests c_") || strings.Contains(diagnostic, "Try connecting again") ||
        !strings.Contains(out, "Provider error · HTTP 200 · OrderFailed") || !strings.Contains(out, "token=fixture\\n\\x1b[31m") || strings.Contains(out, "\x1b[31m") ||
        !strings.Contains(out, "unrecognized") || !strings.Contains(out, "loaf cloud list --account main --product standard") {
        t.Fatal(code, out, diagnostic, provider.creates)
    }
}

func TestCloudAcquireBlockedByOlderRequestLinksDirectlyToIt(t *testing.T) {
    o, base := uxFixture(t)
    provider := &uncertainAcquisitionCloud{uxCloud: base}
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return provider, nil }
    acquire := func(target string, flags ...string) (int, string, string) {
        return run(t, o, append([]string{"cloud", "acquire", target, "--image=base-1", "--yes", "--progress=none"}, flags...)...)
    }
    code, out, diagnostic := acquire("original", "--json", "--lang=zh-Hans")
    var first envelope
    if code != 3 || diagnostic != "" || json.Unmarshal([]byte(out), &first) != nil ||
        first.Context == nil || first.Context.RequestID == "" || first.Error == nil || first.Error.Code != "CLOUD_UNCONFIRMED" ||
        first.Error.BlockingRequestID != "" || strings.Contains(out, "blocking_request_id") ||
        first.Error.ProviderCode != "OrderFailed" || first.Error.ProviderMessage != orderMessage || first.Error.HTTPStatus != 200 ||
        !strings.Contains(first.Error.Message, "无法识别") || len(first.NextActions) != 2 {
        t.Fatal(code, out, diagnostic)
    }
    list := first.NextActions[1]
    if list.Kind != "list_instances" || list.RequiresConfirmation ||
        !slices.Equal(list.Command, []string{"loaf", "cloud", "list", "--account", "main", "--product", "standard", "--limit", "1000"}) {
        t.Fatal(list)
    }
    id := first.Context.RequestID
    code, out, diagnostic = acquire("different", "--json")
    var blocked envelope
    if code != 3 || diagnostic != "" || json.Unmarshal([]byte(out), &blocked) != nil ||
        blocked.Error == nil || blocked.Error.Code != "CLOUD_UNCONFIRMED" || blocked.Error.BlockingRequestID != id ||
        len(blocked.NextActions) != 1 || provider.creates != 1 {
        t.Fatal(code, out, diagnostic, provider.creates)
    }
    action := blocked.NextActions[0]
    if action.Kind != "inspect_request" || action.RequiresConfirmation || !slices.Equal(action.Command, []string{"loaf", "cloud", "requests", id}) {
        t.Fatal(action)
    }
    code, out, diagnostic = acquire("different", "--lang=zh-Hans")
    if code != 3 || !strings.Contains(out+diagnostic, "loaf cloud requests "+id) || provider.creates != 1 {
        t.Fatal(code, out, diagnostic, provider.creates)
    }
    code, out, diagnostic = run(t, o, append(action.Command[1:], "--json")...)
    var saved struct{ Data cloud.Receipt }
    if code != 0 || diagnostic != "" || json.Unmarshal([]byte(out), &saved) != nil || saved.Data.Status != "uncertain" ||
        saved.Data.ProviderDiagnostic != first.Error.ProviderDiagnostic {
        t.Fatal("recovery action did not read the original request", code, out, diagnostic)
    }
    code, out, diagnostic = run(t, o, "cloud", "requests", id, "--lang=zh-Hans")
    if code != 0 || !strings.Contains(out, "平台错误 · HTTP 200 · OrderFailed") || !strings.Contains(out, "主机暂不可用") || provider.creates != 1 {
        t.Fatal(code, out, diagnostic, provider.creates)
    }
}

func TestCloudAcquireWebhookOverridesAndDisablesWithoutPrintingURL(t *testing.T) {
    type delivery struct {
        path string
        webhook.Payload
    }
    received := make(chan delivery, 4)
    server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        var payload webhook.Payload
        var raw json.RawMessage
        if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&raw) != nil || json.Unmarshal(raw, &payload) != nil {
            t.Error("expected POST with acquisition payload")
        }
        if strings.Contains(string(raw), "OrderFailed") || strings.Contains(string(raw), "token=fixture") {
            t.Error("webhook included local provider diagnostics")
        }
        received <- delivery{r.URL.Path, payload}
        w.WriteHeader(http.StatusNoContent)
    }))
    defer server.Close()
    o, provider := uxFixture(t)
    settings, err := os.ReadFile(o.Config.ConfigFile)
    if err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(o.Config.ConfigFile, append(settings, []byte("\n[notify]\nwebhook = '"+server.URL+"/inherited'\n")...), 0600); err != nil {
        t.Fatal(err)
    }
    url := server.URL + "/override?token=private-hook-fixture"
    acquire := func(target string, flags ...string) (int, string, string) {
        return run(t, o, append([]string{"cloud", "acquire", target, "--image=base-1", "--ready-timeout=0s", "--yes", "--json"}, flags...)...)
    }
    code, out, stderr := acquire("preview", "--dry-run", "--webhook", url)
    if code != 0 || stderr != "" || !strings.Contains(out, `"--webhook="`) || strings.Contains(out, "private-hook-fixture") ||
        provider.creates != 0 || len(received) != 0 {
        t.Fatal(code, out, stderr, provider.creates)
    }
    code, out, stderr = acquire("notified", "--webhook", url)
    if code != 0 || stderr != "" || strings.Contains(out, "private-hook-fixture") || provider.creates != 1 || len(received) != 1 {
        t.Fatal(code, out, stderr, provider.creates)
    }
    if got := <-received; got.path != "/override" || got.Event != "cloud.acquire.ready" || got.Target != "notified" {
        t.Fatal(got)
    }
    code, out, stderr = acquire("muted", "--webhook=")
    if code != 0 || stderr != "" || provider.creates != 2 || len(received) != 0 {
        t.Fatal(code, out, stderr, provider.creates)
    }
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
        return &uncertainAcquisitionCloud{provider}, nil
    }
    code, out, stderr = acquire("failed", "--webhook", url)
    if code != 3 || !strings.Contains(out, "OrderFailed") || len(received) != 1 {
        t.Fatal(code, out, stderr)
    }
    if got := <-received; got.Event != "cloud.acquire.failed" || got.Reason != "CLOUD_UNCONFIRMED" {
        t.Fatal(got)
    }
}

func TestCloudAcquireCompleteNonterminalInputsStayDirectWithInteractiveFlag(t *testing.T) {
    for _, flags := range [][]string{{"--yes"}, {"--dry-run"}} {
        o, provider := uxFixture(t)
        o.In = strings.NewReader("")
        args := append([]string{"cloud", "acquire", "gpu", "-i", "--image=base-1", "--max-compute-hourly-price=3", "--progress=none"}, flags...)
        code, out, diagnostic := run(t, o, args...)
        wanted := 1
        if flags[0] == "--dry-run" {
            wanted = 0
        }
        if code != 0 || provider.creates != wanted || strings.Contains(diagnostic, "> ") {
            t.Fatal(flags, code, out, diagnostic, provider.creates)
        }
    }
}

func TestCloudLifecycleMissingIdentityNeverOpensManagementMenus(t *testing.T) {
    for _, command := range []string{"info", "start", "stop", "bind"} {
        o, provider := uxFixture(t)
        o.Interactive = true
        o.In = strings.NewReader("")
        code, out, diagnostic := run(t, o, "cloud", command, "-i")
        if code != 2 || provider.gets != 0 || provider.creates != 0 || strings.Contains(diagnostic, "> ") {
            t.Fatal(command, code, out, diagnostic, provider)
        }
    }
}
