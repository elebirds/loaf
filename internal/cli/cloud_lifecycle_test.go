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
)

func TestCloudBareHelpNeverOpensProvider(t *testing.T) {
    for _, args := range [][]string{{"cloud"}, {"cloud", "-i"}, {"cloud", "--json"}, {"cloud", "--help"}, {"help", "cloud"}, {"cloud", "--help", "--json"}} {
        o, _ := uxFixture(t)
        o.Interactive = len(args) > 1
        o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) {
            t.Fatal("help opened provider", args)
            return nil, nil
        }
        code, out, stderr := run(t, o, args...)
        if code != 0 || stderr != "" || out == "" {
            t.Fatal(args, code, out, stderr)
        }
    }
}

func TestCloudReconcileReleasedRequestShowsTerminalState(t *testing.T) {
    o, provider := uxFixture(t)
    o.Operations = &readinessOperations{failures: 1, detail: "Permission denied"}
    code, out, _ := run(t, o, "cloud", "acquire", "gpu", "--image", "base-1", "--ready-timeout", "0s", "--yes", "--json")
    var result struct{ Data cloudBinding }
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
    args := []string{"cloud", "profile", "save", "empty", "--gpu-model=", "--region=", "--min-cpus=0", "--expand-data-disk=0", "--continuous=false", "--wait=0s", "--json"}
    code, out, stderr := run(t, o, args...)
    if code != 0 || stderr != "" {
        t.Fatal(code, out, stderr)
    }
    settings, e := o.Config.Load()
    p := settings.Resources["empty"]
    if e != nil || p.GPUModels == nil || len(p.GPUModels) != 0 || p.Regions == nil || *p.MinCPUs != 0 || p.Continuous == nil || *p.Continuous || *p.AutoDL.ExpandDataDiskGB != 0 {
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
        {"--continuous=false", "--wait=0s", "--region=", "--gpu-model=", "--gpu-count=1", "--min-cpus=0", "--expand-data-disk=0", "--pool="},
        {"--continuous", "--gpu-model=RTX 4090", "--region=west", "--poll-interval=10s"},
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
            if want == "--continuous" {
                want += "=true"
            }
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
        "default": {GPUCount: new(2), WaitTimeout: new("10s")},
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
    code, out, stderr := run(t, o, "cloud", "acquire", "gpu", "--continuous", "--json")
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
