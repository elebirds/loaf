package client

import (
    "context"
    "encoding/json"
    "errors"
    "os"
    "path/filepath"
    "reflect"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/fault"
)

func TestCloudAcquireInPlaceCloneInheritsGPUSpecReplacesAndReleasesSource(t *testing.T) {
    yes := true
    p := &cloudProviderFixture{
        source: cloud.CloneSource{
            Region: "west-D", Image: "base-img", Vendor: "nvidia", Architecture: "x86", CUDA: "12.4",
            GPUModel: "RTX 4090", GPUCount: 2, ExpandDataDiskGB: 50,
        },
        offers: []cloud.Offer{
            {ID: "m-other", Model: "RTX 3090", Vendor: "nvidia", Region: "west-D", GPUCount: 2, Available: &yes, ComputeHourlyPrice: &cloud.Money{Amount: "1.50", Currency: "CNY"}},
            {ID: "m-4090", Model: "RTX 4090", Vendor: "nvidia", Region: "west-D", GPUCount: 2, Available: &yes, ComputeHourlyPrice: &cloud.Money{Amount: "4.80", Currency: "CNY"}},
        },
    }
    ops := &cloudBindOps{stdout: autoDLTmpMarker + "\n"}
    r, _, oldBinding := cloudResourcesFixture(t, p, ops)

    // Without --replace, targeting existing alias "gpu" fails.
    cloneFrom := "gpu"
    _, err := r.CloudAcquire(context.Background(), CloudAcquireInput{
        Name: "gpu", CloneFrom: &cloneFrom, Yes: true, Limit: 100, ReadyTimeout: 30 * time.Minute,
    }, nil, nil)
    if err == nil {
        t.Fatal("expected target_exists without Replace")
    }

    // --release-source without --clone-from is rejected.
    _, err = r.CloudAcquire(context.Background(), CloudAcquireInput{
        Name: "fresh", ReleaseSource: true, Yes: true, Limit: 100,
    }, nil, nil)
    if err == nil {
        t.Fatal("expected error for ReleaseSource without CloneFrom")
    }

    // In-place revive: --clone-from gpu --replace --release-source inherits RTX 4090 x2,
    // auto-detects /root/autodl-tmp, updates alias "gpu", and releases old-src.
    events := []string{}
    res, err := r.CloudAcquire(context.Background(), CloudAcquireInput{
        Name:          "gpu",
        CloneFrom:     &cloneFrom,
        Replace:       true,
        ReleaseSource: true,
        Yes:           true,
        Limit:         100,
        ReadyTimeout:  45 * time.Minute,
    }, nil, func(e cloud.Event) error {
        events = append(events, e.Type)
        return nil
    })
    if err != nil {
        t.Fatal(err)
    }
    if !reflect.DeepEqual(p.clonePlan.Requirements.GPUModels, []string{"RTX 4090"}) || p.clonePlan.Requirements.GPUCount != 2 {
        t.Fatalf("failed to inherit source GPU spec: %+v", p.clonePlan.Requirements)
    }
    if res.Binding == nil || res.Binding.Status != "ready" || res.Binding.Instance.ID != "new-clone" || res.Binding.RemoteBase != AutoDLRemoteBase {
        t.Fatalf("unexpected binding: %+v", res.Binding)
    }
    if res.SourceRelease == nil || res.SourceRelease.Status != "completed" || !reflect.DeepEqual(p.released, []cloud.Ref{oldBinding.Ref}) {
        t.Fatalf("expected old source released once: rel=%+v released=%v", res.SourceRelease, p.released)
    }
    savedCfg, err := r.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    if savedCfg.Targets["gpu"].Cloud.Ref.ID != "new-clone" || savedCfg.Targets["gpu"].RemoteBase != AutoDLRemoteBase {
        t.Fatalf("config target not updated in place: %+v", savedCfg.Targets["gpu"])
    }
    if _, err := os.Stat(filepath.Join(r.HomeDir, ".ssh")); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("replacement created an SSH export the user did not opt into", err)
    }
    sawReleasedEvent := false
    for _, ev := range events {
        if ev == "source_released" {
            sawReleasedEvent = true
        }
    }
    if !sawReleasedEvent {
        t.Fatalf("expected source_released event, got %v", events)
    }
}

func TestCloudCloneOverridesGPUSpecAndSupportsLongCopyAndStallDetection(t *testing.T) {
    yes := true
    p := &cloudProviderFixture{
        source: cloud.CloneSource{
            Region: "west-D", Image: "base-img", Vendor: "nvidia", Architecture: "x86", CUDA: "12.4",
            GPUModel: "RTX 4090", GPUCount: 2, ExpandDataDiskGB: 50,
        },
        offers: []cloud.Offer{
            {ID: "m-4090d", Model: "RTX 4090D", Vendor: "nvidia", Region: "west-D", GPUCount: 1, Available: &yes, ComputeHourlyPrice: &cloud.Money{Amount: "2.10", Currency: "CNY"}},
        },
    }
    // Simulate 150 polls (150 * 5s = 12.5m > old 10m cap) in "copying", then "succeeded".
    p.getStatus = func(poll int, ref cloud.Ref) (cloud.Instance, error) {
        status := "copying"
        if poll > 150 {
            status = "succeeded"
        }
        return cloud.Instance{Ref: ref, Status: "running", Region: "west-D", CloneDataStatus: status}, nil
    }
    ops := &cloudBindOps{}
    r, _, _ := cloudResourcesFixture(t, p, ops)
    cloneFrom := "gpu"
    count := 1

    // Preview accepts 2h for clones and rejects >2h; non-clone rejects >10m.
    if _, err := r.CloudPreview(context.Background(), CloudAcquireInput{
        Name: "clone-long", CloneFrom: &cloneFrom, Limit: 100, ReadyTimeout: 2 * time.Hour,
    }); err != nil {
        t.Fatalf("clone preview rejected 2h timeout: %v", err)
    }
    if _, err := r.CloudPreview(context.Background(), CloudAcquireInput{
        Name: "clone-too-long", CloneFrom: &cloneFrom, Limit: 100, ReadyTimeout: 2*time.Hour + time.Minute,
    }); err == nil {
        t.Fatal("clone preview accepted >2h timeout")
    }
    if _, err := r.CloudPreview(context.Background(), CloudAcquireInput{
        Name: "plain-too-long", Limit: 100, ReadyTimeout: 15 * time.Minute,
    }); err == nil {
        t.Fatal("non-clone preview accepted >10m timeout")
    }

    // Override GPU model (via Pool) and count, and succeed after 12.5m of copying.
    res, err := r.CloudAcquire(context.Background(), CloudAcquireInput{
        Name:         "clone-copy",
        CloneFrom:    &cloneFrom,
        Plan:         CloudPlanInput{Explicit: cloud.Profile{Pool: []string{"RTX 4090D<=2.2"}, GPUCount: &count}},
        Yes:          true,
        Limit:        100,
        ReadyTimeout: 45 * time.Minute,
    }, nil, nil)
    if err != nil {
        t.Fatalf("expected clone >10m copy to succeed, got %v", err)
    }
    if p.getPolls != 151 || res.Binding.Status != "ready" || res.Binding.RemoteBase != DefaultRemoteBase {
        t.Fatalf("unexpected polls/binding: polls=%d binding=%+v", p.getPolls, res.Binding)
    }

    // Stall detection: instance stopped while copying fails after 3 polls without releasing source.
    p2 := &cloudProviderFixture{
        source: p.source,
        offers: p.offers,
        getStatus: func(_ int, ref cloud.Ref) (cloud.Instance, error) {
            return cloud.Instance{Ref: ref, Status: "stopped", Region: "west-D", CloneDataStatus: "copying"}, nil
        },
    }
    r2, _, _ := cloudResourcesFixture(t, p2, &cloudBindOps{})
    _, err = r2.CloudAcquire(context.Background(), CloudAcquireInput{
        Name:          "clone-stall",
        CloneFrom:     &cloneFrom,
        Plan:          CloudPlanInput{Explicit: cloud.Profile{Pool: []string{"RTX 4090D<=2.2"}, GPUCount: &count}},
        ReleaseSource: true,
        Yes:           true,
        Limit:         100,
        ReadyTimeout:  45 * time.Minute,
    }, nil, nil)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "CLOUD_NOT_READY" || p2.getPolls != cloneStoppedStallPolls || len(p2.released) != 0 {
        t.Fatalf("expected fast stall failure without releasing source: err=%v polls=%d released=%v", err, p2.getPolls, p2.released)
    }
}

func TestCloudSearchQuoteBudgetAndImageCompatibility(t *testing.T) {
    yes := true
    p := &cloudProviderFixture{
        catalogItems: []cloud.CatalogItem{
            {ID: "base-cuda128", Name: "PyTorch 2.8 CUDA 12.8", Kind: "base", Vendor: "nvidia", Architecture: "x86", CUDA: "12.8"},
        },
        offers: []cloud.Offer{
            {ID: "host-ok", Model: "RTX 2080 Ti", Vendor: "nvidia", Region: "beijing-D", GPUCount: 1, Available: &yes, ComputeHourlyPrice: &cloud.Money{Amount: "0.880", Currency: "CNY"}},
        },
    }
    r, _, _ := cloudResourcesFixture(t, p, &cloudBindOps{})
    plan := CloudPlanInput{Explicit: cloud.Profile{AutoDL: cloud.AutoDLProfile{Image: new("base-cuda128")}}}
    for _, tc := range []struct{ scan, quotes int }{{20, 20}, {100, 25}} {
        out, err := r.CloudSearch(t.Context(), CloudSearchInput{Plan: plan, Limit: tc.scan})
        compat := p.searchPlan.AutoDL.Compatibility
        if err != nil || compat == nil || compat.CUDA != "12.8" || compat.Architecture != "x86" || p.searchPlan.QuoteLimit != tc.quotes {
            t.Fatalf("CloudSearch scan limit %d: compatibility=%+v quotes=%d err=%v", tc.scan, compat, p.searchPlan.QuoteLimit, err)
        }
        data, err := json.Marshal(out.Plan)
        if err != nil {
            t.Fatal(err)
        }
        out.Plan.QuoteLimit = 0
        withoutLimit, err := json.Marshal(out.Plan)
        if err != nil || string(data) != string(withoutLimit) {
            t.Fatalf("ephemeral quote limit leaked to JSON: %s (%v)", data, err)
        }
    }

    p.searchPlan = cloud.Plan{}
    res, err := r.CloudAcquire(context.Background(), CloudAcquireInput{
        Name:         "compat-gpu",
        Plan:         plan,
        Yes:          true,
        Limit:        20,
        ReadyTimeout: time.Minute,
    }, nil, nil)
    if err != nil || res.Binding == nil || res.Binding.Status != "ready" {
        t.Fatalf("single-shot CloudAcquire failed: res=%+v err=%v", res, err)
    }
    if p.searchPlan.AutoDL.Compatibility == nil || p.searchPlan.AutoDL.Compatibility.CUDA != "12.8" {
        t.Fatalf("single-shot CloudAcquire did not populate image compatibility: %+v", p.searchPlan.AutoDL)
    }
    if p.searchPlan.QuoteLimit != 0 {
        t.Fatalf("CloudAcquire set a non-default quote limit: %d", p.searchPlan.QuoteLimit)
    }

    r.Cloud.Wait = func(context.Context, time.Duration) error { return context.DeadlineExceeded }
    wait := "1m"
    p.searchPlan = cloud.Plan{}
    if _, err := r.CloudWatch(t.Context(), CloudSearchInput{
        Limit: 100, Plan: CloudPlanInput{Explicit: cloud.Profile{WaitTimeout: &wait}},
    }, nil); err != nil || p.searchPlan.QuoteLimit != 0 {
        t.Fatalf("CloudWatch quote limit = %d, err = %v", p.searchPlan.QuoteLimit, err)
    }
}

func TestCloudSearchOnlyIncludesRejectedOffersOnRequest(t *testing.T) {
    available := false
    p := &cloudProviderFixture{offers: []cloud.Offer{
        {ID: "one", GPUCount: 1, Available: &available},
        {ID: "two", GPUCount: 2, Available: &available},
    }}
    r, _, _ := cloudResourcesFixture(t, p, nil)
    for _, show := range []bool{false, true} {
        got, err := r.CloudSearch(t.Context(), CloudSearchInput{Limit: 10, ShowRejected: show})
        if err != nil || got.Examined != 2 || len(got.RejectedSummary) != 2 || got.RejectedSummary["no_stock"] != 2 || got.RejectedSummary["gpu_count"] != 1 {
            t.Fatal(got, err)
        }
        if show && len(got.Rejected) != 2 || !show && got.Rejected != nil {
            t.Fatalf("show_rejected=%v: got %v", show, got.Rejected)
        }
        raw, err := json.Marshal(got)
        if err != nil {
            t.Fatal(err)
        }
        var body map[string]json.RawMessage
        if err := json.Unmarshal(raw, &body); err != nil {
            t.Fatal(err)
        }
        if _, ok := body["rejected"]; ok != show || body["rejected_summary"] == nil {
            t.Fatalf("show_rejected=%v: got %s", show, raw)
        }
    }
}
