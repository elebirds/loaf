package cloud

import (
    "reflect"
    "testing"
)

func ptr[T any](v T) *T { return &v }

func TestResolveResourceLayersAndSafety(t *testing.T) {
    p, err := Resolve(Ceiling{MaxComputeHourlyPrice: "2.50", Currency: "CNY"},
        Profile{GPUCount: ptr(2), MinMemoryGiB: ptr(64), GPUModels: []string{"A", "B"}, Regions: []string{"west"}, MaxComputeHourlyPrice: ptr("1.00"), WaitTimeout: ptr("30m"), AutoDL: AutoDLProfile{ExpandDataDiskGB: ptr(32), Image: ptr("base")}},
        Profile{MinMemoryGiB: ptr(32), GPUModels: []string{"C"}, MaxComputeHourlyPrice: ptr("9.99")},
        Profile{MinMemoryGiB: ptr(0), Regions: []string{}, WaitTimeout: ptr("0s"), AutoDL: AutoDLProfile{ExpandDataDiskGB: ptr(0)}},
    )
    if err != nil || p.Requirements.GPUCount != 2 || p.Requirements.MinMemoryGiB != 0 || p.WaitTimeout != "0s" || p.AutoDL.ExpandDataDiskGB != 0 || p.AutoDL.Image != "base" || !reflect.DeepEqual(p.Requirements.GPUModels, []string{"C"}) || len(p.Requirements.Regions) != 0 || p.Requirements.MaxComputeHourlyPrice.Amount != "2.50" {
        t.Fatal(p, err)
    }
    cleared, err := Resolve(Ceiling{MaxComputeHourlyPrice: "0", Currency: "CNY"}, Profile{MaxComputeHourlyPrice: ptr("")})
    if err != nil || cleared.Requirements.MaxComputeHourlyPrice == nil || cleared.Requirements.MaxComputeHourlyPrice.Amount != "0" {
        t.Fatal(cleared, err)
    }
    for _, profile := range []Profile{{GPUCount: ptr(0)}, {MinMemoryGiB: ptr(-1)}, {PollInterval: ptr("500ms")}, {WaitTimeout: ptr("25h")}, {MaxComputeHourlyPrice: ptr("NaN")}, {GPUModels: []string{""}}} {
        if _, err := Resolve(Ceiling{}, profile); err == nil {
            t.Fatal("accepted invalid profile", profile)
        }
    }
    if _, err := Resolve(Ceiling{MaxComputeHourlyPrice: "3", Currency: "USD"}); err == nil {
        t.Fatal("accepted a non-CNY safety ceiling")
    }
    fast, err := Resolve(Ceiling{}, Profile{PollInterval: ptr("1s")})
    if err != nil || fast.PollInterval != "1s" {
        t.Fatal(fast, err)
    }
    def, err := Resolve(Ceiling{})
    if err != nil || def.PollInterval != "2s" {
        t.Fatal(def, err)
    }
}

func TestExactMoneyAndRequiredUnknowns(t *testing.T) {
    for _, value := range []string{"-1", "1e3", "NaN", "1.0000001", "9999999999", ".5", "1.", "+1"} {
        if _, err := ParseMoney(value, "CNY"); err == nil {
            t.Fatal(value)
        }
    }
    a, _ := ParseMoney("0.100001", "CNY")
    b, _ := ParseMoney("0.100002", "CNY")
    if !Less(a, b) || Less(b, a) {
        t.Fatal(a, b)
    }
    price, err := MilliCNY(1251, 2)
    if err != nil || price.Amount != "2.502" {
        t.Fatal(price, err)
    }
    p, _ := Resolve(Ceiling{}, Profile{GPUCount: ptr(2), MinGPUMemoryGiB: ptr(24), MinMemoryGiB: ptr(32), MaxComputeHourlyPrice: ptr("2.50")})
    offer := Offer{ID: "a", GPUCount: 2, Available: ptr(true), GPUMemoryGiB: ptr(16), ComputeHourlyPrice: price}
    want := []string{"gpu_memory", "memory_unknown", "price"}
    if got := Match(offer, p.Requirements); !reflect.DeepEqual(got, want) {
        t.Fatal(got)
    }
    offer.GPUMemoryGiB, offer.MemoryGiB, offer.ComputeHourlyPrice = ptr(24), ptr(32), &Money{Amount: "2.499999", Currency: "CNY"}
    if got := Match(offer, p.Requirements); len(got) != 0 {
        t.Fatal(got)
    }
    offer.Available = nil
    if got := Match(offer, p.Requirements); !reflect.DeepEqual(got, []string{"availability_unknown"}) {
        t.Fatal(got)
    }
}

func TestSelectRanksAndPreservesCoverage(t *testing.T) {
    p, _ := Resolve(Ceiling{})
    page := InventoryPage{Examined: 4, Complete: false, Offers: []Offer{
        {ID: "z", GPUCount: 1, Available: ptr(true), ComputeHourlyPrice: &Money{Amount: "2.5", Currency: "CNY"}},
        {ID: "a", GPUCount: 1, Available: ptr(true), ComputeHourlyPrice: &Money{Amount: "2.499", Currency: "CNY"}},
        {ID: "bad", GPUCount: 1},
        {ID: "bad-count", GPUCount: 2},
    }}
    r := Select(page, p)
    if len(r.Matches) != 2 || r.Matches[0].ID != "a" || len(r.Rejected["bad"]) != 1 || !reflect.DeepEqual(r.Rejected["bad-count"], []string{"availability_unknown", "gpu_count"}) || r.Complete || r.Examined != 4 {
        t.Fatal(r)
    }
    if want := (map[string]int{"availability_unknown": 2, "gpu_count": 1}); !reflect.DeepEqual(r.RejectedSummary, want) {
        t.Fatalf("rejection summary: got %v, want %v", r.RejectedSummary, want)
    }
}

func TestPoolResolutionPriorityAndSafetyCeiling(t *testing.T) {
    plan, err := Resolve(Ceiling{MaxComputeHourlyPrice: "2.40", Currency: "CNY"},
        Profile{GPUModels: []string{"RTX 3090"}},
        Profile{Pool: []string{"RTX 4090 <= 2.6", "RTX 4090D<=2.2"}},
    )
    if err != nil {
        t.Fatal(err)
    }
    if len(plan.Requirements.GPUModels) != 0 || len(plan.Requirements.Pool) != 2 {
        t.Fatalf("expected pool to replace inherited GPUModels: %+v", plan)
    }
    // Safety ceiling (2.40) caps tier 0 (2.6 -> 2.40) while preserving tier 1 (2.2).
    if plan.Requirements.Pool[0].MaxComputeHourlyPrice.Amount != "2.40" || plan.Requirements.Pool[1].MaxComputeHourlyPrice.Amount != "2.2" {
        t.Fatalf("safety ceiling not applied cleanly to pool tiers: %+v", plan.Requirements.Pool)
    }
    if !reflect.DeepEqual(plan.QueryGPUModels(), []string{"RTX 4090", "RTX 4090D"}) {
        t.Fatalf("unexpected query GPU models: %v", plan.QueryGPUModels())
    }
    // ProfileFromPlan round-trips Pool cleanly from Requirements.Pool.
    prof := ProfileFromPlan(plan)
    if !reflect.DeepEqual(prof.Pool, []string{"RTX 4090<=2.40", "RTX 4090D<=2.2"}) {
        t.Fatalf("ProfileFromPlan dropped pool: %+v", prof)
    }
    if _, err := Resolve(Ceiling{}, prof); err != nil {
        t.Fatalf("round-trip profile failed: %v", err)
    }

    // Conflicting GPUModels + Pool in the same layer is rejected.
    if _, err := Resolve(Ceiling{}, Profile{GPUModels: []string{"RTX 4090"}, Pool: []string{"RTX 4090D<=2.0"}}); err == nil {
        t.Fatal("accepted conflicting GPUModels and Pool in same layer")
    }
    // Invalid pool syntax is rejected.
    for _, bad := range [][]string{{""}, {"<=2.0"}, {"RTX 4090<=NaN"}, {"RTX 4090<=-1"}} {
        if _, err := Resolve(Ceiling{}, Profile{Pool: bad}); err == nil {
            t.Fatalf("accepted invalid pool %v", bad)
        }
    }

    // Continuous mode accepts a fully-capped pool without a separate global max price.
    cont, err := Resolve(Ceiling{}, Profile{
        Product:     ptr("standard"),
        WaitTimeout: ptr(WaitForever),
        Pool:        []string{"RTX 4090<=2.6", "RTX 4090D<=2.2"},
        AutoDL:      AutoDLProfile{Image: ptr("base-img")},
    })
    if err != nil {
        t.Fatal(err)
    }
    if err := ValidateAcquisition(cont, "session"); err != nil {
        t.Fatalf("continuous fully-capped pool rejected: %v", err)
    }
    // Uncapped tier in pool still requires global MaxComputeHourlyPrice in continuous mode.
    uncapped, err := Resolve(Ceiling{}, Profile{
        Product:     ptr("standard"),
        WaitTimeout: ptr(WaitForever),
        Pool:        []string{"RTX 4090", "RTX 4090D<=2.2"},
        AutoDL:      AutoDLProfile{Image: ptr("base-img")},
    })
    if err != nil {
        t.Fatal(err)
    }
    if err := ValidateAcquisition(uncapped, "session"); err == nil {
        t.Fatal("accepted uncapped continuous pool without global budget")
    }

    // Select ranks tier 0 (RTX 4090 @ 2.55) ahead of cheaper tier 1 (RTX 4090D @ 1.90),
    // and rejects tier 0 over budget (RTX 4090 @ 2.80).
    selPlan, err := Resolve(Ceiling{}, Profile{Pool: []string{"RTX 4090<=2.6", "RTX 4090D<=2.2"}})
    if err != nil {
        t.Fatal(err)
    }
    page := InventoryPage{Complete: true, Offers: []Offer{
        {ID: "tier1-cheap", Model: "RTX 4090D", GPUCount: 1, Available: ptr(true), ComputeHourlyPrice: &Money{Amount: "1.90", Currency: "CNY"}},
        {ID: "tier0-over", Model: "RTX 4090", GPUCount: 1, Available: ptr(true), ComputeHourlyPrice: &Money{Amount: "2.80", Currency: "CNY"}},
        {ID: "tier0-ok-b", Model: "RTX 4090", GPUCount: 1, Available: ptr(true), ComputeHourlyPrice: &Money{Amount: "2.55", Currency: "CNY"}},
        {ID: "tier0-ok-a", Model: "RTX 4090", GPUCount: 1, Available: ptr(true), ComputeHourlyPrice: &Money{Amount: "2.45", Currency: "CNY"}},
        {ID: "other-model", Model: "RTX 3090", GPUCount: 1, Available: ptr(true), ComputeHourlyPrice: &Money{Amount: "1.00", Currency: "CNY"}},
    }}
    res := Select(page, selPlan)
    gotIDs := []string{}
    for _, m := range res.Matches {
        gotIDs = append(gotIDs, m.ID)
    }
    if !reflect.DeepEqual(gotIDs, []string{"tier0-ok-a", "tier0-ok-b", "tier1-cheap"}) {
        t.Fatalf("unexpected priority ranking: %v (rejected=%v)", gotIDs, res.Rejected)
    }
    if !reflect.DeepEqual(res.Rejected["tier0-over"], []string{"price"}) || !reflect.DeepEqual(res.Rejected["other-model"], []string{"gpu_model"}) {
        t.Fatalf("unexpected rejection reasons: %v", res.Rejected)
    }
}
