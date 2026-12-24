package cloud

import (
    "context"
    "fmt"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

// ShutdownPlan is explicit per invocation. It never comes from a project profile.
type ShutdownPlan struct {
    After  string     `json:"after,omitempty"`
    At     *time.Time `json:"at,omitempty"`
    Extend string     `json:"extend,omitempty"`
    Cancel bool       `json:"cancel,omitempty"`
}

type ShutdownResult struct {
    Previous  *time.Time `json:"previous_at,omitempty"`
    At        *time.Time `json:"at,omitempty"`
    Cancel    bool       `json:"cancel,omitempty"`
    RequestID string     `json:"request_id,omitempty"`
    Status    string     `json:"status,omitempty"`
}

type ShutdownScheduler interface {
    SetShutdown(context.Context, Ref, *time.Time) error
}

func (p *ShutdownPlan) Validate(product string, edit bool) error {
    if p == nil {
        return nil
    }
    if product != "standard" {
        return fault.Invalid("--shutdown-after", "invalid_value", "cloud_timer_standard")
    }
    count := 0
    for _, v := range []bool{p.Cancel, p.At != nil, p.Extend != "", p.After != ""} {
        if v {
            count++
        }
    }
    if count != 1 || !edit && (p.Cancel || p.Extend != "") {
        return fault.Invalid("shutdown", "conflicting_arguments", "cloud_timer_options")
    }
    if p.At != nil && (p.At.Second() != 0 || p.At.Nanosecond() != 0 || time.Until(*p.At) < time.Minute) {
        return fault.Invalid("shutdown", "invalid_value", "cloud_timer_time")
    }
    if p.After != "" || p.Extend != "" {
        value, minimum := p.After, 2*time.Minute
        if p.Extend != "" {
            value, minimum = p.Extend, time.Minute
        }
        d, err := time.ParseDuration(value)
        if err != nil || d%time.Minute != 0 || d < minimum {
            return fault.Invalid("shutdown", "invalid_value", "cloud_timer_time")
        }
    }
    return nil
}

func sameTime(a, b *time.Time) bool {
    return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

func (p ShutdownPlan) change(v Instance, edit bool) (*ShutdownResult, error) {
    if v.Status != "running" || v.PayMode != "payg" || !v.ShutdownKnown {
        return nil, fault.New("SHUTDOWN_UNAVAILABLE", "cloud_timer_unknown", nil)
    }
    change := &ShutdownResult{Previous: v.ShutdownAt, At: p.At, Cancel: p.Cancel}
    if p.Extend != "" {
        if v.ShutdownAt == nil || !v.ShutdownAt.After(time.Now()) {
            return nil, fault.New("NO_SHUTDOWN_SCHEDULE", "cloud_timer_missing", nil)
        }
        d, _ := time.ParseDuration(p.Extend)
        change.At = new(v.ShutdownAt.Add(d))
    }
    if p.After != "" {
        d, _ := time.ParseDuration(p.After)
        change.At = new(time.Now().UTC().Add(d).Truncate(time.Minute))
    }
    // A run or start must never silently relax an earlier hard deadline.
    if !edit && v.ShutdownAt != nil && change.At.After(*v.ShutdownAt) {
        return nil, fault.New("EARLIER_SHUTDOWN", "cloud_timer_earlier", map[string]any{"Value": v.ShutdownAt.Format(time.RFC3339)})
    }
    return change, nil
}

// EstimateUntilShutdown uses the whole-instance hourly price and rounds once
// to cents. Disk fees and unverified maintenance-mode rates are excluded.
func (v *Instance) EstimateUntilShutdown() {
    if v.ShutdownAt == nil || v.Status != "running" || v.ObservedAt.IsZero() {
        return
    }
    seconds := max(int64(0), v.ShutdownAt.Unix()-v.ObservedAt.Unix())
    v.ShutdownRemainingSeconds = &seconds
    if v.HourlyPrice == nil || v.PayMode != "payg" || v.NoGPU || seconds == 0 {
        return
    }
    rate, err := ParseMoney(v.HourlyPrice.Amount, v.HourlyPrice.Currency)
    if err != nil {
        return
    }
    amount := micros(rate)
    const unit = 3600 * 10000
    if amount <= 0 || seconds > (1<<63-1-unit/2)/amount {
        return
    }
    cents := (amount*seconds + unit/2) / unit
    v.EstimatedComputeCost = &Money{Amount: fmt.Sprintf("%d.%02d", cents/100, cents%100), Currency: "CNY"}
}

// Schedule changes only a provider timer. A non-nil approval is used for
// standalone edits. Compound commands already approved the deadline.
func (s *Service) Schedule(ctx context.Context, b Binding, plan ShutdownPlan, runID string, ready time.Duration, approve func(ShutdownResult) error) (Receipt, error) {
    ref := b.Ref
    r := Receipt{Operation: "schedule", RunID: runID, Account: ref.Account, Settings: b.Settings, Instance: &ref, Plan: Plan{Shutdown: &plan}}
    if err := plan.Validate(ref.Product, approve != nil); err != nil {
        return r, err
    }
    provider, err := s.Open(ctx, ref.Account, b.Settings, ref.Product)
    if err != nil {
        return r, Failure(err)
    }
    scheduler, ok := provider.(ShutdownScheduler)
    if !ok {
        return r, Failure(&APIError{Code: "UNSUPPORTED_CAPABILITY"})
    }
    window := ctx
    if ready > 0 {
        var cancel context.CancelFunc
        window, cancel = context.WithTimeout(ctx, ready)
        defer cancel()
    }
    var v Instance
    for {
        v, err = provider.Get(window, ref)
        if err == nil && v.Ref != ref {
            return r, Failure(&APIError{Code: "IDENTITY_MISMATCH"})
        }
        if ready == 0 || err == nil && v.Status != "starting" && v.Status != "stopped" {
            break
        }
        if err != nil {
            api, ok := err.(*APIError)
            if !ok || !api.Transient && api.Code != "INSTANCE_NOT_FOUND" {
                return r, Failure(err)
            }
        }
        if err := s.pause(window, 3*time.Second); err != nil {
            return r, fault.Wrap("SHUTDOWN_UNAVAILABLE", "cloud_timer_unknown", err)
        }
    }
    if err != nil {
        return r, Failure(err)
    }
    change, err := plan.change(v, approve != nil)
    if err != nil {
        return r, err
    }
    r.Shutdown = change
    if approve != nil && !sameTime(change.Previous, change.At) {
        if err := approve(*change); err != nil {
            return r, err
        }
    }
    // Waiting for boot or consent must leave immediate power-off available.
    err = s.Receipts.Lock(ctx, "power-"+ref.Account+"-"+ref.ID, func() error {
        if err := s.Receipts.pending(ref.Account, ref.ID, "schedule"); err != nil {
            return err
        }
        fresh, err := provider.Get(ctx, ref)
        if err != nil {
            return err
        }
        if fresh.Ref != ref || fresh.Status != "running" || fresh.PayMode != "payg" || !fresh.ShutdownKnown || !sameTime(change.Previous, fresh.ShutdownAt) || !sameTime(fresh.StartedAt, v.StartedAt) {
            return fault.New("INSTANCE_CHANGED", "cloud_instance_changed", nil)
        }
        if sameTime(change.Previous, change.At) {
            r.Status = "completed"
            return nil
        }
        if change.At != nil && time.Until(*change.At) < time.Minute {
            return fault.Invalid("shutdown", "invalid_value", "cloud_timer_time")
        }
        if err := ctx.Err(); err != nil {
            return err
        }
        r.CreatedAt = time.Now().UTC()
        if err := s.applyInstance(&r, 0, func() error { return scheduler.SetShutdown(ctx, ref, change.At) }); err != nil {
            return err
        }
        observed, err := provider.Get(ctx, ref)
        if err != nil || observed.Ref != ref || !observed.ShutdownKnown || !sameTime(change.At, observed.ShutdownAt) {
            return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_timer_unconfirmed", err)
        }
        r.Status = "completed"
        return s.Receipts.Save(r)
    })
    return r, Failure(err)
}

// ShutdownSummary accompanies a parent operation even if timer setup failed.
func (r Receipt) ShutdownSummary() *ShutdownResult {
    var result ShutdownResult
    if r.Shutdown != nil {
        result = *r.Shutdown
    }
    result.RequestID, result.Status = r.ID, r.Status
    if result.Status == "" {
        result.Status = "failed"
    }
    return &result
}
