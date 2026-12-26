package cli

import (
    "context"
    "encoding/json"
    "reflect"
    "slices"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/i18n"
)

func TestCloudReconcileReleasedRequestShowsTerminalState(t *testing.T) {
    o, provider := uxFixture(t)
    o.Operations = &readinessOperations{failures: 1, detail: "Permission denied"}
    code, out, _ := run(t, o, "cloud", "acquire", "gpu", "--image", "base-1", "--ready-timeout", "0s", "--yes", "--json")
    var result struct{ Data client.CloudBinding }
    if code != 1 || json.Unmarshal([]byte(out), &result) != nil || result.Data.Request == nil || result.Data.Request.Status != "created" {
        t.Fatal(code, out)
    }
    id := result.Data.Request.ID
    provider.getError = &cloud.APIError{Code: "INSTANCE_NOT_FOUND"}
    code, out, diagnostic := run(t, o, "--lang", "en", "cloud", "reconcile", id)
    if code != 0 || diagnostic != "" || !strings.Contains(strings.ToLower(out), "released") || strings.Contains(out, "connection not ready") || strings.Contains(out, "loaf cloud bind") {
        t.Fatal(code, out, diagnostic)
    }
    saved, err := o.Cloud.Receipts.Load(id)
    if err != nil || saved.Status != "released" {
        t.Fatal(saved, err)
    }
    calls := provider.gets
    code, out, _ = run(t, o, "cloud", "bind", "--request", id, "--replace", "--json")
    if code != 2 || provider.gets != calls || provider.creates != 1 {
        t.Fatal("released request reached the provider or created an instance", code, out, provider.gets, provider.creates)
    }
}

func TestCloudProfilesOfflineSaveRemoveAndExplicitValues(t *testing.T) {
    o, _ := uxFixture(t)
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
        t.Fatal("offline profile accessed provider")
        return nil, nil
    }
    args := []string{"cloud", "profile", "save", "empty", "--gpu-model=", "--region=", "--min-cpus=0", "--expand-data-disk=0", "--wait=0s", "--json"}
    code, out, stderr := run(t, o, args...)
    if code != 0 || stderr != "" {
        t.Fatal(code, out, stderr)
    }
    settings, e := o.Config.Load()
    p := settings.Resources["empty"]
    if e != nil || p.GPUModels == nil || len(p.GPUModels) != 0 || p.Regions == nil || *p.MinCPUs != 0 || p.WaitTimeout == nil || *p.WaitTimeout != "0s" || *p.AutoDL.ExpandDataDiskGB != 0 {
        t.Fatal(p, e)
    }
    code, out, _ = run(t, o, "cloud", "profile", "remove", "empty", "--json")
    if code != 2 {
        t.Fatal(code, out)
    }
    code, out, stderr = run(t, o, "cloud", "profile", "remove", "empty", "--yes", "--json")
    if code != 0 || stderr != "" {
        t.Fatal(code, out, stderr)
    }
    settings, _ = o.Config.Load()
    if _, exists := settings.Resources["empty"]; exists {
        t.Fatal("profile not removed")
    }
}

func TestCloudEquivalentArgvRoundTrips(t *testing.T) {
    for _, extra := range [][]string{
        {"--wait=0s", "--region=", "--gpu-model=", "--gpu-count=1", "--min-cpus=0", "--expand-data-disk=0", "--pool="},
        {"--wait=forever", "--gpu-model=RTX 4090", "--region=west", "--poll-interval=10s"},
        {"--offer=" + encodeOfferSelection("wanted", 150)},
        {"--min-gpu-memory=16GiB", "--limit=40", "--poll-interval=2s", "--ready-timeout=0s"},
        {"--remote-dir=" + client.DefaultRemoteBase},
        {"--remote-dir=~/custom-projects"},
    } {
        o, _ := uxFixture(t)
        o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
            t.Fatal("preview accessed provider")
            return nil, nil
        }
        args := append([]string{"cloud", "acquire", "gpu", "--image=base-1", "--max-compute-hourly-price=3", "--dry-run", "--json"}, extra...)
        code, out, stderr := run(t, o, args...)
        var first struct {
            Data        client.CloudPreview
            NextActions []nextAction `json:"next_actions"`
        }
        if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &first) != nil || len(first.NextActions) != 1 {
            t.Fatal(code, out, stderr)
        }
        argv := first.NextActions[0].Command
        for _, want := range extra {
            if !slices.Contains(argv, want) {
                t.Fatalf("copied plan lost explicit override %q: %q", want, argv)
            }
        }
        for _, arg := range argv {
            if arg == "--yes" || strings.Contains(arg, "TOKEN") {
                t.Fatal("unsafe command", argv)
            }
        }
        code, out, stderr = run(t, o, append(argv[1:], "--dry-run", "--json")...)
        var second struct{ Data client.CloudPreview }
        if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &second) != nil || !reflect.DeepEqual(first.Data.Plan, second.Data.Plan) {
            t.Fatalf("%v\n%d %s %s\n%+v\n%+v", argv, code, out, stderr, first.Data.Plan, second.Data.Plan)
        }
    }
}

func TestCloudEquivalentCommandOmitsUnspecifiedDefaults(t *testing.T) {
    for _, clone := range []bool{false, true} {
        var o testOptions
        var flags, want []string
        if clone {
            o, _ = cloneCLIFixture(t)
            flags = []string{"--account=ordinary", "--clone-from=old-source", "--replace", "--release-source"}
            want = []string{"--account=ordinary", "--product=standard", "--clone-from=old-source", "--replace=true", "--release-source=true"}
        } else {
            o, _ = uxFixture(t)
            flags = []string{"--image=base-1"}
            want = []string{"--account=main", "--product=standard", "--image=base-1"}
        }
        o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
            t.Fatal("preview opened provider")
            return nil, nil
        }
        code, out, stderr := run(t, o, append([]string{"cloud", "acquire", "gpu", "--dry-run", "--json"}, flags...)...)
        var res envelope
        want = append([]string{"loaf", "cloud", "acquire", "gpu"}, want...)
        if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &res) != nil ||
            len(res.NextActions) != 1 || !slices.Equal(res.NextActions[0].Command, want) || !res.NextActions[0].RequiresConfirmation {
            t.Fatalf("want %q, got exit %d: %s %s", want, code, out, stderr)
        }
    }
}

func TestCloudEquivalentCommandFreezesProfileOverridesOfDefaults(t *testing.T) {
    o, _ := uxFixture(t)
    for name, profile := range map[string]cloud.Profile{
        "default": {GPUCount: new(2), WaitTimeout: new("forever")},
        "once":    {GPUCount: new(1), WaitTimeout: new("0s")},
    } {
        if err := o.Config.SaveCloudProfile(t.Context(), name, profile, false); err != nil {
            t.Fatal(err)
        }
    }
    var original, replayed struct {
        Data        client.CloudPreview
        NextActions []nextAction `json:"next_actions"`
    }
    code, out, stderr := run(t, o, "cloud", "acquire", "gpu", "--profile=once", "--image=base-1", "--dry-run", "--json")
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &original) != nil || len(original.NextActions) != 1 {
        t.Fatal(code, out, stderr)
    }
    argv := original.NextActions[0].Command
    if !slices.Contains(argv, "--gpu-count=1") || !slices.Contains(argv, "--wait=0s") || slices.Contains(argv, "--profile=once") {
        t.Fatal(argv)
    }
    code, out, stderr = run(t, o, slices.Concat(argv[1:], []string{"--dry-run", "--json"})...)
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &replayed) != nil || !reflect.DeepEqual(original.Data.Plan, replayed.Data.Plan) {
        t.Fatal(code, out, stderr, original.Data.Plan)
    }
}

func TestCloudReadinessDefaultsAndZero(t *testing.T) {
    model := &grammar{}
    p, _ := newParser(model)
    if _, err := p.Parse([]string{"cloud", "acquire"}); err != nil || model.Cloud.Acquire.ReadyTimeout != nil {
        t.Fatal(err, model.Cloud.Acquire.ReadyTimeout)
    }
    in, err := (&invocation{grammar: model}).acquireInput()
    if err != nil || in.ReadyTimeout != 5*time.Minute || in.ReadyTimeoutExplicit {
        t.Fatal(err, in.ReadyTimeout, in.ReadyTimeoutExplicit)
    }
    model = &grammar{}
    p, _ = newParser(model)
    if _, err := p.Parse([]string{"cloud", "acquire", "gpu", "--clone-from", "gpu"}); err != nil || model.Cloud.Acquire.ReadyTimeout != nil {
        t.Fatal(err, model.Cloud.Acquire.ReadyTimeout)
    }
    in, err = (&invocation{grammar: model}).acquireInput()
    if err != nil || in.ReadyTimeout != client.DefaultCloneReadyTimeout || in.ReadyTimeoutExplicit {
        t.Fatal(err, in.ReadyTimeout, in.ReadyTimeoutExplicit)
    }
    model = &grammar{}
    p, _ = newParser(model)
    _, _ = p.Parse([]string{"cloud", "bind", "--ready-timeout=0s"})
    if model.Cloud.Bind.ReadyTimeout == nil || *model.Cloud.Bind.ReadyTimeout != 0 {
        t.Fatal(model.Cloud.Bind.ReadyTimeout)
    }
}

func TestCloudCloneEquivalentCommandPreservesPendingInheritance(t *testing.T) {
    o, _ := cloneCLIFixture(t)
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
        t.Fatal("clone preview opened provider")
        return nil, nil
    }
    args := []string{"cloud", "acquire", "copy", "--clone-from=source-id", "--account=ordinary", "--max-compute-hourly-price=3", "--wait=0s", "--expand-data-disk=0", "--region=", "--dry-run", "--json"}
    code, out, err := run(t, o, args...)
    var first struct {
        Data        client.CloudPreview
        NextActions []nextAction `json:"next_actions"`
    }
    if code != 0 || err != "" || json.Unmarshal([]byte(out), &first) != nil || len(first.NextActions) != 1 {
        t.Fatal(code, out, err)
    }
    argv := first.NextActions[0].Command
    for _, want := range []string{"--clone-from=source-id", "--wait=0s", "--expand-data-disk=0", "--region="} {
        if !slices.Contains(argv, want) {
            t.Fatal("copied command lost explicit clone flag", want, argv)
        }
    }
    for _, arg := range argv {
        for _, forbidden := range []string{"--yes", "--image=", "--private-image=", "--cuda-from=", "--expand-system-disk="} {
            if strings.HasPrefix(arg, forbidden) {
                t.Fatal(argv)
            }
        }
    }
    code, out, err = run(t, o, append(argv[1:], "--dry-run", "--json")...)
    var second struct{ Data client.CloudPreview }
    if code != 0 || err != "" || json.Unmarshal([]byte(out), &second) != nil || !reflect.DeepEqual(first.Data.Plan, second.Data.Plan) || !reflect.DeepEqual(first.Data.Inherited, second.Data.Inherited) {
        t.Fatal(argv, code, out, err)
    }
}

func TestCloudLocalSemanticIssuesAreCollectedTogether(t *testing.T) {
    o, _ := cloudFixture(t)
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
        t.Fatal("invalid local input accessed provider")
        return nil, nil
    }
    code, out, stderr := run(t, o, "cloud", "acquire", "gpu", "--wait=forever", "--json")
    if code != 2 || stderr != "" {
        t.Fatal(code, out, stderr)
    }
    for _, field := range []string{"--max-compute-hourly-price", "--image", "--cuda-from", "--gpu-spec"} {
        if !strings.Contains(out, `"argument":"`+field+`"`) {
            t.Fatal(field, out)
        }
    }
    code, out, stderr = run(t, o, "cloud", "acquire", "gpu", "--poll-interval=500ms", "--image=present", "--json")
    if code != 2 || strings.Contains(out, `"argument":"--image"`) {
        t.Fatal("unrelated issue invented", code, out, stderr)
    }
}

func TestCloudEquivalentCommandClearsConflictingInheritedEnvironment(t *testing.T) {
    o, _ := uxFixture(t)
    defaults := cloud.Profile{AutoDL: cloud.AutoDLProfile{Image: cloudPointer("old-image"), GPUSpecUUID: cloudPointer("old-spec"), GPUSpecID: cloudPointer(8), CUDAFrom: cloudPointer(128)}}
    if err := o.Config.SaveCloudProfile(context.Background(), "default", defaults, false); err != nil {
        t.Fatal(err)
    }
    args := []string{"cloud", "acquire", "gpu", "--private-image=private", "--image=", "--gpu-spec=", "--gpu-spec-id=0", "--cuda-from=0", "--dry-run", "--json"}
    code, out, err := run(t, o, args...)
    var first struct {
        Data        client.CloudPreview
        NextActions []nextAction `json:"next_actions"`
    }
    if code != 0 || err != "" || json.Unmarshal([]byte(out), &first) != nil || len(first.NextActions) != 1 {
        t.Fatal(code, out, err)
    }
    code, out, err = run(t, o, append(first.NextActions[0].Command[1:], "--dry-run", "--json")...)
    var second struct{ Data client.CloudPreview }
    if code != 0 || err != "" || json.Unmarshal([]byte(out), &second) != nil || !reflect.DeepEqual(first.Data.Plan, second.Data.Plan) {
        t.Fatal(code, out, err, first.NextActions)
    }
}

type powerProviderFixture struct {
    *uxCloud
    status     string
    startNoGPU bool
    startErr   error
    released   []string
}

func (p *powerProviderFixture) Get(_ context.Context, r cloud.Ref) (cloud.Instance, error) {
    status := p.status
    if status == "" {
        status = "stopped"
    }
    return cloud.Instance{Ref: r, Status: status}, nil
}

func (p *powerProviderFixture) Start(ctx context.Context, r cloud.Ref) error {
    return p.StartWithOptions(ctx, r, cloud.StartOptions{})
}

func (p *powerProviderFixture) StartWithOptions(_ context.Context, r cloud.Ref, opts cloud.StartOptions) error {
    p.startNoGPU = opts.NoGPU
    if p.startErr != nil {
        return p.startErr
    }
    return nil
}

func (p *powerProviderFixture) Release(_ context.Context, r cloud.Ref) error {
    p.released = append(p.released, r.ID)
    return nil
}

func TestCloudPowerExamplesRequireConfirmation(t *testing.T) {
    o, base := uxFixture(t)
    l, _ := i18n.New("en", nil)
    provider := &powerProviderFixture{uxCloud: base}
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return provider, nil }
    for _, action := range []string{"start", "stop", "release"} {
        o.Interactive, o.In = true, strings.NewReader("no\n")
        code, out, stderr := runHelpExample(t, o, "cloud", action)
        if code == 0 || !strings.Contains(stderr, l.Text("cloud_ui_type_yes")) || len(provider.released) != 0 {
            t.Fatal(action, code, out, stderr)
        }
    }
}

func TestCloudStartRecoveryReleaseConsentAndPoolPreview(t *testing.T) {
    o, base := uxFixture(t)
    provider := &powerProviderFixture{uxCloud: base}
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return provider, nil }
    cfg, err := o.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    binding := cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Product: "standard", Account: "main", ID: "inst-42"}, Settings: cfg.Cloud.Accounts["main"]}
    if err := o.Config.Add(context.Background(), "gpu", config.Target{RemoteBase: "~/projects", Cloud: &binding}, false); err != nil {
        t.Fatal(err)
    }

    // cloud start --no-gpu -y
    code, out, stderr := run(t, o, "cloud", "start", "gpu", "--no-gpu", "-y", "--json")
    if code != 0 || stderr != "" || !provider.startNoGPU || !strings.Contains(out, `"observe_instance"`) {
        t.Fatal(code, out, stderr, provider.startNoGPU)
    }

    // Prefer waiting on the original host before suggesting a no-GPU boot or a clone.
    provider.startNoGPU = false
    provider.startErr = &cloud.APIError{Code: "NO_STOCK"}
    code, out, stderr = run(t, o, "cloud", "start", "gpu", "-y", "--json")
    var stockEnv struct {
        Error       *errorView   `json:"error"`
        NextActions []nextAction `json:"next_actions"`
    }
    if code != 1 || stderr != "" || json.Unmarshal([]byte(out), &stockEnv) != nil || stockEnv.Error == nil || stockEnv.Error.Code != "NO_STOCK" || len(stockEnv.NextActions) < 2 {
        t.Fatal(code, out, stderr, stockEnv)
    }
    first := stockEnv.NextActions[0]
    if first.Kind != "wait_gpu" || !first.RequiresConfirmation || !slices.Contains(first.Command, "--wait-gpu") || slices.Contains(first.Command, "-y") {
        t.Fatal(first)
    }
    if !strings.Contains(out, "--no-gpu") || !strings.Contains(out, "--clone-from") || !strings.Contains(out, "--replace") {
        t.Fatal("missing NO_STOCK recovery actions", out)
    }

    // cloud release requires explicit consent without -y
    code, out, stderr = run(t, o, "cloud", "release", "gpu", "--json")
    if code != 2 || stderr != "" || len(provider.released) != 0 {
        t.Fatal(code, out, stderr, provider.released)
    }
    // cloud release -y succeeds
    code, out, stderr = run(t, o, "cloud", "release", "gpu", "-y", "--json")
    if code != 0 || stderr != "" || len(provider.released) != 1 || provider.released[0] != "inst-42" {
        t.Fatal(code, out, stderr, provider.released)
    }
    // cloud release -i with typed yes succeeds
    o.Interactive = true
    o.In = strings.NewReader("yes\n")
    code, out, stderr = run(t, o, "-i", "cloud", "release", "gpu")
    if code != 0 || len(provider.released) != 2 {
        t.Fatal(code, out, stderr, provider.released)
    }

    // cloud acquire --pool --replace --dry-run round-trips cleanly
    o.Interactive = false
    code, out, stderr = run(t, o, "cloud", "acquire", "gpu", "--pool", "RTX 4090<=2.6,RTX 4090D<=2.2", "--image", "base-1", "--replace", "--wait=forever", "--dry-run", "--json")
    var poolEnv struct {
        OK          bool                `json:"ok"`
        Data        client.CloudPreview `json:"data"`
        NextActions []nextAction        `json:"next_actions"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &poolEnv) != nil || !poolEnv.OK || len(poolEnv.Data.Plan.Requirements.Pool) != 2 || len(poolEnv.NextActions) != 1 {
        t.Fatal(code, out, stderr, poolEnv)
    }
    if !strings.Contains(strings.Join(poolEnv.NextActions[0].Command, " "), "--pool=") || !strings.Contains(strings.Join(poolEnv.NextActions[0].Command, " "), "--replace=true") {
        t.Fatal("equivalent command missed --pool/--replace", poolEnv.NextActions[0].Command)
    }
}

func TestTerminalCapabilityCannotApproveCloudCreation(t *testing.T) {
    o, provider := uxFixture(t)
    o.Interactive, o.In = true, noInput{t}
    code, out, diagnostic := run(t, o, "cloud", "acquire", "gpu", "--image", "base-1", "--gpu-model", "RTX 4090", "--max-compute-hourly-price", "3.00")
    if code != 2 || provider.creates != 0 || !strings.Contains(out+diagnostic, "--yes") {
        t.Fatal("terminal capability granted approval or opened a form", code, out, diagnostic, provider.creates)
    }
}

func TestPlanIssuesKeepPrimaryError(t *testing.T) {
    plan := cloud.Plan{
        Product: "pro", OfferID: "fixed", WaitTimeout: "0s",
        AutoDL: cloud.ImageOptions{ExpandDataDiskGB: 10},
    }
    failure := cloud.ValidateAcquisition(plan, "developer")
    issues := []fault.Issue{
        {Argument: "--max-compute-hourly-price", Reason: "missing_argument"},
        {Argument: "--max-storage-daily-price", Reason: "missing_argument"},
        {Argument: "--image", Reason: "missing_argument"},
        {Argument: "--cuda-from", Reason: "missing_argument"},
        {Argument: "--gpu-spec", Reason: "missing_argument"},
    }
    for _, language := range []string{"en", "zh-Hans"} {
        l, _ := i18n.New(language, nil)
        v := (&presenter{locale: l, command: "cloud acquire"}).error(failure)
        if v == nil || v.Code != "BAD_CONFIG" || exitCode(v) != 2 || v.Argument != issues[0].Argument ||
            v.Reason != issues[0].Reason || !reflect.DeepEqual(v.Issues, issues) ||
            !reflect.DeepEqual(v.HelpCommand, []string{"loaf", "help", "cloud", "acquire"}) {
            t.Fatal(v)
        }
    }
}
