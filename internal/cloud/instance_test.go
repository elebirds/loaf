package cloud

import (
    "context"
    "errors"
    "testing"
    "time"
)

type instanceProvider struct {
    fakeProvider
    instance                              Instance
    price                                 *Money
    quote                                 DiskQuote
    readErr, sendErr                      error
    quoted, expanded, schedules, restarts int
    beforeSend                            func()
}

func (p *instanceProvider) Get(_ context.Context, ref Ref) (Instance, error) {
    p.gets++
    return p.instance, p.readErr
}
func (p *instanceProvider) StartPrice(context.Context, Ref) (*Money, error) {
    p.quoted++
    return p.price, nil
}
func (p *instanceProvider) Start(context.Context, Ref) error {
    p.starts++
    if p.beforeSend != nil {
        p.beforeSend()
    }
    return p.sendErr
}
func (p *instanceProvider) QuoteDisk(context.Context, Ref, int) (DiskQuote, error) {
    p.quoted++
    return p.quote, nil
}
func (p *instanceProvider) ExpandDisk(context.Context, DiskQuote) error {
    p.expanded++
    if p.beforeSend != nil {
        p.beforeSend()
    }
    return p.sendErr
}
func existingFixture(t *testing.T) (*Service, *instanceProvider, PowerInput) {
    ref := Ref{Provider: "autodl", Product: "standard", ID: "original", Account: "demo"}
    p := &instanceProvider{instance: Instance{Ref: ref, Status: "stopped", PayMode: "payg", GPUModel: "4090", GPUCount: 2, IdleGPUs: new(2), PaidDataDiskGB: new(50)}, price: &Money{Amount: "2.500", Currency: "CNY"}}
    p.quote = DiskQuote{Instance: ref, CurrentGB: 100, FreeGB: 50, TargetGB: 200, MaxIncreaseGB: 200, DailyPrice: Money{Amount: "0.99", Currency: "CNY"}}
    s, in := serviceFixture(t, p)
    in.Settings.Credential.Mode = "session"
    return s, p, PowerInput{Binding: Binding{Ref: ref, Settings: in.Settings}, On: true, WaitGPU: time.Hour, GPU: Requirements{GPUModels: []string{"4090"}, GPUCount: 2, MaxComputeHourlyPrice: &Money{Amount: "2.50", Currency: "CNY"}}}
}

func TestWaitGPUOnlyRetriesDefiniteRejection(t *testing.T) {
    s, p, in := existingFixture(t)
    p.instance.IdleGPUs = new(0)
    in.Wait = time.Minute
    var request string
    p.beforeSend = func() {
        rows, err := s.Receipts.List()
        if err != nil || len(rows) != 1 || rows[0].Status != "intent" || rows[0].Attempts != p.starts || *rows[0].Instance != in.Binding.Ref {
            t.Fatal(rows, err)
        }
        if p.starts == 1 {
            request = rows[0].ID
            p.sendErr = &APIError{Code: "NO_STOCK", NoStock: true, RetryAfter: time.Minute}
        } else {
            p.sendErr = nil
            p.instance.Status, p.instance.StartMode = "running", "gpu"
        }
    }
    var waits int
    s.Wait = func(ctx context.Context, d time.Duration) error {
        waits++
        switch waits {
        case 1:
            if p.starts != 0 || p.quoted != 0 {
                t.Fatal("tried to start with no idle GPUs")
            }
            p.instance.IdleGPUs = new(2)
        case 2:
            if d < time.Minute {
                t.Fatal("ignored Retry-After", d)
            }
        default:
            t.Fatal("extra wait")
        }
        return nil
    }
    r, err := s.PowerWith(t.Context(), in)
    if err != nil || r.ID != request || r.Status != "completed" || p.starts != 2 || p.quoted != 2 || waits != 2 || p.creates != 0 {
        t.Fatal(r, err)
    }
}

func TestWaitGPUGuardsAndTimeout(t *testing.T) {
    for _, tc := range []struct {
        name, code string
        mutate     func(*instanceProvider)
        attempts   int
    }{
        {"unknown", "CLOUD_UNCONFIRMED", func(p *instanceProvider) {
            p.sendErr = &APIError{Code: "TRANSPORT", Transient: true, Unconfirmed: true}
        }, 1},
        {"read failed", "CLOUD_FAILED", func(p *instanceProvider) { p.readErr = &APIError{Code: "TRANSPORT", Transient: true} }, 0},
        {"too expensive", "PRICE_LIMIT_EXCEEDED", func(p *instanceProvider) { p.price.Amount = "2.501" }, 0},
        {"no price", "PRICE_UNVERIFIABLE", func(p *instanceProvider) { p.price = nil }, 0},
        {"timeout", "NO_STOCK", func(p *instanceProvider) { p.instance.IdleGPUs = new(1) }, 0},
        {"changed", "INSTANCE_CHANGED", func(p *instanceProvider) { p.instance.GPUCount = 1 }, 0},
        {"no gpu", "GPU_MODE_UNCONFIRMED", func(p *instanceProvider) { p.instance.Status = "running"; p.instance.NoGPU = true }, 0},
        {"unknown mode", "GPU_MODE_UNCONFIRMED", func(p *instanceProvider) { p.instance.Status = "running" }, 0},
        {"released", "INSTANCE_RELEASED", func(p *instanceProvider) { p.instance.Status = "released" }, 0},
        {"not found", "INSTANCE_NOT_FOUND", func(p *instanceProvider) { p.readErr = &APIError{Code: "INSTANCE_NOT_FOUND"} }, 0},
        {"starting", "", func(p *instanceProvider) { p.instance.Status = "starting" }, 0},
        {"already up", "", func(p *instanceProvider) { p.instance.Status = "running"; p.instance.StartMode = "gpu" }, 0},
        {"accepted then disconnected", "CLOUD_UNCONFIRMED", func(p *instanceProvider) { p.beforeSend = func() { p.readErr = errors.New("lost connection") } }, 1},
    } {
        t.Run(tc.name, func(t *testing.T) {
            s, p, in := existingFixture(t)
            tc.mutate(p)
            if tc.name == "accepted then disconnected" {
                in.Wait = time.Minute
            }
            s.Wait = func(context.Context, time.Duration) error { return context.DeadlineExceeded }
            r, err := s.PowerWith(t.Context(), in)
            if errorCode(err) != tc.code || p.starts != tc.attempts || tc.code == "" && err != nil {
                t.Fatal(r, err, p.starts)
            }
            if tc.attempts == 0 && r.ID != "" {
                t.Fatal("read created intent")
            }
            if tc.name == "unknown" {
                if _, err := s.PowerWith(t.Context(), in); blockingRequestID(err) != r.ID || p.starts != 1 {
                    t.Fatal(err)
                }
            }
        })
    }
}

func TestCancelGPUWaitDoesNotSendOrRepeat(t *testing.T) {
    for _, rejected := range []bool{false, true} {
        s, p, in := existingFixture(t)
        ctx, cancel := context.WithCancel(t.Context())
        if rejected {
            p.sendErr = &APIError{Code: "NO_STOCK", NoStock: true}
        } else {
            p.instance.IdleGPUs = new(0)
        }
        s.Wait = func(ctx context.Context, d time.Duration) error {
            cancel()
            return ctx.Err()
        }
        r, err := s.PowerWith(ctx, in)
        cancel()
        if !errors.Is(err, context.Canceled) || rejected && (p.starts != 1 || r.Status != "no_stock") || !rejected && (p.starts != 0 || r.ID != "") {
            t.Fatal(r, err, p.starts)
        }
    }
}

func TestResizeApprovesOneDeltaAndReconciles(t *testing.T) {
    for _, lost := range []bool{false, true} {
        s, p, in := existingFixture(t)
        cap := &Money{Amount: "1.00", Currency: "CNY"}
        if lost {
            p.sendErr = &APIError{Code: "TRANSPORT", Unconfirmed: true}
        }
        p.beforeSend = func() {
            rows, err := s.Receipts.List()
            if err != nil || len(rows) != 1 || rows[0].Status != "intent" || rows[0].Disk.TargetGB != 200 || *rows[0].Plan.Requirements.MaxStorageDailyPrice != *cap {
                t.Fatal(rows, err)
            }
        }
        approve := func(DiskQuote) error { return nil }
        r, err := s.Resize(t.Context(), in.Binding, 200, cap, false, approve)
        if lost && errorCode(err) != "CLOUD_UNCONFIRMED" || !lost && (err != nil || r.Status != "accepted") {
            t.Fatal(r, err)
        }
        if _, err := s.Resize(t.Context(), in.Binding, 200, cap, false, approve); blockingRequestID(err) != r.ID || p.expanded != 1 {
            t.Fatal(err)
        }
        if _, err := s.Reconcile(t.Context(), r.ID, "", false); errorCode(err) != "CLOUD_UNCONFIRMED" {
            t.Fatal(err)
        }
        p.instance.Status = "running"
        off, stopErr := s.PowerWith(t.Context(), PowerInput{Binding: in.Binding})
        if lost && blockingRequestID(stopErr) != r.ID || !lost && (stopErr != nil || off.Status != "accepted") {
            t.Fatal("only an uncertain mutation should block power-off", off, stopErr)
        }
        p.instance.PaidDataDiskGB = new(150)
        done, err := s.Reconcile(t.Context(), r.ID, "", false)
        if err != nil || done.Status != "completed" || p.expanded != 1 {
            t.Fatal(done, err)
        }
        p.quote.CurrentGB = 200
        repeat, err := s.Resize(t.Context(), in.Binding, 200, cap, false, approve)
        if err != nil || repeat.Status != "completed" || repeat.ID != "" || p.expanded != 1 {
            t.Fatal(repeat, err)
        }
    }
}

func TestResizeRefusesChangedQuoteOrCapacity(t *testing.T) {
    for _, tc := range []struct {
        change func(*DiskQuote)
        code   string
    }{
        {func(q *DiskQuote) { q.DailyPrice.Amount = "1.20" }, "INSTANCE_CHANGED"},
        {func(q *DiskQuote) { q.CurrentGB = 120 }, "INSTANCE_CHANGED"},
        {func(q *DiskQuote) { q.MaxIncreaseGB = 5 }, "DISK_SIZE_UNAVAILABLE"},
        {func(q *DiskQuote) { q.FreeGB = 60 }, "INSTANCE_CHANGED"},
    } {
        s, p, in := existingFixture(t)
        _, err := s.Resize(t.Context(), in.Binding, 200, nil, false, func(DiskQuote) error { tc.change(&p.quote); return nil })
        if errorCode(err) != tc.code || p.expanded != 0 {
            t.Fatal(err, p.expanded)
        }
    }
}

func (p *instanceProvider) SetShutdown(context.Context, Ref, *time.Time) error {
    p.schedules++
    return p.sendErr
}
func (p *instanceProvider) Restart(context.Context, Ref) error {
    p.restarts++
    if p.beforeSend != nil {
        p.beforeSend()
    }
    return p.sendErr
}

func TestScheduleGuardsReadbackAndReconciliation(t *testing.T) {
    s, p, in := existingFixture(t)
    ctx := t.Context()
    p.instance.Status = "running"
    plan := ShutdownPlan{After: "4h"}
    if _, err := s.Schedule(ctx, in.Binding, plan, "", 0, nil); errorCode(err) != "SHUTDOWN_UNAVAILABLE" {
        t.Fatal(err)
    }
    p.instance.ShutdownKnown = true
    p.instance.ShutdownAt = new(time.Now().UTC().Truncate(time.Minute).Add(time.Hour))
    if _, err := s.Schedule(ctx, in.Binding, plan, "", 0, nil); errorCode(err) != "EARLIER_SHUTDOWN" {
        t.Fatal(err)
    }
    edit := ShutdownPlan{Extend: "30m"}
    if _, err := s.Schedule(ctx, in.Binding, edit, "", 0, func(change ShutdownResult) error {
        p.instance.ShutdownAt = new(change.Previous.Add(time.Hour))
        return nil
    }); errorCode(err) != "INSTANCE_CHANGED" || p.schedules != 0 {
        t.Fatal(err, p.schedules)
    }
    approve := func(ShutdownResult) error { return nil }
    r, err := s.Schedule(ctx, in.Binding, edit, "", 0, approve)
    if errorCode(err) != "CLOUD_UNCONFIRMED" || r.Status != "accepted" || p.schedules != 1 {
        t.Fatal(r, err)
    }
    if _, err := s.Schedule(ctx, in.Binding, edit, "", 0, approve); blockingRequestID(err) != r.ID || p.schedules != 1 {
        t.Fatal(err)
    }
    if err := s.Receipts.pending(in.Binding.Ref.Account, in.Binding.Ref.ID, "stop"); err != nil {
        t.Fatal(err)
    }
    p.instance.ShutdownAt = r.Shutdown.At
    if settled, err := s.Reconcile(ctx, r.ID, "", false); err != nil || settled.Status != "completed" || p.schedules != 1 {
        t.Fatal(settled, err)
    }
    p.instance.ObservedAt = p.instance.ShutdownAt.Add(-200 * time.Minute)
    p.instance.HourlyPrice = p.price
    p.instance.EstimateUntilShutdown()
    if *p.instance.ShutdownRemainingSeconds != 12000 || p.instance.EstimatedComputeCost.Amount != "8.33" {
        t.Fatal(p.instance)
    }
}

func TestRestartRequiresIdleStableQuoteAndObservedTransition(t *testing.T) {
    s, p, in := existingFixture(t)
    ctx := t.Context()
    p.instance.Status = "running"
    quote, err := s.RestartQuote(ctx, in.Binding, nil)
    if err != nil {
        t.Fatal(err)
    }
    busy := errors.New("busy")
    if _, err := s.Restart(ctx, in.Binding, quote, 0, func(context.Context) error { return busy }); err == nil || p.restarts != 0 {
        t.Fatal(err)
    }
    idle := func(context.Context) error { return nil }
    p.price.Amount = "2.60"
    if _, err := s.Restart(ctx, in.Binding, quote, 0, idle); errorCode(err) != "PRICE_LIMIT_EXCEEDED" || p.restarts != 0 {
        t.Fatal(err)
    }
    p.price.Amount = "2.50"
    s.Wait = func(context.Context, time.Duration) error { return context.DeadlineExceeded }
    r, err := s.Restart(ctx, in.Binding, quote, time.Minute, idle)
    if errorCode(err) != "CLOUD_UNCONFIRMED" || r.Status != "accepted" || p.restarts != 1 {
        t.Fatal(r, err)
    }
    p.instance.Status = "restarting"
    if _, err := s.Reconcile(ctx, r.ID, "", false); errorCode(err) != "CLOUD_UNCONFIRMED" {
        t.Fatal(err)
    }
    p.instance.Status = "running"
    if settled, err := s.Reconcile(ctx, r.ID, "", false); err != nil || settled.Status != "completed" || p.restarts != 1 {
        t.Fatal(settled, err)
    }
    p.beforeSend = func() { p.instance.Status = "restarting" }
    s.Wait = func(context.Context, time.Duration) error { p.instance.Status = "running"; return nil }
    if next, err := s.Restart(ctx, in.Binding, quote, time.Minute, idle); err != nil || next.Status != "completed" || p.restarts != 2 {
        t.Fatal(next, err)
    }
    p.beforeSend = nil
    p.sendErr = &APIError{Code: "TRANSPORT", Unconfirmed: true}
    lost, err := s.Restart(ctx, in.Binding, quote, 0, idle)
    if errorCode(err) != "CLOUD_UNCONFIRMED" || lost.Status != "uncertain" {
        t.Fatal(lost, err)
    }
    if _, err := s.Restart(ctx, in.Binding, quote, 0, idle); blockingRequestID(err) != lost.ID || p.restarts != 3 {
        t.Fatal(err)
    }
}
