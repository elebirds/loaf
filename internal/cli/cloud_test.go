package cli

import (
    "context"
    "encoding/json"
    "errors"
    "os"
    "path/filepath"
    "reflect"
    "slices"
    "strings"
    "syscall"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/state/local"
)

type cloudProvider struct {
    creates, gets int
    observed      cloud.Ref
    createError   error
    getError      error
}

func (p *cloudProvider) List(context.Context, int) (cloud.Page, error) {
    return cloud.Page{Instances: []cloud.Instance{}, Complete: true}, nil
}
func (p *cloudProvider) Get(_ context.Context, ref cloud.Ref) (cloud.Instance, error) {
    p.gets++
    p.observed = ref
    return cloud.Instance{Ref: ref, Status: "running"}, p.getError
}
func (p *cloudProvider) Connection(_ context.Context, ref cloud.Ref) (cloud.Connection, error) {
    p.observed = ref
    return cloud.Connection{Host: "gpu.example.com", Port: 2200, User: "root", Password: "fixture-ssh-secret"}, nil
}
func (p *cloudProvider) Create(context.Context, cloud.Plan, *cloud.Offer) (cloud.Ref, error) {
    p.creates++
    return cloud.Ref{Provider: "autodl", Product: "pro", Account: "demo", ID: "pro-created"}, p.createError
}
func (*cloudProvider) Start(context.Context, cloud.Ref) error { return nil }
func (*cloudProvider) Stop(context.Context, cloud.Ref) error  { return nil }

type cloudStock struct{ *cloudProvider }

func (*cloudStock) Search(context.Context, cloud.Plan, int, int) (cloud.InventoryPage, error) {
    return cloud.InventoryPage{Offers: []cloud.Offer{}, Complete: true, ObservedAt: time.Now().UTC()}, nil
}

func cloudFixture(t *testing.T) (testOptions, *cloudProvider) {
    t.Helper()
    o := fixture(t)
    p := &cloudProvider{}
    o.Cloud = testCloudService(o.Config, func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return p, nil })
    o.Operations = &fakeOperations{}
    for _, args := range [][]string{{"cloud", "account", "add", "demo", "--product", "pro", "--auth", "developer", "--token-env", "TEST_TOKEN", "--default", "--json"}, {"cloud", "account", "add", "ordinary", "--product", "standard", "--token-env", "TEST_WEB_TOKEN", "--json"}} {
        code, out, err := run(t, o, args...)
        if code != 0 || err != "" {
            t.Fatal(code, out, err)
        }
    }
    return o, p
}

func TestCloudJSONConsentAndRedaction(t *testing.T) {
    o, p := cloudFixture(t)
    o.Interactive = true
    o.In = strings.NewReader("yes\n")
    args := []string{"cloud", "acquire", "gpu", "--image", "image-fixture", "--gpu-spec", "spec", "--cuda-from", "118", "--allow-unquoted", "--json"}
    code, out, diagnostic := run(t, o, args...)
    if code != 2 || diagnostic != "" || p.creates != 0 || !strings.Contains(out, "BAD_CONFIG") {
        t.Fatal(code, out, diagnostic, p.creates)
    }
    code, out, diagnostic = run(t, o, "cloud", "credentials", "pro-existing", "--json")
    if code != 0 || diagnostic != "" || strings.Contains(out, "fixture-ssh-secret") {
        t.Fatal(code, out, diagnostic)
    }
    code, out, _ = run(t, o, "cloud", "credentials", "pro-existing", "--json", "--show-password")
    if code != 0 || !strings.Contains(out, "fixture-ssh-secret") {
        t.Fatal(code, out)
    }
}

func TestCloudAcquireProDeveloperContinuousRejectsUnverifiablePriceNotCatalog(t *testing.T) {
    o, p := cloudFixture(t)
    code, out, diagnostic := run(t, o, "cloud", "acquire", "gpu", "--image", "image-fixture", "--gpu-spec", "spec",
        "--cuda-from", "118", "--max-compute-hourly-price", "2.50", "--wait", "forever", "--allow-unquoted", "--yes", "--json")
    if code != 1 || diagnostic != "" || !strings.Contains(out, `"code":"PRICE_UNVERIFIABLE"`) || p.creates != 0 {
        t.Fatal(code, out, diagnostic, p.creates)
    }
}

func TestCloudAcquireBindsOneResourceAndUsesFrozenIdentity(t *testing.T) {
    o, p := cloudFixture(t)
    args := []string{"cloud", "acquire", "gpu", "--image", "image-fixture", "--gpu-spec", "spec", "--cuda-from", "118", "--allow-unquoted", "--ready-timeout", "0s", "--yes", "--json"}
    code, out, diagnostic := run(t, o, args...)
    if code != 0 || diagnostic != "" || p.creates != 1 || !strings.Contains(out, `"status":"ready"`) {
        t.Fatal(code, out, diagnostic)
    }
    var e struct{ Data client.CloudBinding }
    if err := json.Unmarshal([]byte(out), &e); err != nil {
        t.Fatal(err)
    }
    cfg, err := o.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    target := cfg.Targets["gpu"]
    if target.Cloud == nil || target.Destination != "" || target.Cloud.Ref.ID != "pro-created" || target.Cloud.Settings.Credential.Env != "TEST_TOKEN" {
        t.Fatal(target)
    }
    // A second invocation may not rent another instance for an existing alias.
    code, _, _ = run(t, o, args...)
    if code != 2 || p.creates != 1 {
        t.Fatal(code, p.creates)
    }
    // Changing/removing an account alias cannot redirect the bound instance.
    code, out, _ = run(t, o, "cloud", "account", "add", "demo", "--product", "standard", "--token-env", "OTHER_TOKEN", "--replace", "--json")
    if code != 0 {
        t.Fatal(out)
    }
    code, out, _ = run(t, o, "cloud", "info", "gpu", "--json")
    if code != 0 || p.observed.Product != "pro" || p.observed.ID != "pro-created" {
        t.Fatal(out, p.observed)
    }
    data, _ := os.ReadFile(o.Config.ConfigFile)
    if strings.Contains(string(data), "fixture-ssh-secret") || strings.Contains(string(data), "password") {
        t.Fatal("persisted password")
    }
    if e.Data.Request == nil {
        t.Fatal(out)
    }
}

func TestCloudInfoProviderCodeDoesNotClassifyTransport(t *testing.T) {
    o, p := cloudFixture(t)
    p.getError = &cloud.APIError{Code: "PROVIDER_REJECTED", RawCode: "TRANSPORT", RawMessage: "message from provider", HTTPStatus: 200}
    code, out, diagnostic := run(t, o, "cloud", "info", "pro-existing", "--json")
    var result envelope
    if code != 1 || diagnostic != "" || json.Unmarshal([]byte(out), &result) != nil || result.Error == nil ||
        result.Error.Code != "CLOUD_FAILED" || result.Error.FailureKind != "cloud_api" || result.Error.ProviderCode != "TRANSPORT" {
        t.Fatal(code, out, diagnostic)
    }
    code, out, diagnostic = run(t, o, "cloud", "info", "pro-existing")
    if code != 1 || !strings.Contains(diagnostic, "message from provider") {
        t.Fatal(code, out, diagnostic)
    }
}

func TestCloudUnknownAcquisitionReturnsReceiptAndExitThree(t *testing.T) {
    o, p := cloudFixture(t)
    p.createError = &cloud.APIError{Code: "TRANSPORT", Unconfirmed: true}
    code, out, diagnostic := run(t, o, "cloud", "acquire", "gpu", "--image", "image-fixture", "--gpu-spec", "spec", "--cuda-from", "118", "--allow-unquoted", "--yes", "--json")
    if code != 3 || diagnostic != "" || !strings.Contains(out, "CLOUD_UNCONFIRMED") || p.creates != 1 ||
        !strings.Contains(out, `"provider_code":"TRANSPORT"`) || strings.Contains(out, "unrecognized") {
        t.Fatal(code, out, diagnostic)
    }
    var e struct{ Data cloud.Receipt }
    if json.Unmarshal([]byte(out), &e) != nil || e.Data.ID == "" {
        t.Fatal(out)
    }
    code, out, _ = run(t, o, "cloud", "reconcile", e.Data.ID, "--instance", "pro-created", "--json")
    if code != 0 || p.creates != 1 || !strings.Contains(out, `"status":"created"`) {
        t.Fatal(code, out)
    }
    code, out, _ = run(t, o, "cloud", "bind", "gpu", "--request", e.Data.ID, "--ready-timeout", "0s", "--json")
    if code != 0 || p.creates != 1 {
        t.Fatal(code, out)
    }
}

type fullReceiptStore struct {
    *local.Store
    failAt string
}

func (s *fullReceiptStore) SaveCloudRequest(ctx context.Context, id, created string, data []byte) error {
    var r cloud.Receipt
    if err := json.Unmarshal(data, &r); err != nil {
        return err
    }
    if r.Status == s.failAt {
        return syscall.ENOSPC
    }
    return s.Store.SaveCloudRequest(ctx, id, created, data)
}

func TestCloudInstanceIntentFailureDoesNotAdvertiseRequest(t *testing.T) {
    o, p, _ := timedCloud(t)
    defer o.State.Close()
    o.Cloud.Receipts.Store = &fullReceiptStore{o.State, "intent"}
    for _, args := range [][]string{{}, {"--after", "2h"}} {
        code, out, stderr := run(t, o, append([]string{"cloud", "stop", "gpu", "-y", "--json"}, args...)...)
        result := decodeTestEnvelope(t, out)
        if code != 1 || stderr != "" || result.Error == nil || result.Error.Reason != "local_state_full" ||
            result.Context == nil || result.Context.RequestID != "" || p.stops+p.schedules != 0 {
            t.Fatal(code, out, stderr, p.stops, p.schedules)
        }
    }
}

func TestCloudAcquireRecoveryUsesSavedReceipt(t *testing.T) {
    for _, status := range []string{"not_created", "intent", "created"} {
        t.Run(status, func(t *testing.T) {
            o, p := cloudFixture(t)
            defer o.State.Close()
            store := &fullReceiptStore{o.State, status}
            o.Cloud.Receipts.Store = store
            args := []string{"cloud", "acquire", "gpu", "--image", "image-fixture", "--gpu-spec", "spec", "--cuda-from", "118", "--allow-unquoted", "--yes", "--json"}
            code, out, stderr := run(t, o, args...)
            result := decodeTestEnvelope(t, out)
            if stderr != "" || result.Error == nil || result.Error.Reason != "local_state_full" || result.Context == nil {
                t.Fatal(code, out, stderr)
            }
            id := result.Context.RequestID
            if status != "created" {
                if code != 1 || p.creates != 0 || result.Context.Stage != "not_created" {
                    t.Fatal(code, out, p.creates)
                }
                if status == "not_created" {
                    if id != "" || len(result.NextActions) != 0 {
                        t.Fatal("advertised an unsaved receipt", out)
                    }
                } else if saved, err := o.Cloud.Receipts.Load(id); err != nil || saved.Attempts != 0 || saved.Status != "not_created" {
                    t.Fatal(saved, err)
                }
                return
            }
            if code != 3 || result.Error.Code != "CLOUD_UNCONFIRMED" || result.Error.Stage != "save_acquisition" || id == "" || result.Context.InstanceID != "pro-created" || p.creates != 1 {
                t.Fatal(code, out, p.creates)
            }
            if blocked, _, _ := run(t, o, args...); blocked != 3 || p.creates != 1 {
                t.Fatal("pending acquisition did not block duplicate", blocked, p.creates)
            }
            reconcile := []string{"loaf", "cloud", "reconcile", id, "--instance", "pro-created"}
            bind := []string{"loaf", "cloud", "bind", "--request", id}
            // If the disk is still full, reconciliation must not suggest binding yet.
            for i, want := range [][]string{reconcile, reconcile, bind} {
                if len(result.NextActions) != 1 || result.NextActions[0].RequiresConfirmation || !slices.Equal(result.NextActions[0].Command, want) {
                    t.Fatal(result.NextActions, want)
                }
                code, out, stderr = run(t, o, append(result.NextActions[0].Command[1:], "--json")...)
                if (i == 0 && code != 3) || (i > 0 && code != 0) || stderr != "" || p.creates != 1 {
                    t.Fatal(code, out, stderr, p.creates)
                }
                store.failAt = ""
                result = decodeTestEnvelope(t, out)
            }
            if saved, err := o.Cloud.Receipts.Load(id); err != nil || saved.Status != "ready" || saved.Instance == nil || saved.Instance.ID != "pro-created" {
                t.Fatal(saved, err)
            }
        })
    }
}

func TestCloudProfileAndDirectFlagsMergeWithoutPersistingSecrets(t *testing.T) {
    o, p := cloudFixture(t)
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte(`[resources.train]
gpu_count = 2
min_memory_gib = 64
gpu_models = ['one', 'two']
regions = ['west']
max_compute_hourly_price = '2.5'
wait_timeout = 'forever'
[resources.train.autodl]
image = 'fixture-image'
`), 0600); err != nil {
        t.Fatal(err)
    }
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
        return &cloudStock{p}, nil
    }
    o.Cloud.Wait = func(context.Context, time.Duration) error {
        t.Fatal("search inherited a purchase wait")
        return nil
    }
    code, out, diagnostic := run(t, o, "cloud", "search", "--account", "ordinary", "--profile", "train", "--gpu-count", "1", "--gpu-model", "other", "--min-memory", "0GiB", "--json")
    if code != 0 || diagnostic != "" {
        t.Fatal(code, out, diagnostic)
    }
    var e struct{ Data cloud.SearchResult }
    if err := json.Unmarshal([]byte(out), &e); err != nil {
        t.Fatal(err)
    }
    r := e.Data.Plan.Requirements
    if r.GPUCount != 1 || r.MinMemoryGiB != 0 || e.Data.Plan.WaitTimeout != "0s" || !reflect.DeepEqual(r.GPUModels, []string{"other"}) || !reflect.DeepEqual(r.Regions, []string{"west"}) {
        t.Fatal(e)
    }
    if _, err := os.Stat(o.State.Path); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("read-only search created project state", err)
    }
}

func TestCloudSearchWatchJSONHasChangeAndEndWithoutMutation(t *testing.T) {
    o, p := cloudFixture(t)
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
        return &cloudStock{p}, nil
    }
    o.Cloud.Wait = func(context.Context, time.Duration) error { return context.DeadlineExceeded }
    code, out, diagnostic := run(t, o, "cloud", "search", "--watch", "1m", "--json")
    if code != 0 || diagnostic != "" || p.creates != 0 {
        t.Fatal(code, out, diagnostic)
    }
    rows := strings.Split(strings.TrimSpace(out), "\n")
    if len(rows) != 2 || !strings.Contains(rows[0], `"type":"change"`) || !strings.Contains(rows[1], `"type":"end"`) {
        t.Fatal(out)
    }
    for _, row := range rows {
        var e envelope
        if err := json.Unmarshal([]byte(row), &e); err != nil || e.SchemaVersion != 1 {
            t.Fatal(row, err)
        }
    }
}

func TestCloudSearchRequiresExplicitReadOnlyWatch(t *testing.T) {
    o, _ := uxFixture(t)
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
        t.Fatal("invalid options opened a provider")
        return nil, nil
    }
    for _, args := range [][]string{
        {"watch", "--wait=1m"}, {"search", "--wait=1m"}, {"search", "--watch=0s"},
        {"search", "--watch=25h"}, {"search", "--poll-interval=2s"}, {"search", "--watch=1m", "-y"},
        {"search", "--colab-high-mem"}, {"search", "--min-ccu-balance=1"}, {"search", "--colab-variant=gpu"},
        {"search", "--cuda-from=120"}, {"search", "--gpu-spec=spec"}, {"search", "--currency=CNY"},
        {"acquire", "gpu", "--image=example", "--currency=CNY", "--dry-run"},
    } {
        code, out, stderr := run(t, o, append([]string{"--json", "cloud"}, args...)...)
        if code != 2 || stderr != "" || !strings.Contains(out, `"code":"BAD_CONFIG"`) {
            t.Fatal(args, code, out, stderr)
        }
    }
    code, out, stderr := run(t, o, "cloud", "search", "--account=missing", "--watch=10m", "--json")
    if code != 2 || stderr != "" || !json.Valid([]byte(out)) || !strings.Contains(out, `"type":"error"`) {
        t.Fatal(code, out, stderr)
    }
}

func TestCloudHelpBothLanguagesAndFlagErrors(t *testing.T) {
    for _, lang := range []string{"en", "zh-Hans"} {
        for _, args := range [][]string{{"cloud", "--help"}, {"cloud", "acquire", "--help"}, {"help", "cloud", "account", "add"}, {"cloud", "account", "add", "--help"}, {"cloud", "search", "--help"}, {"cloud", "bind", "--help"}} {
            o, _ := cloudFixture(t)
            code, out, err := run(t, o, append([]string{"--lang", lang}, args...)...)
            if code != 0 || out == "" || err != "" {
                t.Fatal(args, code, out, err)
            }
        }
        o, p := cloudFixture(t)
        for _, args := range [][]string{{"cloud", "acquire", "gpu", "--gpu-count", "0", "--yes"}, {"cloud", "search", "--min-gpu-memory", "24GB"}, {"cloud", "search", "--watch", "1m", "--poll-interval", "500ms"}, {"cloud", "list", "--target", "demo"}} {
            code, out, _ := run(t, o, append([]string{"--lang", lang, "--json"}, args...)...)
            if code != 2 || p.creates != 0 {
                t.Fatal(code, out, args)
            }
        }
    }
    o, _ := cloudFixture(t)
    code, out, _ := run(t, o, "cloud", "account", "add", "bad", "--product", "pro", "--auth", "developer", "--token-env", "--json")
    if code != 2 || strings.HasPrefix(out, "{") {
        t.Fatal("flag value changed global JSON mode", code, out)
    }
}

func TestProjectDefaultsOverrideUserNamedProfile(t *testing.T) {
    o, p := cloudFixture(t)
    file, err := os.OpenFile(o.Config.ConfigFile, os.O_APPEND|os.O_WRONLY, 0600)
    if err != nil {
        t.Fatal(err)
    }
    _, err = file.WriteString("\n[resources.train]\nmin_memory_gib = 64\n")
    if closeErr := file.Close(); err == nil {
        err = closeErr
    }
    if err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("[resources.default]\nmin_memory_gib = 32\n"), 0600); err != nil {
        t.Fatal(err)
    }
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
        return &cloudStock{p}, nil
    }
    code, out, diagnostic := run(t, o, "cloud", "search", "--profile", "train", "--json")
    var e struct{ Data cloud.SearchResult }
    if code != 0 || diagnostic != "" || json.Unmarshal([]byte(out), &e) != nil || e.Data.Plan.Requirements.MinMemoryGiB != 32 {
        t.Fatal(code, out, diagnostic)
    }
}

func TestCloudProductSelectionDoesNotReinterpretCredentials(t *testing.T) {
    o, p := cloudFixture(t)
    initial, err := o.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    selected, mode, opened := "", "", 0
    o.Cloud.Open = func(_ context.Context, _ string, a cloud.Account, product string) (cloud.Provider, error) {
        selected, mode = product, a.Credential.Mode
        opened++
        return &cloudStock{p}, nil
    }
    if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("[resources.train]\nproduct = 'standard'\n"), 0600); err != nil {
        t.Fatal(err)
    }
    for _, tc := range []struct {
        args          []string
        product, auth string
    }{
        {[]string{"cloud", "search"}, "pro", "developer"},
        {[]string{"cloud", "search", "--profile", "train"}, "standard", "developer"},
        {[]string{"cloud", "search", "--profile", "train", "--product", "pro"}, "pro", "developer"},
        {[]string{"cloud", "list", "--account", "ordinary", "--product", "pro"}, "pro", "session"},
    } {
        code, out, diagnostic := run(t, o, append(tc.args, "--json")...)
        if code != 0 || diagnostic != "" || selected != tc.product || mode != tc.auth {
            t.Fatal(tc, code, out, diagnostic, selected, mode)
        }
    }
    before := opened
    for _, product := range []string{"", "automatic", "elastic"} {
        code, out, _ := run(t, o, "cloud", "list", "--product", product, "--json")
        if code != 2 || opened != before {
            t.Fatal("invalid explicit product reached provider", code, out, opened)
        }
    }
    current, err := o.Config.Load()
    if err != nil || !reflect.DeepEqual(initial.Cloud.Accounts, current.Cloud.Accounts) {
        t.Fatal("operation product changed saved account preferences", current, err)
    }
}

func TestBoundProductWinsOverAccountDefaultAndRejectsRedirection(t *testing.T) {
    o, p := cloudFixture(t)
    cfg, err := o.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    a := cfg.Cloud.Accounts["demo"]
    a.DefaultProduct = "standard"
    b := cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "pro", Account: "demo", ID: "pro-saved"}, Settings: a}
    if err := o.Config.Add(context.Background(), "gpu", config.Target{Cloud: &b, RemoteBase: "~/projects"}, false); err != nil {
        t.Fatal(err)
    }
    selected := ""
    o.Cloud.Open = func(_ context.Context, _ string, _ cloud.Account, product string) (cloud.Provider, error) {
        selected = product
        return p, nil
    }
    code, out, diagnostic := run(t, o, "cloud", "info", "gpu", "--json")
    if code != 0 || diagnostic != "" || selected != "pro" || p.observed != b.Ref {
        t.Fatal(code, out, diagnostic, selected, p.observed)
    }
    before := p.gets
    for _, operation := range []string{"info", "credentials", "start", "stop"} {
        code, out, _ := run(t, o, "cloud", operation, "gpu", "--product", "standard", "--json")
        if code != 2 || p.gets != before {
            t.Fatal("explicit product redirected a bound resource", operation, code, out)
        }
    }
}

func testCloudService(store *config.Store, open cloud.OpenProvider) *cloud.Service {
    return &cloud.Service{Open: open, Receipts: cloud.Receipts{Dir: filepath.Dir(local.New(store.StateDir).Path)}}
}
