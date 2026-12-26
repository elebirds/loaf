package cli

import (
    "context"
    "encoding/json"
    "os"
    "path/filepath"
    "slices"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/i18n"
)

type uxCloud struct {
    cloudProvider
    searches   int
    emptyPolls int
    picked     string
}

func (p *uxCloud) Catalog(_ context.Context, in cloud.CatalogInput) (cloud.CatalogPage, error) {
    page := cloud.CatalogPage{Category: in.Category, Items: []cloud.CatalogItem{}, Complete: true}
    switch in.Category {
    case "gpu":
        page.Items = []cloud.CatalogItem{{ID: "RTX 4090", Name: "RTX 4090", Vendor: "nvidia"}}
    case "region":
        page.Items = []cloud.CatalogItem{{ID: "west", Name: "West"}}
    case "image":
        page.Items = []cloud.CatalogItem{{ID: "base-1", Name: "PyTorch / 2.6 / Python 3.12 / CUDA 12.6", Kind: "base", Vendor: "nvidia", Architecture: "x86", CUDA: "12.6"}}
    }
    return page, nil
}
func (p *uxCloud) Search(_ context.Context, _ cloud.Plan, _, _ int) (cloud.InventoryPage, error) {
    p.searches++
    if p.searches <= p.emptyPolls {
        return cloud.InventoryPage{Offers: []cloud.Offer{}, Complete: true}, nil
    }
    yes := true
    cpu, mem := 16, 64
    return cloud.InventoryPage{Offers: []cloud.Offer{
        {ID: "cheap", Model: "RTX 4090", GPUCount: 1, Vendor: "nvidia", Architecture: "x86", HighestCUDA: "12.8", Available: &yes, CPUs: &cpu, MemoryGiB: &mem, ComputeHourlyPrice: &cloud.Money{Amount: "1.00", Currency: "CNY"}},
        {ID: "wanted", Model: "RTX 4090", GPUCount: 1, Vendor: "nvidia", Architecture: "x86", HighestCUDA: "12.8", Available: &yes, CPUs: &cpu, MemoryGiB: &mem, ComputeHourlyPrice: &cloud.Money{Amount: "2.00", Currency: "CNY"}},
    }, Complete: true, Examined: 2, ObservedAt: time.Now().UTC()}, nil
}
func (p *uxCloud) Create(_ context.Context, _ cloud.Plan, o *cloud.Offer) (cloud.Ref, error) {
    p.creates++
    p.picked = o.ID
    return cloud.Ref{Provider: "autodl", Account: "main", Product: "standard", ID: "only-instance"}, nil
}

func uxFixture(t *testing.T) (testOptions, *uxCloud) {
    t.Helper()
    o := fixture(t)
    p := &uxCloud{}
    o.Cloud = testCloudService(o.Config, func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return p, nil })
    o.Operations = &fakeOperations{}
    code, out, err := run(t, o, "cloud", "account", "add", "main", "--token-env", "FIXTURE_TOKEN", "--default", "--json")
    if code != 0 {
        t.Fatal(out, err)
    }
    return o, p
}

func TestCloudHelpUsesSameGroupedTextInJSON(t *testing.T) {
    o := fixture(t)
    for _, lang := range []string{"en", "zh-Hans"} {
        l, _ := i18n.New(lang, nil)
        code, out, stderr := run(t, o, "--lang", lang, "cloud", "--help")
        commonHeading, advancedHeading := l.Text("group_cloud_lifecycle"), l.Text("group_cloud_advanced")
        common := strings.Index(out, "\n"+commonHeading+"\n")
        advanced := strings.Index(out, "\n"+advancedHeading+"\n")
        if code != 0 || stderr != "" || common < 0 || advanced <= common {
            t.Fatal(lang, code, out, stderr)
        }
        for _, group := range []struct {
            heading string
            want    []string
        }{
            {commonHeading, []string{"login", "list", "info", "start", "restart", "stop", "resize", "release", "keepalive", "search", "acquire", "bind"}},
            {advancedHeading, []string{"catalog", "profile", "logout", "credentials", "requests", "reconcile", "account"}},
        } {
            _, afterHeading, _ := strings.Cut(out, "\n"+group.heading+"\n")
            rows, _, _ := strings.Cut(afterHeading, "\n\n")
            got := []string{}
            for line := range strings.SplitSeq(rows, "\n") {
                name, _, _ := strings.Cut(strings.TrimSpace(line), " ")
                got = append(got, name)
            }
            if !slices.Equal(got, group.want) {
                t.Fatalf("%s %s: got %v, want %v", lang, group.heading, got, group.want)
            }
        }
        human := out
        code, out, stderr = run(t, o, "--lang", lang, "help", "cloud", "--json")
        var result struct{ Data helpResult }
        if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &result) != nil || result.Data.Description == "" || !strings.HasPrefix(human, result.Data.Description) || strings.Contains(out, `"help":`) {
            t.Fatal(lang, code, out, stderr)
        }
        names := []string{}
        for _, child := range result.Data.Commands {
            names = append(names, child.Name)
        }
        if !slices.Equal(names, []string{"catalog", "profile", "login", "logout", "list", "info", "credentials", "start", "restart", "stop", "resize", "release",
            "keepalive", "search", "acquire", "bind", "requests", "reconcile", "account"}) {
            t.Fatal("JSON command order changed", names)
        }
    }
}

func TestCloudUXPreviewIsOfflineAndReportsSourcesAndMissingFields(t *testing.T) {
    o, _ := uxFixture(t)
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
        t.Fatal("offline preview opened credentials/provider")
        return nil, nil
    }
    code, out, stderr := run(t, o, "cloud", "acquire", "gpu", "--image", "base-1", "--dry-run", "--json")
    if code != 0 || stderr != "" || !strings.Contains(out, `"builtin"`) || !strings.Contains(out, `"pending_checks"`) || !strings.Contains(out, `"auth_mode":"session"`) {
        t.Fatal(code, out, stderr)
    }
    if _, err := os.Stat(o.State.Path); !os.IsNotExist(err) {
        t.Fatal("preview wrote state", err)
    }
    code, out, stderr = run(t, o, "cloud", "acquire", "gpu", "--json")
    if code != 2 || stderr != "" || !strings.Contains(out, `"argument":"--image"`) || !strings.Contains(out, `"choose_image"`) || !strings.Contains(out, `"issues"`) {
        t.Fatal(code, out, stderr)
    }
}

func TestCloudUXPinnedAgentAndRequestOnlyRecovery(t *testing.T) {
    o, p := uxFixture(t)
    if err := o.Config.SaveCloudProfile(t.Context(), "default", cloud.Profile{WaitTimeout: new("forever")}, false); err != nil {
        t.Fatal(err)
    }
    code, out, stderr := run(t, o, "cloud", "acquire", "gpu", "--offer", "wanted", "--image", "base-1", "--max-compute-hourly-price", "2.50", "--yes", "--json")
    var result struct {
        Context cloudContext
        Data    client.CloudBinding
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &result) != nil || p.picked != "wanted" || p.creates != 1 || result.Data.Request == nil || result.Data.Request.Plan.WaitTimeout != "0s" || result.Context.Mode != "select" || result.Context.RequestID == "" {
        t.Fatal(code, out, stderr, p.picked)
    }
    code, out, stderr = run(t, o, "cloud", "bind", "--request", result.Context.RequestID, "--json")
    if code != 0 || stderr != "" || p.creates != 1 {
        t.Fatal(code, out, stderr)
    }
}

func TestCloudAcquireExplicitWaitBoundsIndefiniteProfile(t *testing.T) {
    o, p := uxFixture(t)
    if err := o.Config.SaveCloudProfile(t.Context(), "overnight", cloud.Profile{WaitTimeout: new("forever")}, false); err != nil {
        t.Fatal(err)
    }
    p.emptyPolls = 1
    var deadline time.Time
    o.Cloud.Wait = func(ctx context.Context, _ time.Duration) error {
        deadline, _ = ctx.Deadline()
        return nil
    }
    code, out, stderr := run(t, o, "cloud", "acquire", "gpu", "--profile", "overnight", "--wait", "10m",
        "--image", "base-1", "--max-compute-hourly-price", "2.50", "-y", "--json")
    var result struct{ Data client.CloudBinding }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &result) != nil || result.Data.Request == nil || p.creates != 1 {
        t.Fatal(code, out, stderr)
    }
    r := result.Data.Request
    if r.Plan.WaitTimeout != "10m" || !r.Deadline.Equal(deadline) || r.Deadline.Sub(r.CreatedAt) != 10*time.Minute || strings.Contains(out, `"continuous":`) {
        t.Fatal(deadline, out)
    }
}

func TestCloudUXContinuousAgentProgressKeepsOneStdoutResult(t *testing.T) {
    o, p := uxFixture(t)
    p.emptyPolls = 3
    o.Cloud.Wait = func(context.Context, time.Duration) error { return nil }
    code, out, stderr := run(t, o, "cloud", "acquire", "gpu", "--image", "base-1", "--gpu-model", "RTX 4090", "--max-compute-hourly-price", "2.50", "--wait", "forever", "--progress=json", "--yes", "--json")
    if code != 0 || len(strings.Split(strings.TrimSpace(out), "\n")) != 1 || p.creates != 1 || strings.Contains(out+stderr, "\x1b") {
        t.Fatal(code, out, stderr)
    }
    events := strings.Split(strings.TrimSpace(stderr), "\n")
    if len(events) < 5 {
        t.Fatal(stderr)
    }
    for _, line := range events {
        var e struct{ Type, Stage, Operation string }
        if json.Unmarshal([]byte(line), &e) != nil || e.Type != "progress" || e.Stage == "" || e.Operation != "acquire" {
            t.Fatal(line, e)
        }
    }
}

func TestCloudUXHumanWizardSelectsActualHostAndNeverConfirmsImplicitly(t *testing.T) {
    for _, accept := range []bool{false, true} {
        t.Run(map[bool]string{false: "cancel", true: "accept"}[accept], func(t *testing.T) {
            o, p := uxFixture(t)
            o.Interactive = true
            // 4-step inline flow: GPU model (1), GPU count (1), region (""), budget ("3.00"), wait ("3" = 0s), image ("1"), alias (""), save profile ("n"), confirm ("no"/"yes")
            answers := []string{"1", "1", "", "3.00", "3", "1", "", "n", "no"}
            if accept {
                answers[len(answers)-1] = "yes"
            }
            o.In = strings.NewReader(strings.Join(answers, "\n") + "\n")
            code, out, stderr := runHelpExample(t, o, "cloud", "acquire")
            if accept {
                if code != 0 || p.creates != 1 || p.picked != "cheap" {
                    t.Fatal(code, out, stderr, p.creates, p.picked)
                }
                settings, err := o.Config.Load()
                if err != nil || len(settings.Resources) != 0 || settings.Targets["gpu"].Cloud == nil {
                    t.Fatal(settings, err)
                }
            } else if code == 0 || p.creates != 0 {
                t.Fatal(code, out, stderr, p.creates)
            }
        })
    }
}

type wizardCloner struct{ *cliCloner }

func (p *wizardCloner) Catalog(ctx context.Context, in cloud.CatalogInput) (cloud.CatalogPage, error) {
    return (&uxCloud{}).Catalog(ctx, in)
}
func (p *wizardCloner) Search(context.Context, cloud.Plan, int, int) (cloud.InventoryPage, error) {
    yes := true
    return cloud.InventoryPage{Complete: true, Examined: 1, Offers: []cloud.Offer{{ID: "host", Model: "RTX 4090", GPUCount: 1, Vendor: "nvidia", Region: "west-D", Available: &yes, ComputeHourlyPrice: &cloud.Money{Amount: "2.78", Currency: "CNY"}, StorageDailyPrice: &cloud.Money{Amount: "1.00", Currency: "CNY"}}}}, nil
}

func TestCloudUXCloneWizardKeepsRemovedAccountsFrozenSource(t *testing.T) {
    o, base := cloneCLIFixture(t)
    base.source.GPUModel, base.source.GPUCount = "RTX 4090", 1
    p := &wizardCloner{base}
    settings, err := o.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    binding := cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "ordinary", ID: "old-source"}, Settings: settings.Cloud.Accounts["ordinary"]}
    if err := o.Config.Add(context.Background(), "source", config.Target{Cloud: &binding, RemoteBase: "~/projects"}, false); err != nil {
        t.Fatal(err)
    }
    if err := o.Config.RemoveCloudAccount(context.Background(), "ordinary"); err != nil {
        t.Fatal(err)
    }
    o.Cloud.Open = func(_ context.Context, name string, account cloud.Account, product string) (cloud.Provider, error) {
        if name != "ordinary" || account != binding.Settings || product != "standard" {
            t.Fatal("source principal changed", name, account, product)
        }
        return p, nil
    }
    o.Interactive = true
    // Keep source GPU, then set budget, check stock once, bind as gpu, keep source, skip profile, confirm.
    o.In = strings.NewReader(strings.Join([]string{"", "3.00", "3", "gpu", "n", "n", "yes"}, "\n") + "\n")
    code, out, diagnostic := run(t, o, "-i", "cloud", "acquire", "--clone-from", "source")
    if code != 0 || p.clones != 1 || p.creates != 0 || p.plan.Clone == nil || p.plan.Clone.Instance != binding.Ref || p.plan.AutoDL.ExpandDataDiskGB != 150 {
        t.Fatal(code, out, diagnostic, p)
    }
    if !slices.Equal(p.plan.Requirements.GPUModels, []string{"RTX 4090"}) || p.plan.Requirements.GPUCount != 1 ||
        !strings.Contains(diagnostic, "Keep current GPU selection (RTX 4090 × 1)") ||
        strings.Contains(diagnostic, "--gpu-model=") || strings.Contains(diagnostic, "--expand-data-disk=") {
        t.Fatal("source GPU or disk was turned into an explicit override", p.plan, diagnostic)
    }
}

func TestCloudInteractiveCloneCanChangeModelsCountOrPool(t *testing.T) {
    for _, tc := range []struct {
        name, source, answers string
        extra                 []string
        wantPool              bool
    }{
        {"different model and count", "RTX 3090", "2\n1\n1\nn\nyes\n", []string{"--max-compute-hourly-price=3"}, false},
        {"count only", "RTX 4090", "4\n1\nn\nyes\n", []string{"--max-compute-hourly-price=3"}, false},
        {"priority pool with its own caps", "RTX 3090", "3\nRTX 4090<=2.90,RTX 4090D<=2.00\n1\nn\nn\nyes\n", nil, true},
        {"explicit spec is not prompted again", "RTX 3090", "yes\n", []string{"--gpu-model=RTX 4090", "--gpu-count=1", "--max-compute-hourly-price=3"}, false},
    } {
        t.Run(tc.name, func(t *testing.T) {
            o, base := cloneCLIFixture(t)
            base.source.GPUModel, base.source.GPUCount = tc.source, 2
            p := &wizardCloner{base}
            settings, err := o.Config.Load()
            if err != nil {
                t.Fatal(err)
            }
            account := settings.Cloud.Accounts["ordinary"]
            account.DefaultProduct = "pro"
            if err := o.Config.AddCloudAccount(t.Context(), "ordinary", account, true, false); err != nil {
                t.Fatal(err)
            }
            if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte("[resources.default]\nproduct = 'standard'\n"), 0600); err != nil {
                t.Fatal(err)
            }
            o.Cloud.Open = func(_ context.Context, name string, _ cloud.Account, product string) (cloud.Provider, error) {
                if name != "ordinary" || product != "standard" {
                    t.Fatal("clone or GPU catalog lost the selected account/product", name, product)
                }
                return p, nil
            }
            o.Interactive, o.In = true, strings.NewReader(tc.answers)
            args := []string{"--lang=en", "cloud", "acquire", "gpu", "-i", "--account=ordinary", "--clone-from=old-source",
                "--wait=0s", "--ready-timeout=0s", "--progress=none"}
            code, out, diagnostic := run(t, o, append(args, tc.extra...)...)
            if code != 0 || p.clones != 1 || p.creates != 0 || p.plan.Clone == nil || p.plan.Clone.GPUModel != tc.source ||
                p.plan.Clone.GPUCount != 2 || p.plan.Clone.Image != "original-image" || !slices.Equal(p.plan.Requirements.Regions, []string{"west-D"}) ||
                p.plan.AutoDL.ExpandDataDiskGB != 150 || p.plan.Requirements.GPUCount != 1 {
                t.Fatal(code, out, diagnostic, p.plan)
            }
            if tc.wantPool {
                if got := cloudPoolStrings(p.plan.Requirements.Pool); !slices.Equal(got, []string{"RTX 4090<=2.90", "RTX 4090D<=2.00"}) ||
                    len(p.plan.Requirements.GPUModels) != 0 || strings.Contains(diagnostic, "Maximum hourly price") {
                    t.Fatal(p.plan, diagnostic)
                }
            } else if !slices.Equal(p.plan.Requirements.GPUModels, []string{"RTX 4090"}) || len(p.plan.Requirements.Pool) != 0 {
                t.Fatal(p.plan, diagnostic)
            }
            if tc.answers == "yes\n" && strings.Contains(diagnostic, "GPU selection for the clone") {
                t.Fatal("explicit GPU flags were prompted again", diagnostic)
            }
        })
    }
}

func TestCloudUXExplicitConflictsAndHelpRelationships(t *testing.T) {
    o, p := uxFixture(t)
    for _, args := range [][]string{
        {"--wait=-1ns", "--image", "base-1", "--max-compute-hourly-price", "2.00"},
        {"--wait=25h", "--image", "base-1", "--max-compute-hourly-price", "2.00"},
        {"--continuous", "--wait", "1m", "--image", "base-1", "--max-compute-hourly-price", "2.00"},
        {"--offer", "wanted", "--wait=0s", "--image", "base-1", "--max-compute-hourly-price", "2.00"},
        {"--offer", "wanted", "--wait=forever", "--image", "base-1", "--max-compute-hourly-price", "2.00"},
        {"--wait=forever", "--image", "base-1"},
    } {
        code, out, stderr := run(t, o, append(append([]string{"cloud", "acquire", "gpu"}, args...), "--yes", "--json")...)
        if code != 2 || p.creates != 0 || stderr != "" {
            t.Fatal(code, out, stderr)
        }
    }
    _, out, _ := run(t, o, "help", "cloud", "acquire", "--json")
    if !strings.Contains(out, `"conflicts_with"`) || !strings.Contains(out, `"exactly_one_of"`) {
        t.Fatal(out)
    }
}
