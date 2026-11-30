package cloud

import (
    "context"
    "errors"
    "reflect"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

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
        Product:    ptr("standard"),
        Continuous: ptr(true),
        Pool:       []string{"RTX 4090<=2.6", "RTX 4090D<=2.2"},
        AutoDL:     AutoDLProfile{Image: ptr("base-img")},
    })
    if err != nil {
        t.Fatal(err)
    }
    if err := ValidateAcquisition(cont, "session"); err != nil {
        t.Fatalf("continuous fully-capped pool rejected: %v", err)
    }
    // Uncapped tier in pool still requires global MaxComputeHourlyPrice in continuous mode.
    uncapped, err := Resolve(Ceiling{}, Profile{
        Product:    ptr("standard"),
        Continuous: ptr(true),
        Pool:       []string{"RTX 4090", "RTX 4090D<=2.2"},
        AutoDL:     AutoDLProfile{Image: ptr("base-img")},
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

func TestContinuousPollJitterAndNoRescan(t *testing.T) {
    base := 2 * time.Second
    minBound := time.Duration(float64(base) * 0.75)
    maxBound := time.Duration(float64(base) * 1.25)
    sawBelow, sawAbove := false, false
    for i := 0; i < 200; i++ {
        d := pollDelay(base, 0, nil, true)
        if d < minBound || d > maxBound {
            t.Fatalf("jitter out of ±25%% bounds: %v (want [%v, %v])", d, minBound, maxBound)
        }
        if d < base {
            sawBelow = true
        }
        if d > base {
            sawAbove = true
        }
    }
    if !sawBelow || !sawAbove {
        t.Fatalf("expected symmetric ±25%% jitter around %v (below=%v above=%v)", base, sawBelow, sawAbove)
    }
    if d := pollDelay(2*time.Second, 0, &APIError{RetryAfter: 15 * time.Second}, true); d < 15*time.Second {
        t.Fatalf("ignored Retry-After in continuous mode: %v", d)
    }

    // Verify continuous sniping does 1 search per attempt (no redundant rescan) and retries on NoStock & OFFER_CHANGED.
    p := &fakeStock{fakeProvider: &fakeProvider{}}
    s, in := serviceFixture(t, p)
    in.Plan.Continuous = true
    in.Plan.PollInterval = "1s"
    in.Plan.Requirements.MaxComputeHourlyPrice = &Money{Amount: "3.00", Currency: "CNY"}
    waits := 0
    s.Wait = func(context.Context, time.Duration) error { waits++; return nil }
    p.create = func() (Ref, error) {
        switch p.creates {
        case 1:
            return Ref{}, &APIError{Code: "NO_STOCK", NoStock: true}
        case 2:
            return Ref{}, &APIError{Code: "OFFER_CHANGED", BeforeMutation: true}
        default:
            return Ref{Provider: "autodl", Product: "pro", Account: "demo", ID: "sniped"}, nil
        }
    }
    r, err := s.Acquire(context.Background(), in, nil)
    if err != nil || r.Instance == nil || r.Instance.ID != "sniped" || p.searches != 3 || p.creates != 3 || waits != 2 {
        t.Fatalf("unexpected sniping trace: r=%+v err=%v searches=%d creates=%d waits=%d", r, err, p.searches, p.creates, waits)
    }
}

type lifecycleProvider struct {
    *fakeProvider
    status     string
    getErr     error
    startErr   error
    releaseErr error
    noGPUCalls int
    releases   int
}

func (p *lifecycleProvider) Get(_ context.Context, r Ref) (Instance, error) {
    if p.getErr != nil {
        return Instance{}, p.getErr
    }
    return Instance{Ref: r, Status: p.status}, nil
}
func (p *lifecycleProvider) Start(context.Context, Ref) error {
    p.starts++
    return p.startErr
}
func (p *lifecycleProvider) StartWithOptions(_ context.Context, _ Ref, opts StartOptions) error {
    if opts.NoGPU {
        p.noGPUCalls++
    }
    return p.startErr
}
func (p *lifecycleProvider) Release(context.Context, Ref) error {
    p.releases++
    return p.releaseErr
}

func TestPowerWithNoGPUAndNoStockCode(t *testing.T) {
    p := &lifecycleProvider{fakeProvider: &fakeProvider{}, status: "stopped"}
    s, in := serviceFixture(t, p)
    b := Binding{Ref: Ref{Provider: "autodl", Product: "standard", Account: "demo", ID: "inst-1"}, Settings: in.Settings}
    b.Settings.Credential.Mode = "session"

    // NoGPU start calls StartWithOptions.
    r, err := s.PowerWith(context.Background(), PowerInput{Binding: b, On: true, NoGPU: true})
    if err != nil || r.Status != "accepted" || p.noGPUCalls != 1 || p.starts != 0 {
        t.Fatalf("unexpected no-gpu start: r=%+v err=%v noGPU=%d starts=%d", r, err, p.noGPUCalls, p.starts)
    }
    // NoGPU on stop is rejected without side effects.
    if _, err := s.PowerWith(context.Background(), PowerInput{Binding: b, On: false, NoGPU: true}); errorCode(err) != "BAD_CONFIG" {
        t.Fatalf("expected BAD_CONFIG for stop --no-gpu, got %v", err)
    }
    // Normal start hitting NO_STOCK returns fault code NO_STOCK and records no_stock receipt.
    p.startErr = &APIError{Code: "NO_STOCK", NoStock: true}
    r, err = s.PowerWith(context.Background(), PowerInput{Binding: b, On: true})
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "NO_STOCK" || r.Status != "no_stock" {
        t.Fatalf("expected NO_STOCK fault and no_stock receipt, got r=%+v err=%v", r, err)
    }
}

func TestReleaseWriteAheadReceiptAndReconcile(t *testing.T) {
    p := &lifecycleProvider{fakeProvider: &fakeProvider{}, status: "stopped"}
    s, in := serviceFixture(t, p)
    b := Binding{Ref: Ref{Provider: "autodl", Product: "pro", Account: "demo", ID: "inst-rel"}, Settings: in.Settings}

    // Verify write-ahead intent receipt exists BEFORE provider Release returns.
    checkedIntent := false
    p.releaseErr = &APIError{Code: "TRANSPORT", Unconfirmed: true}
    r, err := s.Release(context.Background(), b)
    if errorCode(err) != "CLOUD_UNCONFIRMED" || r.Operation != "release" || r.Status != "uncertain" || p.releases != 1 {
        t.Fatalf("unexpected uncertain release: r=%+v err=%v releases=%d", r, err, p.releases)
    }
    // Pending uncertain release blocks another release on the same instance.
    if _, err := s.Release(context.Background(), b); blockingRequestID(err) != r.ID || p.releases != 1 {
        t.Fatalf("allowed replay over uncertain release: err=%v releases=%d", err, p.releases)
    }
    // Reconcile stays unconfirmed while instance still exists.
    if _, err := s.Reconcile(context.Background(), r.ID, "", false); errorCode(err) != "CLOUD_UNCONFIRMED" {
        t.Fatalf("expected CLOUD_UNCONFIRMED while instance still exists, got %v", err)
    }
    // Once provider reports INSTANCE_NOT_FOUND, Reconcile marks release completed.
    p.getErr = &APIError{Code: "INSTANCE_NOT_FOUND"}
    reconciled, err := s.Reconcile(context.Background(), r.ID, "", false)
    if err != nil || reconciled.Status != "completed" {
        t.Fatalf("expected completed reconciled release, got r=%+v err=%v", reconciled, err)
    }

    // Happy-path release transitions intent -> completed.
    b2 := Binding{Ref: Ref{Provider: "autodl", Product: "pro", Account: "demo", ID: "inst-ok"}, Settings: in.Settings}
    p2 := &releaseCheckProvider{
        fakeProvider: &fakeProvider{},
        onRelease: func() {
            rows, err := s.Receipts.List()
            if err != nil {
                t.Fatal(err)
            }
            for _, row := range rows {
                if row.Operation == "release" && row.Instance != nil && row.Instance.ID == "inst-ok" && row.Status == "intent" {
                    checkedIntent = true
                }
            }
        },
    }
    s.Open = func(context.Context, string, Account, string) (Provider, error) { return p2, nil }
    r2, err := s.Release(context.Background(), b2)
    if err != nil || !checkedIntent || r2.Operation != "release" || r2.Status != "completed" {
        t.Fatalf("happy-path release failed: r=%+v err=%v checkedIntent=%v", r2, err, checkedIntent)
    }
}

type releaseCheckProvider struct {
    *fakeProvider
    onRelease func()
}

func (p *releaseCheckProvider) Release(context.Context, Ref) error {
    if p.onRelease != nil {
        p.onRelease()
    }
    return nil
}

func TestAuthenticationUpdateSessionPersistsToken(t *testing.T) {
    a, keyring, _, session := testAuthentication()
    ctx := context.Background()
    acc, err := a.Save(ctx, session, nil, "keyring", true)
    if err != nil {
        t.Fatal(err)
    }
    refreshed := session
    refreshed.Token = "brand-new-token"
    if err := a.UpdateSession(ctx, acc, refreshed); err != nil {
        t.Fatal(err)
    }
    got, err := a.Read(ctx, acc.Credential)
    if err != nil || got.Token != "brand-new-token" || got.Digest != session.Digest || len(keyring.values) != 1 {
        t.Fatalf("unexpected updated session: got=%+v err=%v keys=%d", got, err, len(keyring.values))
    }
}

func TestFiniteWaitAcquireRetriesBeforeMutationFailures(t *testing.T) {
    p := &fakeStock{fakeProvider: &fakeProvider{}}
    s, in := serviceFixture(t, p)
    in.Plan.Continuous = false
    in.Plan.WaitTimeout = "1m"
    in.Plan.PollInterval = "1s"
    in.Plan.Requirements.MaxComputeHourlyPrice = &Money{Amount: "3.00", Currency: "CNY"}
    waits := 0
    s.Wait = func(context.Context, time.Duration) error { waits++; return nil }
    p.create = func() (Ref, error) {
        switch p.creates {
        case 1:
            return Ref{}, &APIError{Code: "OFFER_CHANGED", BeforeMutation: true}
        case 2:
            return Ref{}, &APIError{Code: "TRANSPORT", Transient: true, BeforeMutation: true}
        default:
            return Ref{Provider: "autodl", Product: "pro", Account: "demo", ID: "finite-ok"}, nil
        }
    }
    r, err := s.Acquire(context.Background(), in, nil)
    if err != nil || r.Status != "created" || r.Instance == nil || r.Instance.ID != "finite-ok" || p.creates != 3 || waits != 2 {
        t.Fatalf("finite wait failed to retry BeforeMutation errors: r=%+v err=%v creates=%d waits=%d", r, err, p.creates, waits)
    }
}

func TestReconcileNoInstanceUnblocksUncertainPowerAndRelease(t *testing.T) {
    p := &lifecycleProvider{fakeProvider: &fakeProvider{}, status: "running"}
    s, in := serviceFixture(t, p)
    b := Binding{Ref: Ref{Provider: "autodl", Product: "pro", Account: "demo", ID: "inst-unblock"}, Settings: in.Settings}

    // 1. Uncertain release while instance is still running can be cleared with noInstance=true -> not_applied.
    p.releaseErr = &APIError{Code: "TRANSPORT", Unconfirmed: true}
    r, err := s.Release(context.Background(), b)
    if errorCode(err) != "CLOUD_UNCONFIRMED" || r.Status != "uncertain" {
        t.Fatalf("expected uncertain release: r=%+v err=%v", r, err)
    }
    cleared, err := s.Reconcile(context.Background(), r.ID, "", true)
    if err != nil || cleared.Status != "not_applied" {
        t.Fatalf("expected not_applied on release reconcile --no-instance: r=%+v err=%v", cleared, err)
    }
    // Instance is now unblocked for subsequent operations.
    p.releaseErr = nil

    // 2. Uncertain start while instance is still stopped can be cleared with noInstance=true -> not_applied,
    //    but rejected if instance is starting/running.
    p.status = "stopped"
    p.startErr = &APIError{Code: "TRANSPORT", Unconfirmed: true}
    rStart, err := s.PowerWith(context.Background(), PowerInput{Binding: b, On: true})
    if errorCode(err) != "CLOUD_UNCONFIRMED" || rStart.Status != "uncertain" {
        t.Fatalf("expected uncertain start: r=%+v err=%v", rStart, err)
    }
    p.status = "starting"
    if _, err := s.Reconcile(context.Background(), rStart.ID, "", true); errorCode(err) != "CLOUD_UNCONFIRMED" {
        t.Fatalf("should not mark start not_applied while starting: %v", err)
    }
    p.status = "stopped"
    clearedStart, err := s.Reconcile(context.Background(), rStart.ID, "", true)
    if err != nil || clearedStart.Status != "not_applied" {
        t.Fatalf("expected start not_applied when stopped: r=%+v err=%v", clearedStart, err)
    }

    // 3. Uncertain stop while instance is still running can be cleared with noInstance=true -> not_applied.
    p.status = "running"
    stopReceipt, err := s.Receipts.New(Receipt{
        Operation: "stop", Account: b.Ref.Account, Settings: b.Settings,
        CreatedAt: time.Now().UTC(), Deadline: time.Now().UTC(), Status: "uncertain", Attempts: 1, Instance: &b.Ref,
    })
    if err != nil || s.Receipts.Save(stopReceipt) != nil {
        t.Fatal(err)
    }
    clearedStop, err := s.Reconcile(context.Background(), stopReceipt.ID, "", true)
    if err != nil || clearedStop.Status != "not_applied" {
        t.Fatalf("expected stop not_applied when running: r=%+v err=%v", clearedStop, err)
    }
}

func TestReceiptsPruneSettledOnlyAndPreservePending(t *testing.T) {
    oldThreshold, oldTarget := receiptPruneThreshold, receiptPruneTarget
    receiptPruneThreshold, receiptPruneTarget = 5, 3
    defer func() {
        receiptPruneThreshold, receiptPruneTarget = oldThreshold, oldTarget
    }()
    s, in := serviceFixture(t, &fakeProvider{})
    base := time.Now().UTC().Add(-time.Hour)
    // Save one pending uncertain receipt at the oldest timestamp.
    pending, err := s.Receipts.New(Receipt{
        Operation: "acquire", Account: in.Account, Settings: in.Settings, Target: "pending-gpu",
        Plan: in.Plan, CreatedAt: base, Deadline: base, Status: "uncertain",
    })
    if err != nil || s.Receipts.Save(pending) != nil {
        t.Fatal(err)
    }
    // A released acquisition is settled and can also be pruned.
    var releasedID string
    for i := 1; i <= 6; i++ {
        r, err := s.Receipts.New(Receipt{
            Operation: "acquire", Account: in.Account, Settings: in.Settings, Target: "done-gpu",
            Plan: in.Plan, CreatedAt: base.Add(time.Duration(i) * time.Second), Deadline: base.Add(time.Duration(i) * time.Second),
            Status: "not_created",
        })
        if err != nil {
            t.Fatal(err)
        }
        if i == 1 {
            r.Status = "released"
            r.Instance = &Ref{Provider: in.Settings.Provider, Product: in.Plan.Product, Account: in.Account, ID: "released"}
            releasedID = r.ID
        }
        if err := s.Receipts.Save(r); err != nil {
            t.Fatal(err)
        }
    }
    rows, err := s.Receipts.List()
    if err != nil {
        t.Fatal(err)
    }
    if len(rows) > 5 {
        t.Fatalf("expected settled receipts to be pruned, got %d rows", len(rows))
    }
    foundPending := false
    for _, row := range rows {
        if row.ID == releasedID {
            t.Fatal("pruning kept the oldest settled released receipt")
        }
        if row.ID == pending.ID {
            foundPending = true
        }
    }
    if !foundPending {
        t.Fatalf("pruning deleted pending uncertain receipt %s", pending.ID)
    }
}

func TestObservationKeyTracksStorageImageAndDriverMetadata(t *testing.T) {
    yes := true
    base := SearchResult{Matches: []Offer{{
        ID: "m1", Model: "RTX 4090", GPUCount: 1, Available: &yes,
        ComputeHourlyPrice: &Money{Amount: "2.00", Currency: "CNY"},
        StorageDailyPrice:  &Money{Amount: "0.50", Currency: "CNY"},
        ImageAvailable:     &yes,
        Architecture:       "x86",
        Driver:             "550.54",
        HighestCUDA:        "12.4",
    }}}
    k0 := observationKey(base)
    variants := []func(*Offer){
        func(o *Offer) { o.StorageDailyPrice = &Money{Amount: "0.80", Currency: "CNY"} },
        func(o *Offer) { no := false; o.ImageAvailable = &no },
        func(o *Offer) { o.Architecture = "arm" },
        func(o *Offer) { o.Driver = "560.00" },
        func(o *Offer) { o.HighestCUDA = "12.8" },
    }
    for i, mutate := range variants {
        copyRes := SearchResult{Matches: append([]Offer{}, base.Matches...)}
        mutate(&copyRes.Matches[0])
        if observationKey(copyRes) == k0 {
            t.Fatalf("variant %d produced identical observationKey", i)
        }
    }
}
