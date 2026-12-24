package cloud

import (
    "context"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

type Restarter interface {
    StartPricer
    Restart(context.Context, Ref) error
}

type RestartResult struct {
    CurrentPrice  *Money     `json:"current_hourly_price,omitempty"`
    Price         Money      `json:"restart_hourly_price"`
    PreviousStart *time.Time `json:"previous_start,omitempty"`
    Transition    bool       `json:"transition_observed,omitempty"`
    RequestID     string     `json:"request_id,omitempty"`
    Status        string     `json:"status,omitempty"`
}

func (r RestartResult) completed(v Instance) bool {
    return v.Status == "running" && (r.Transition || r.PreviousStart != nil && v.StartedAt != nil && v.StartedAt.After(*r.PreviousStart))
}

func (s *Service) RestartQuote(ctx context.Context, b Binding, cap *Money) (RestartResult, error) {
    p, err := s.Open(ctx, b.Ref.Account, b.Settings, b.Ref.Product)
    if err != nil {
        return RestartResult{}, Failure(err)
    }
    q, err := restartQuote(ctx, p, b.Ref, cap)
    return q, Failure(err)
}

func restartQuote(ctx context.Context, p Provider, ref Ref, cap *Money) (RestartResult, error) {
    var q RestartResult
    restarter, ok := p.(Restarter)
    if !ok || ref.Product != "standard" {
        return q, &APIError{Code: "UNSUPPORTED_CAPABILITY"}
    }
    v, err := p.Get(ctx, ref)
    if err != nil {
        return q, err
    }
    if v.Ref != ref || v.Status != "running" || v.PayMode != "payg" || v.NoGPU {
        return q, fault.New("INSTANCE_NOT_READY", "cloud_power_state", nil)
    }
    price, err := restarter.StartPrice(ctx, ref)
    if err != nil {
        return q, err
    }
    if price == nil {
        return q, &APIError{Code: "PRICE_UNVERIFIABLE"}
    }
    if _, err := ParseMoney(price.Amount, price.Currency); err != nil {
        return q, &APIError{Code: "PRICE_UNVERIFIABLE"}
    }
    if cap != nil && Less(*cap, *price) {
        return q, fault.New("PRICE_LIMIT_EXCEEDED", "cloud_start_expensive", map[string]any{"Price": price.Amount, "Limit": cap.Amount})
    }
    return RestartResult{CurrentPrice: v.HourlyPrice, Price: *price, PreviousStart: v.StartedAt}, nil
}

// Restart never emulates a restart with power-off followed by a fresh start.
func (s *Service) Restart(ctx context.Context, b Binding, q RestartResult, wait time.Duration, idle func(context.Context) error) (Receipt, error) {
    ref := b.Ref
    r := Receipt{Operation: "restart", Instance: &ref, Account: ref.Account, Settings: b.Settings, Restart: &q}
    if _, err := ParseMoney(q.Price.Amount, q.Price.Currency); err != nil || idle == nil || wait < 0 || wait > 30*time.Minute {
        return r, invalid()
    }
    err := s.Receipts.Lock(ctx, "power-"+ref.Account+"-"+ref.ID, func() error {
        if err := s.Receipts.pending(ref.Account, ref.ID, "restart"); err != nil {
            return err
        }
        p, err := s.Open(ctx, ref.Account, b.Settings, ref.Product)
        if err != nil {
            return err
        }
        if err := idle(ctx); err != nil {
            return err
        }
        fresh, err := restartQuote(ctx, p, ref, &q.Price)
        if err != nil {
            return err
        }
        if !sameTime(q.PreviousStart, fresh.PreviousStart) {
            return fault.New("INSTANCE_CHANGED", "cloud_instance_changed", nil)
        }
        if err := ctx.Err(); err != nil {
            return err
        }
        r.Restart = &fresh
        r.CreatedAt = time.Now().UTC()
        if err := s.applyInstance(&r, wait, func() error { return p.(Restarter).Restart(ctx, ref) }); err != nil {
            return err
        }
        if wait == 0 {
            return nil
        }
        window, cancel := context.WithTimeout(ctx, wait)
        defer cancel()
        for {
            v, err := p.Get(window, ref)
            if err != nil || v.Ref != ref {
                return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", err)
            }
            if !fresh.Transition && (v.Status == "restarting" || v.Status == "starting") {
                fresh.Transition = true
                if err := s.Receipts.Save(r); err != nil {
                    return err
                }
            }
            if fresh.completed(v) {
                r.Status = "completed"
                return s.Receipts.Save(r)
            }
            if err := s.pause(window, 2*time.Second); err != nil {
                return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", err)
            }
        }
    })
    return r, Failure(err)
}
