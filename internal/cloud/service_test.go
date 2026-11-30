package cloud

import (
    "context"
    "encoding/json"
    "errors"
    "os"
    "path/filepath"
    "sync"
    "sync/atomic"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

type fakeProvider struct {
    creates int
    gets    int
    starts  int
    create  func() (Ref, error)
}

func (p *fakeProvider) List(context.Context, int) (Page, error) { return Page{}, nil }
func (p *fakeProvider) Get(_ context.Context, r Ref) (Instance, error) {
    p.gets++
    return Instance{Ref: r, Status: "running"}, nil
}
func (p *fakeProvider) Connection(context.Context, Ref) (Connection, error) { return Connection{}, nil }
func (p *fakeProvider) Create(context.Context, Plan, *Offer) (Ref, error) {
    p.creates++
    if p.create != nil {
        return p.create()
    }
    return Ref{Provider: "autodl", Product: "pro", Account: "demo", ID: "pro-created"}, nil
}
func (p *fakeProvider) Start(context.Context, Ref) error { p.starts++; return nil }
func (p *fakeProvider) Stop(context.Context, Ref) error  { return nil }

type fakeStock struct {
    *fakeProvider
    searches int
    search   func(int) (InventoryPage, error)
}

func (p *fakeStock) Search(_ context.Context, _ Plan, _, offset int) (InventoryPage, error) {
    if offset > 0 {
        return InventoryPage{}, &APIError{Code: "UNSUPPORTED_CAPABILITY"}
    }
    p.searches++
    if p.search != nil {
        return p.search(p.searches)
    }
    return InventoryPage{Offers: []Offer{{ID: "machine", GPUCount: 1, Available: ptr(true), ComputeHourlyPrice: &Money{Amount: "1.99", Currency: "CNY"}}}, Examined: 1, Complete: true}, nil
}

func serviceFixture(t *testing.T, p Provider) (*Service, AcquireInput) {
    t.Helper()
    plan, _ := Resolve(Ceiling{}, Profile{AutoDL: AutoDLProfile{Image: ptr("image-fixture"), GPUSpecUUID: ptr("spec"), CUDAFrom: ptr(118)}})
    plan.Product = "pro"
    return &Service{Open: func(context.Context, string, Account, string) (Provider, error) { return p, nil }, Receipts: Receipts{Dir: filepath.Join(t.TempDir(), "cloud")}}, AcquireInput{Account: "demo", Settings: Account{Provider: "autodl", DefaultProduct: "pro", Credential: CredentialRef{Mode: "developer", Env: "TEST_TOKEN"}}, Target: "gpu", RemoteBase: "~/projects", Plan: plan, Limit: 100, AllowUnquoted: true}
}

func errorCode(err error) string {
    var f *fault.Error
    if errors.As(err, &f) {
        return f.Code
    }
    return ""
}

func blockingRequestID(err error) string {
    var f *fault.Error
    if errors.As(err, &f) && f.Code == "CLOUD_UNCONFIRMED" {
        id, _ := f.Params["BlockingRequestID"].(string)
        return id
    }
    return ""
}

func TestAcquireIntentBeforeChargeAndUnknownNeverReplays(t *testing.T) {
    for _, cause := range []error{&APIError{Code: "TRANSPORT", Unconfirmed: true}, &APIError{Code: "INVALID_RESPONSE", HTTPStatus: 500, Unconfirmed: true}, context.Canceled} {
        p := &fakeProvider{}
        s, in := serviceFixture(t, p)
        p.create = func() (Ref, error) {
            rows, err := s.Receipts.List()
            if err != nil || len(rows) != 1 || rows[0].Status != "intent" || rows[0].Attempts != 1 {
                t.Fatal(rows, err)
            }
            return Ref{}, cause
        }
        r, err := s.Acquire(context.Background(), in, nil)
        if errorCode(err) != "CLOUD_UNCONFIRMED" || p.creates != 1 || r.Status != "uncertain" {
            t.Fatal(r, err, p.creates)
        }
        // Neither a new alias nor a second command may evade the account guard.
        in.Target = "replacement"
        if _, err := s.Acquire(context.Background(), in, nil); blockingRequestID(err) != r.ID || p.creates != 1 {
            t.Fatal(err, p.creates)
        }
        saved, err := s.Receipts.Load(r.ID)
        if err != nil || saved.Status != "uncertain" {
            t.Fatal(saved, err)
        }
        reconciled, err := s.Reconcile(context.Background(), r.ID, "pro-known", false)
        if err != nil || reconciled.Status != "created" || reconciled.Instance.ID != "pro-known" || p.creates != 1 {
            t.Fatal(reconciled, err)
        }
    }
}

func TestAcquireRetriesOnlyConfirmedNoStock(t *testing.T) {
    p := &fakeProvider{}
    s, in := serviceFixture(t, p)
    in.Plan.WaitTimeout = "1m"
    waits := 0
    s.Wait = func(_ context.Context, d time.Duration) error {
        waits++
        if d < 35*time.Second {
            t.Fatal("ignored no-stock Retry-After", d)
        }
        return nil
    }
    p.create = func() (Ref, error) {
        if p.creates == 1 {
            return Ref{}, &APIError{Code: "NO_STOCK", NoStock: true, RetryAfter: 35 * time.Second}
        }
        return Ref{Provider: "autodl", Product: "pro", Account: "demo", ID: "pro-only-one"}, nil
    }
    r, err := s.Acquire(context.Background(), in, nil)
    if err != nil || r.Instance.ID != "pro-only-one" || r.Attempts != 2 || p.creates != 2 || waits != 1 {
        t.Fatal(r, err, p.creates, waits)
    }
    if err := s.MarkReady(context.Background(), r.ID, *r.Instance); err != nil {
        t.Fatal(err)
    }
    saved, _ := s.Receipts.Load(r.ID)
    if saved.Status != "ready" {
        t.Fatal(saved)
    }
}

func TestProPriceAndUnknownHardwareRejectBeforeCharge(t *testing.T) {
    p := &fakeProvider{}
    s, in := serviceFixture(t, p)
    cap, _ := ParseMoney("2.50", "CNY")
    in.Plan.Requirements.MaxComputeHourlyPrice = &cap
    if _, err := s.Acquire(context.Background(), in, nil); errorCode(err) != "PRICE_UNVERIFIABLE" || p.creates != 0 {
        t.Fatal(err)
    }
    in.Plan.Requirements.MaxComputeHourlyPrice = nil
    in.Plan.Requirements.MaxStorageDailyPrice = &cap
    if _, err := s.Acquire(context.Background(), in, nil); errorCode(err) != "PRICE_UNVERIFIABLE" || p.creates != 0 {
        t.Fatal(err)
    }
    in.Plan.Requirements.MaxStorageDailyPrice = nil
    in.Plan.Requirements.MinGPUMemoryGiB = 24
    if _, err := s.Acquire(context.Background(), in, nil); err == nil || p.creates != 0 {
        t.Fatal(err)
    }
    in.Plan.Requirements.MinGPUMemoryGiB = 0
    in.AllowUnquoted = false
    if _, err := s.Acquire(context.Background(), in, nil); errorCode(err) != "BAD_CONFIG" || p.creates != 0 {
        t.Fatal(err)
    }
}

func TestCloudReleaseSettlesOnlyMatchingCreatedAcquisitions(t *testing.T) {
    ctx := t.Context()
    p := &lifecycleProvider{fakeProvider: &fakeProvider{}}
    s, in := serviceFixture(t, p)
    in.Replace = true
    acquired, err := s.Acquire(ctx, in, nil)
    if err != nil || acquired.Status != "created" || acquired.Instance == nil || !acquired.Replace {
        t.Fatal(acquired, err)
    }
    ref := *acquired.Instance
    for _, otherRef := range []Ref{
        {Provider: ref.Provider, Product: "standard", Account: ref.Account, ID: ref.ID},
        {Provider: ref.Provider, Product: ref.Product, Account: "other", ID: ref.ID},
        {Provider: ref.Provider, Product: ref.Product, Account: ref.Account, ID: "other-id"},
    } {
        other := acquired
        other.Account, other.Plan.Product, other.Instance, other.Target = otherRef.Account, otherRef.Product, &otherRef, "other-gpu"
        other, err := s.Receipts.New(other)
        if err != nil {
            t.Fatal(err)
        }
        if err := s.Receipts.Save(other); err != nil {
            t.Fatal(err)
        }
    }
    b := Binding{Ref: ref, Settings: in.Settings}
    released, err := s.Release(ctx, b)
    if err != nil || released.Status != "completed" || p.releases != 1 {
        t.Fatal(released, err, p.releases)
    }
    rows, err := s.Receipts.List()
    if err != nil || len(rows) != 5 {
        t.Fatal(rows, err)
    }
    for _, r := range rows {
        if r.Operation != "acquire" {
            continue
        }
        want := "created"
        if r.ID == acquired.ID {
            want = "released"
        }
        if r.Status != want || !r.Replace {
            t.Fatalf("request %s: got status=%q replace=%v, want %q and original replace", r.ID, r.Status, r.Replace, want)
        }
    }
    p.create = func() (Ref, error) {
        ref.ID = "replacement"
        return ref, nil
    }
    if next, err := s.Acquire(ctx, in, nil); err != nil || next.Instance == nil || next.Instance.ID != "replacement" || p.creates != 2 {
        t.Fatal("released receipt still blocks its alias", next, err, p.creates)
    }
}

func TestCloudReconcileCreatedAcquisitionChecksTheFrozenInstance(t *testing.T) {
    for _, gone := range []string{"INSTANCE_NOT_FOUND", "released"} {
        t.Run(gone, func(t *testing.T) {
            ctx := t.Context()
            p := &lifecycleProvider{fakeProvider: &fakeProvider{}, status: "stopped"}
            s, in := serviceFixture(t, p)
            r, err := s.Acquire(ctx, in, nil)
            if err != nil || r.Instance == nil {
                t.Fatal(r, err)
            }
            if _, err := s.Reconcile(ctx, r.ID, "different", false); errorCode(err) != "BAD_CONFIG" {
                t.Fatal("allowed reconciliation to switch instance", err)
            }
            if _, err := s.Reconcile(ctx, r.ID, "", true); errorCode(err) != "BAD_CONFIG" {
                t.Fatal("allowed manual absence for an identified instance", err)
            }
            if live, err := s.Reconcile(ctx, r.ID, r.Instance.ID, false); err != nil || live.Status != "created" || live.Instance == nil || *live.Instance != *r.Instance {
                t.Fatal(live, err)
            }
            if _, err := s.Acquire(ctx, in, nil); blockingRequestID(err) != r.ID || p.creates != 1 {
                t.Fatal("live, unbound instance no longer blocks its alias", err, p.creates)
            }
            p.getErr = &APIError{Code: "TRANSPORT", Transient: true}
            if observed, err := s.Reconcile(ctx, r.ID, "", false); err == nil || observed.Status != "created" {
                t.Fatal("transport failure was treated as confirmed absence", observed, err)
            }
            p.getErr = nil
            p.status = gone
            if gone == "INSTANCE_NOT_FOUND" {
                p.getErr = &APIError{Code: gone}
            }
            settled, err := s.Reconcile(ctx, r.ID, "", false)
            if err != nil || settled.Status != "released" || settled.Instance == nil || *settled.Instance != *r.Instance {
                t.Fatal(settled, err)
            }
            if saved, err := s.Receipts.Load(r.ID); err != nil || saved.Status != "released" || p.creates != 1 || p.releases != 0 {
                t.Fatal(saved, err, p.creates, p.releases)
            }
        })
    }
}

func TestFreshInventoryCannotBroadenOrIgnorePriceChange(t *testing.T) {
    p := &fakeStock{fakeProvider: &fakeProvider{}}
    s, in := serviceFixture(t, p)
    in.Plan.Product = "standard"
    in.Settings.Credential.Mode = "session"
    in.Plan.AutoDL.GPUSpecUUID = ""
    in.Plan.AutoDL.CUDAFrom = 0
    in.Plan.Requirements.MaxComputeHourlyPrice = &Money{Amount: "2.00", Currency: "CNY"}
    p.search = func(int) (InventoryPage, error) {
        return InventoryPage{Offers: []Offer{{ID: "same", GPUCount: 1, Available: ptr(true), ComputeHourlyPrice: &Money{Amount: "1.50", Currency: "CNY"}}}, Complete: true}, nil
    }
    p.create = func() (Ref, error) {
        // Pre-create quote observes price rose above budget before mutation.
        return Ref{}, &APIError{Code: "OFFER_CHANGED", BeforeMutation: true}
    }
    if _, err := s.Acquire(context.Background(), in, nil); errorCode(err) != "NO_MATCH" || p.creates != 1 || p.searches != 1 {
        t.Fatal(err, p.creates, p.searches)
    }
}

func TestWatchIsReadOnlyQuietAndCancellable(t *testing.T) {
    p := &fakeStock{fakeProvider: &fakeProvider{}}
    s, in := serviceFixture(t, p)
    in.Plan.WaitTimeout = "1m"
    ctx, cancel := context.WithCancel(context.Background())
    defer cancel()
    waits, events := 0, 0
    s.Wait = func(context.Context, time.Duration) error {
        waits++
        if waits == 3 {
            cancel()
            return ctx.Err()
        }
        return nil
    }
    _, err := s.Watch(ctx, p, in.Plan, 100, func(e Event) error {
        events++
        if e.Type != "change" {
            t.Fatal(e)
        }
        return nil
    })
    if !errors.Is(err, context.Canceled) || events != 1 || p.creates != 0 || p.searches != 3 {
        t.Fatal(err, events, p)
    }
    if _, err := os.Stat(s.Receipts.Dir); !os.IsNotExist(err) {
        t.Fatal("watch wrote local mutation state", err)
    }
}

func TestBackoffHonorsRetryAfter(t *testing.T) {
    for i := 0; i < 5; i++ {
        if d := backoff(10*time.Minute, i, nil); d < 10*time.Minute {
            t.Fatal("polled faster than configured minimum", d)
        }
    }
    for i := 0; i < 5; i++ {
        if d := backoff(10*time.Second, i, &APIError{RetryAfter: 4 * time.Minute}); d < 4*time.Minute {
            t.Fatal(d)
        }
    }
}

func TestConcurrentAcquireHasOneOwner(t *testing.T) {
    entered, release := make(chan struct{}), make(chan struct{})
    p := &fakeProvider{}
    s, in := serviceFixture(t, p)
    var creates atomic.Int32
    p.create = func() (Ref, error) {
        creates.Add(1)
        close(entered)
        <-release
        return Ref{}, &APIError{Code: "TRANSPORT", Unconfirmed: true}
    }
    done := make(chan error, 1)
    go func() { _, err := s.Acquire(context.Background(), in, nil); done <- err }()
    <-entered
    _, err := s.Acquire(context.Background(), in, nil)
    if errorCode(err) != "CLOUD_BUSY" || creates.Load() != 1 {
        t.Fatal(err, creates.Load())
    }
    close(release)
    <-done
}

type pollingStock struct {
    Provider
    search func(context.Context) (InventoryPage, error)
}

func (p pollingStock) Search(ctx context.Context, _ Plan, _, _ int) (InventoryPage, error) {
    return p.search(ctx)
}

func TestConcurrentAcquirePollsDifferentAliasesWithoutOwningTheAccount(t *testing.T) {
    ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
    var wg sync.WaitGroup
    defer func() { cancel(); wg.Wait() }()
    searching, sleeping := make(chan struct{}, 2), make(chan struct{}, 2)
    finishSearch := make(chan struct{})
    p := pollingStock{Provider: &fakeProvider{}, search: func(ctx context.Context) (InventoryPage, error) {
        select {
        case searching <- struct{}{}:
        case <-ctx.Done():
            return InventoryPage{}, ctx.Err()
        }
        select {
        case <-finishSearch:
            return InventoryPage{Complete: true}, nil
        case <-ctx.Done():
            return InventoryPage{}, ctx.Err()
        }
    }}
    s, in := serviceFixture(t, p)
    s.Wait = func(ctx context.Context, _ time.Duration) error {
        sleeping <- struct{}{}
        <-ctx.Done()
        return ctx.Err()
    }
    in.Plan.WaitTimeout = "1m"
    in.Target = "gpu-a"
    done := make(chan error, 2)
    start := func(in AcquireInput) {
        wg.Go(func() { _, err := s.Acquire(ctx, in, nil); done <- err })
    }
    entered := func(stage string, event <-chan struct{}) {
        t.Helper()
        select {
        case <-event:
        case err := <-done:
            t.Fatalf("acquisition returned before %s: %v", stage, err)
        case <-ctx.Done():
            t.Fatalf("acquisition did not reach %s: %v", stage, ctx.Err())
        }
    }
    other := in
    other.Target = "gpu-b"
    start(in)
    start(other)
    entered("first provider search", searching)
    entered("second provider search", searching)
    for _, account := range []string{in.Account, "another-account"} {
        same := in
        same.Account = account
        if _, err := s.Acquire(ctx, same, nil); errorCode(err) != "CLOUD_BUSY" {
            t.Fatalf("same alias admitted for account %s: %v", account, err)
        }
    }
    close(finishSearch)
    entered("first poll delay", sleeping)
    entered("second poll delay", sleeping)
    if err := s.Receipts.Lock(ctx, "allocate-"+in.Account, func() error { return nil }); err != nil {
        t.Fatal("poll delay held the allocation lock", err)
    }
    cancel()
    for range 2 {
        if err := <-done; !errors.Is(err, context.Canceled) {
            t.Fatal("poll did not stop on cancellation", err)
        }
    }
}

func TestAcquireRechecksAccountConflictsAfterSearch(t *testing.T) {
    ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
    var wg sync.WaitGroup
    defer func() { cancel(); wg.Wait() }()
    started, proceed := make(chan struct{}), make(chan struct{})
    var searches atomic.Int32
    provider := &fakeProvider{create: func() (Ref, error) {
        return Ref{}, &APIError{Code: "TRANSPORT", Unconfirmed: true}
    }}
    p := pollingStock{Provider: provider, search: func(ctx context.Context) (InventoryPage, error) {
        if searches.Add(1) == 1 {
            close(started)
            select {
            case <-proceed:
            case <-ctx.Done():
                return InventoryPage{}, ctx.Err()
            }
        }
        return InventoryPage{Complete: true, Offers: []Offer{{ID: "machine", GPUCount: 1, Available: ptr(true)}}}, nil
    }}
    s, in := serviceFixture(t, p)
    type outcome struct {
        Receipt
        err error
    }
    done := make(chan outcome, 1)
    wg.Go(func() { r, err := s.Acquire(ctx, in, nil); done <- outcome{r, err} })
    select {
    case <-started:
    case <-ctx.Done():
        t.Fatal("first search did not start", ctx.Err())
    }
    other := in
    other.Target = "gpu-b"
    pending, err := s.Acquire(ctx, other, nil)
    close(proceed)
    if pending.ID == "" || pending.Status != "uncertain" || errorCode(err) != "CLOUD_UNCONFIRMED" {
        t.Fatal(pending, err)
    }
    got := <-done
    if blockingRequestID(got.err) != pending.ID || got.Attempts != 0 || provider.creates != 1 {
        t.Fatal("the later receipt did not fence the first purchase", got, provider.creates)
    }
}

func TestReceiptUnknownFormatIsPreserved(t *testing.T) {
    s, in := serviceFixture(t, &fakeProvider{})
    r, err := s.Acquire(context.Background(), in, nil)
    if err != nil {
        t.Fatal(err)
    }
    data, err := s.Receipts.store().Load(context.Background(), r.ID)
    if err != nil {
        t.Fatal(err)
    }
    var raw map[string]any
    _ = json.Unmarshal(data, &raw)
    raw["format_version"] = 999
    changed, _ := json.Marshal(raw)
    if err := s.Receipts.store().Save(context.Background(), r.ID, r.CreatedAt.Format(time.RFC3339Nano), changed); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Receipts.Load(r.ID); err == nil {
        t.Fatal("accepted unknown receipt format")
    }

}

func TestUncertainAcquisitionDoesNotPreventStoppingExistingInstance(t *testing.T) {
    p := &fakeProvider{}
    s, in := serviceFixture(t, p)
    p.create = func() (Ref, error) { return Ref{}, &APIError{Code: "TRANSPORT", Unconfirmed: true} }
    if _, err := s.Acquire(context.Background(), in, nil); errorCode(err) != "CLOUD_UNCONFIRMED" {
        t.Fatal(err)
    }
    b := Binding{Ref: Ref{Provider: "autodl", Product: "pro", Account: "demo", ID: "pro-existing"}, Settings: in.Settings}
    r, err := s.PowerWith(context.Background(), PowerInput{Binding: b, On: false})
    if err != nil || r.Status != "accepted" || r.Instance.ID != "pro-existing" {
        t.Fatal(r, err)
    }
}

func TestWatchWithoutSuccessfulObservationFails(t *testing.T) {
    p := &fakeStock{fakeProvider: &fakeProvider{}, search: func(int) (InventoryPage, error) {
        return InventoryPage{}, &APIError{Code: "TRANSPORT", Transient: true}
    }}
    s, in := serviceFixture(t, p)
    in.Plan.WaitTimeout = "1m"
    s.Wait = func(context.Context, time.Duration) error { return context.DeadlineExceeded }
    if _, err := s.Watch(context.Background(), p, in.Plan, 100, nil); err == nil {
        t.Fatal("reported an empty successful watch without evidence")
    }
}

func TestReconcileAndPowerUseFrozenProductNotAccountDefault(t *testing.T) {
    p := &fakeProvider{create: func() (Ref, error) {
        return Ref{}, &APIError{Code: "TRANSPORT", Unconfirmed: true}
    }}
    s, in := serviceFixture(t, p)
    in.Settings.DefaultProduct = "standard"
    opened := 0
    s.Open = func(_ context.Context, _ string, a Account, product string) (Provider, error) {
        opened++
        if product != "pro" || a.DefaultProduct != "standard" || a.Credential.Mode != "developer" {
            t.Fatal("reinterpreted saved product or credential", a, product)
        }
        return p, nil
    }
    r, err := s.Acquire(context.Background(), in, nil)
    if errorCode(err) != "CLOUD_UNCONFIRMED" || r.Plan.Product != "pro" {
        t.Fatal(r, err)
    }
    reconciled, err := s.Reconcile(context.Background(), r.ID, "pro-kept", false)
    if err != nil || reconciled.Instance.Product != "pro" || reconciled.Settings.DefaultProduct != "standard" {
        t.Fatal(reconciled, err)
    }
    b := Binding{Ref: *reconciled.Instance, Settings: reconciled.Settings}
    result, err := s.PowerWith(context.Background(), PowerInput{Binding: b, On: false})
    if err != nil || result.Status != "accepted" || opened != 3 || p.creates != 1 {
        t.Fatal(result, err, opened, p.creates)
    }
    // A disagreement between the intent and a later resource observation may
    // not overwrite the valid receipt, even if it equals an account default.
    reconciled.Plan.Product = "standard"
    if err := s.Receipts.Save(reconciled); err == nil {
        t.Fatal("saved an intent/resource product mismatch")
    }
    saved, err := s.Receipts.Load(r.ID)
    if err != nil || saved.Plan.Product != "pro" {
        t.Fatal(saved, err)
    }
}

func TestAcquireRequiresASelectedProductBeforeSideEffects(t *testing.T) {
    s, in := serviceFixture(t, &fakeProvider{})
    in.Plan.Product = ""
    s.Open = func(context.Context, string, Account, string) (Provider, error) {
        t.Fatal("opened a provider before freezing the product")
        return nil, nil
    }
    if _, err := s.Acquire(context.Background(), in, nil); errorCode(err) != "BAD_CONFIG" {
        t.Fatal(err)
    }
    if _, err := os.Stat(s.Receipts.Dir); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("created state for an invalid request", err)
    }
}
