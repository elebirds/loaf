package cloud

import (
    "context"
    "errors"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

// StartPricer reads the current whole-instance price shown before power-on.
type StartPricer interface {
    StartPrice(context.Context, Ref) (*Money, error)
}

type PowerInput struct {
    Shutdown   *ShutdownPlan
    Binding    Binding
    On, NoGPU  bool
    Wait       time.Duration
    RunID      string
    WaitGPU    time.Duration
    Continuous bool
    GPU        Requirements
    BeforeSend func(context.Context) error
    Progress   func(Event) error
}

func gpuRunning(current Instance, spec Requirements) bool {
    return current.Status == "running" && current.StartMode == "gpu" && !current.NoGPU &&
        current.GPUCount == spec.GPUCount && len(spec.GPUModels) == 1 && current.GPUModel == spec.GPUModels[0]
}

// applyInstance records one attempt before sending it. A known rejection can be
// retried only by a caller that explicitly handles that specific rejection.
func (s *Service) applyInstance(r *Receipt, observeFor time.Duration, send func() error) error {
    if r.ID == "" {
        var err error
        *r, err = s.Receipts.New(*r)
        if err != nil {
            return err
        }
    }
    r.Deadline = time.Now().UTC().Add(observeFor)
    r.Status = "intent"
    r.Attempts++
    if err := s.Receipts.Save(*r); err != nil {
        return err
    }
    err := send()
    if err == nil && observeFor > 0 {
        r.Deadline = time.Now().UTC().Add(observeFor)
    }
    r.Status = "accepted"
    if err != nil {
        r.Status = "uncertain"
        var api *APIError
        if errors.As(err, &api) && !api.Unconfirmed {
            r.Status = "rejected"
            if api.NoStock {
                r.Status = "no_stock"
            }
        }
    }
    if saveErr := s.Receipts.Save(*r); saveErr != nil || r.Status == "uncertain" {
        return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", errors.Join(err, saveErr))
    }
    return err
}

// PowerWith waits only on the frozen instance. Stock waiting ends permanently
// when the provider accepts a start, even if observing completion later fails.
func (s *Service) PowerWith(ctx context.Context, in PowerInput) (Receipt, error) {
    b := in.Binding
    waiting := in.WaitGPU > 0 || in.Continuous
    priced := waiting || in.GPU.MaxComputeHourlyPrice != nil
    if in.Wait < 0 || in.Wait > 30*time.Minute || !in.On && (in.NoGPU || in.RunID != "" && in.BeforeSend == nil) {
        return Receipt{}, invalid()
    }
    if in.WaitGPU < 0 || in.WaitGPU > 24*time.Hour || in.WaitGPU > 0 && in.Continuous ||
        priced && (!in.On || in.NoGPU || in.GPU.MaxComputeHourlyPrice == nil || in.GPU.GPUCount < 1 || len(in.GPU.GPUModels) != 1) {
        return Receipt{}, invalid()
    }
    if priced {
        cap := in.GPU.MaxComputeHourlyPrice
        if _, err := ParseMoney(cap.Amount, cap.Currency); err != nil {
            return Receipt{}, err
        }
    }
    op, want, changing := "stop", "stopped", "stopping"
    if in.On {
        op, want, changing = "start", "running", "starting"
    }
    var result Receipt
    err := s.Receipts.Lock(ctx, "power-"+b.Ref.Account+"-"+b.Ref.ID, func() error {
        if err := s.Receipts.pending(b.Ref.Account, b.Ref.ID, op); err != nil {
            return err
        }
        p, err := s.Open(ctx, b.Ref.Account, b.Settings, b.Ref.Product)
        if err != nil {
            return err
        }
        result = Receipt{Operation: op, RunID: in.RunID, Account: b.Ref.Account, Settings: b.Settings, Instance: &b.Ref}
        if err := s.submitPower(ctx, p, in, &result, want, changing); err != nil {
            return err
        }
        if result.Status == "completed" || in.Wait == 0 {
            return nil
        }
        return s.observePower(ctx, p, in, &result, want, changing)
    })
    return result, Failure(err)
}

// submitPower is the only loop that may send a power request. A stock
// deadline bounds reads and the decision to send, never the accepted launch.
func (s *Service) submitPower(ctx context.Context, p Provider, in PowerInput, result *Receipt, want, changing string) error {
    b := in.Binding
    waiting := in.WaitGPU > 0 || in.Continuous
    priced := in.GPU.MaxComputeHourlyPrice != nil
    send := func() error { return p.Stop(ctx, b.Ref) }
    if in.On {
        send = func() error { return p.Start(ctx, b.Ref) }
    }
    if in.NoGPU {
        opt, ok := p.(OptionStarter)
        if !ok {
            return &APIError{Code: "UNSUPPORTED_CAPABILITY"}
        }
        send = func() error { return opt.StartWithOptions(ctx, b.Ref, StartOptions{NoGPU: true}) }
    }
    pricer, ok := p.(StartPricer)
    if priced && !ok {
        return &APIError{Code: "UNSUPPORTED_CAPABILITY"}
    }
    stockCtx := ctx
    if in.WaitGPU > 0 {
        var cancel context.CancelFunc
        stockCtx, cancel = context.WithTimeout(ctx, in.WaitGPU)
        defer cancel()
    }
    began := time.Now().UTC()
    result.CreatedAt, result.Deadline = began, began
    if priced || in.Shutdown != nil {
        result.Plan = Plan{Product: b.Ref.Product, Requirements: in.GPU, Shutdown: in.Shutdown}
    }
    if _, ok := p.(ShutdownScheduler); in.Shutdown != nil && (!ok || !in.On) {
        return &APIError{Code: "UNSUPPORTED_CAPABILITY"}
    }
    failures := 0
    for poll := 1; ; poll++ {
        if err := in.Shutdown.Validate(b.Ref.Product, false); err != nil {
            return err
        }
        if err := stockCtx.Err(); err != nil {
            return err
        }
        current, readErr := p.Get(stockCtx, b.Ref)
        if readErr == nil && current.Ref != b.Ref {
            return &APIError{Code: "IDENTITY_MISMATCH"}
        }
        if readErr == nil && current.Status == "released" {
            return fault.New("INSTANCE_RELEASED", "cloud_instance_released", nil)
        }
        if readErr == nil && current.Status == want {
            // If another caller started this instance, keep any earlier
            // rejection settled and do not attribute the launch to it.
            *result = Receipt{Operation: result.Operation, RunID: in.RunID, Instance: &b.Ref, Plan: result.Plan}
            return s.completePower(in, current, result)
        }
        if readErr == nil && current.Status == changing {
            *result = Receipt{Operation: result.Operation, RunID: in.RunID, Instance: &b.Ref, Status: "accepted", Plan: result.Plan}
            return nil
        }
        if readErr == nil && (priced || in.RunID != "") {
            if in.On && current.Status != "stopped" || !in.On && current.Status != "running" {
                return fault.New("INSTANCE_NOT_READY", "cloud_power_state", nil)
            }
            if priced && (current.PayMode != "payg" || current.GPUCount != in.GPU.GPUCount || current.GPUModel != in.GPU.GPUModels[0]) {
                return fault.New("INSTANCE_CHANGED", "cloud_instance_changed", nil)
            }
        }
        short := waiting && current.IdleGPUs != nil && *current.IdleGPUs < in.GPU.GPUCount
        if readErr == nil && !short && priced {
            var price *Money
            price, readErr = pricer.StartPrice(stockCtx, b.Ref)
            if readErr == nil {
                if price == nil {
                    return &APIError{Code: "PRICE_UNVERIFIABLE"}
                }
                if _, err := ParseMoney(price.Amount, price.Currency); err != nil {
                    return &APIError{Code: "PRICE_UNVERIFIABLE"}
                }
                if Less(*in.GPU.MaxComputeHourlyPrice, *price) {
                    return fault.New("PRICE_LIMIT_EXCEEDED", "cloud_start_expensive", map[string]any{"Price": price.Amount, "Limit": in.GPU.MaxComputeHourlyPrice.Amount})
                }
            }
        }
        delay := 5 * time.Second
        var cause error
        if readErr != nil {
            var api *APIError
            if !waiting || !errors.As(readErr, &api) || !api.Transient || api.Unconfirmed {
                return readErr
            }
            failures++
            cause = readErr
        } else {
            failures = 0
            if !short {
                if in.BeforeSend != nil {
                    if err := in.BeforeSend(stockCtx); err != nil {
                        return err
                    }
                }
                if err := stockCtx.Err(); err != nil {
                    return err
                }
                if err := in.Shutdown.Validate(b.Ref.Product, false); err != nil {
                    return err
                }
                if in.Shutdown != nil && (current.Status != "stopped" || current.PayMode != "payg") {
                    return fault.New("SHUTDOWN_UNAVAILABLE", "cloud_timer_unknown", nil)
                }
                cause = s.applyInstance(result, in.Wait, send)
                if cause == nil {
                    return nil
                }
                var api *APIError
                var f *fault.Error
                if errors.As(cause, &f) || !waiting || result.Status != "no_stock" || !errors.As(cause, &api) || api.Unconfirmed || !api.NoStock {
                    return cause
                }
                delay = 30 * time.Second
            }
        }
        d := backoff(delay, failures, cause)
        next := time.Now().UTC().Add(d)
        code := "NO_STOCK"
        if readErr != nil {
            code = "READ_RETRY"
        }
        if err := emitEvent(in.Progress, Event{Type: "waiting_gpu", Code: code, Instance: &b.Ref, RequestID: result.ID, PollCount: poll,
            Attempts: result.Attempts, IdleGPUs: current.IdleGPUs, RequiredGPUs: in.GPU.GPUCount, ElapsedMS: time.Since(began).Milliseconds(), NextCheckAt: &next}); err != nil {
            return err
        }
        if err := s.pause(stockCtx, d); err != nil {
            if ctx.Err() != nil {
                return ctx.Err()
            }
            if !errors.Is(err, context.DeadlineExceeded) {
                return err
            }
            if readErr != nil {
                return readErr
            }
            result.Status = "no_stock"
            return &APIError{Code: "NO_STOCK", NoStock: true}
        }
    }
}

func (s *Service) completePower(in PowerInput, current Instance, result *Receipt) error {
    if in.On && !in.NoGPU && (current.NoGPU || in.GPU.MaxComputeHourlyPrice != nil && !gpuRunning(current, in.GPU)) {
        return fault.New("GPU_MODE_UNCONFIRMED", "cloud_gpu_mode", nil)
    }
    result.Status = "completed"
    if result.ID != "" {
        return s.Receipts.Save(*result)
    }
    return nil
}

func (s *Service) observePower(ctx context.Context, p Provider, in PowerInput, result *Receipt, want, changing string) error {
    b := in.Binding
    window, cancel := context.WithTimeout(ctx, in.Wait)
    defer cancel()
    for {
        if err := emitEvent(in.Progress, Event{Type: changing, RequestID: result.ID, Instance: &b.Ref}); err != nil {
            return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", err)
        }
        current, err := p.Get(window, b.Ref)
        if err != nil {
            return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", err)
        }
        if current.Ref != b.Ref {
            return fault.New("CLOUD_UNCONFIRMED", "cloud_unconfirmed", nil)
        }
        if current.Status == want {
            return s.completePower(in, current, result)
        }
        if err := s.pause(window, 10*time.Second); err != nil {
            return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", err)
        }
    }
}
