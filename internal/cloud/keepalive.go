package cloud

import (
    "context"
    "errors"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

const (
    DefaultKeepAliveInterval = 4 * time.Minute
    MinKeepAliveInterval     = 2 * time.Minute
    MaxKeepAliveInterval     = 15 * time.Minute
    MaxKeepAliveDuration     = 12 * time.Hour
)

// KeepAliveInput configures an explicit, time-bounded foreground keep-alive loop.
type KeepAliveInput struct {
    Binding       Binding
    Duration      time.Duration
    Interval      time.Duration
    ReleaseOnExit bool
    Progress      func(Event) error
}

// KeepAliveSummary reports the outcome of a completed foreground keep-alive run.
type KeepAliveSummary struct {
    Instance       Ref              `json:"instance"`
    Pings          int              `json:"pings"`
    ElapsedMS      int64            `json:"elapsed_ms"`
    Reason         string           `json:"reason"`
    Last           *KeepAliveResult `json:"last,omitempty"`
    ReleaseReceipt *Receipt         `json:"release_receipt,omitempty"`
}

// KeepAlive runs a foreground, deadline-bounded keep-alive loop for providers
// that support it (such as Colab). It never spawns a background daemon.
func (s *Service) KeepAlive(ctx context.Context, in KeepAliveInput) (KeepAliveSummary, error) {
    out := KeepAliveSummary{Instance: in.Binding.Ref}
    if in.Duration <= 0 || in.Duration > MaxKeepAliveDuration {
        return out, fault.Invalid("--for", "invalid_value", "cloud_keepalive_duration")
    }
    interval := in.Interval
    if interval == 0 {
        interval = DefaultKeepAliveInterval
    }
    if interval < MinKeepAliveInterval || interval > MaxKeepAliveInterval {
        return out, fault.Invalid("--interval", "invalid_value", "cloud_keepalive_interval")
    }
    p, err := s.Open(ctx, in.Binding.Ref.Account, in.Binding.Settings, in.Binding.Ref.Product)
    if err != nil {
        return out, Failure(err)
    }
    kp, ok := p.(KeepAliveProvider)
    if !ok {
        return out, Failure(&APIError{Code: "UNSUPPORTED_CAPABILITY"})
    }
    started := time.Now().UTC()
    window, cancel := context.WithTimeout(ctx, in.Duration)
    defer cancel()

    instanceGone := false
    var runErr error
    failures := 0
    for {
        res, err := kp.KeepAlive(window, in.Binding.Ref)
        if err == nil {
            failures = 0
            out.Pings++
            copyRes := res
            out.Last = &copyRes
            next := time.Now().Add(interval).UTC()
            if emitErr := emitEvent(in.Progress, Event{
                Type:        "keepalive",
                Instance:    &in.Binding.Ref,
                PollCount:   out.Pings,
                ElapsedMS:   time.Since(started).Milliseconds(),
                NextCheckAt: &next,
                KeepAlive:   &copyRes,
            }); emitErr != nil {
                runErr = emitErr
                out.Reason = "canceled"
                break
            }
        } else {
            var api *APIError
            if errors.As(err, &api) && api.Code == "INSTANCE_NOT_FOUND" {
                instanceGone = true
                out.Reason = "reclaimed"
                runErr = Failure(err)
                break
            }
            if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
                if ctx.Err() != nil {
                    out.Reason = "canceled"
                    runErr = ctx.Err()
                } else {
                    out.Reason = "expired"
                }
                break
            }
            if !errors.As(err, &api) || !api.Transient {
                out.Reason = "failed"
                runErr = Failure(err)
                break
            }
            failures++
            if failures >= 5 {
                out.Reason = "failed"
                runErr = Failure(err)
                break
            }
        }
        if err := s.pause(window, interval); err != nil {
            if ctx.Err() != nil {
                out.Reason = "canceled"
                runErr = ctx.Err()
            } else {
                out.Reason = "expired"
            }
            break
        }
    }
    out.ElapsedMS = time.Since(started).Milliseconds()
    if in.ReleaseOnExit && !instanceGone {
        relCtx, relCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
        receipt, relErr := s.Release(relCtx, in.Binding)
        relCancel()
        if receipt.ID != "" {
            out.ReleaseReceipt = &receipt
        }
        if relErr != nil {
            if runErr == nil || errors.Is(runErr, context.Canceled) {
                runErr = relErr
            }
        }
    }
    return out, runErr
}
