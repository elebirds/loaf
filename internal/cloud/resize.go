package cloud

import (
    "context"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

// DiskQuote uses total GB throughout the public API. Only the provider converts to a delta.
type DiskQuote struct {
    Instance        Ref    `json:"instance"`
    Machine         string `json:"-"`
    CurrentGB       int    `json:"current_gb"`
    TargetGB        int    `json:"target_gb"`
    FreeGB          int    `json:"free_gb"`
    MaxIncreaseGB   int    `json:"max_increase_gb"`
    DailyPrice      Money  `json:"storage_daily_price"`
    CurrentPrice    *Money `json:"current_storage_daily_price,omitempty"`
    RestartRequired bool   `json:"restart_required"`
}

type DiskResizer interface {
    QuoteDisk(context.Context, Ref, int) (DiskQuote, error)
    ExpandDisk(context.Context, DiskQuote) error
}

func (q DiskQuote) validate() error {
    if q.FreeGB <= 0 || q.CurrentGB < q.FreeGB || q.TargetGB < q.CurrentGB || q.TargetGB-q.CurrentGB > q.MaxIncreaseGB {
        return fault.New("DISK_SIZE_UNAVAILABLE", "cloud_disk_range", nil)
    }
    if _, err := ParseMoney(q.DailyPrice.Amount, q.DailyPrice.Currency); err != nil {
        return &APIError{Code: "PRICE_UNVERIFIABLE"}
    }
    return nil
}

// Resize keeps the same instance lock as power and release. An accepted delta
// stays pending until its absolute capacity is confirmed, including across invocations.
func (s *Service) Resize(ctx context.Context, b Binding, target int, cap *Money, quoteOnly bool, approve func(DiskQuote) error) (Receipt, error) {
    ref := b.Ref
    result := Receipt{Instance: &ref, Operation: "resize"}
    p, err := s.Open(ctx, ref.Account, b.Settings, ref.Product)
    if err != nil {
        return result, Failure(err)
    }
    disks, ok := p.(DiskResizer)
    if !ok {
        return result, Failure(&APIError{Code: "UNSUPPORTED_CAPABILITY"})
    }
    read := func() (DiskQuote, error) {
        q, err := disks.QuoteDisk(ctx, ref, target)
        if err != nil {
            return q, err
        }
        if q.Instance != ref || q.TargetGB != target {
            return q, &APIError{Code: "IDENTITY_MISMATCH"}
        }
        return q, q.validate()
    }
    q, err := read()
    if err != nil {
        return result, Failure(err)
    }
    result.Disk = &q
    result.Status = "quoted"
    if quoteOnly {
        return result, nil
    }
    if q.CurrentGB == target {
        result.Status = "completed"
        return result, nil
    }
    if cap == nil {
        cap = &q.DailyPrice
    }
    if _, err := ParseMoney(cap.Amount, cap.Currency); err != nil {
        return result, err
    }
    if Less(*cap, q.DailyPrice) {
        return result, fault.New("PRICE_LIMIT_EXCEEDED", "cloud_disk_price", nil)
    }
    if approve == nil {
        return result, invalid()
    }
    if err := approve(q); err != nil {
        return result, err
    }
    err = s.Receipts.Lock(ctx, "power-"+ref.Account+"-"+ref.ID, func() error {
        if err := s.Receipts.pending(ref.Account, ref.ID, "resize"); err != nil {
            return err
        }
        fresh, err := read()
        if err != nil {
            return err
        }
        if fresh.CurrentGB != q.CurrentGB || fresh.FreeGB != q.FreeGB || fresh.Machine != q.Machine || fresh.DailyPrice != q.DailyPrice || fresh.RestartRequired != q.RestartRequired {
            return fault.New("INSTANCE_CHANGED", "cloud_instance_changed", nil)
        }
        if err := ctx.Err(); err != nil {
            return err
        }
        now := time.Now().UTC()
        result.CreatedAt, result.Deadline = now, now
        result.Account, result.Settings = ref.Account, b.Settings
        result.Plan.Requirements.MaxStorageDailyPrice = cap
        if err := s.applyInstance(&result, 0, func() error { return disks.ExpandDisk(ctx, fresh) }); err != nil {
            return err
        }
        current, err := p.Get(ctx, ref)
        if err != nil {
            return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", err)
        }
        if !result.diskAt(current, target) {
            return nil
        }
        result.Status = "completed"
        return s.Receipts.Save(result)
    })
    return result, Failure(err)
}

func (r Receipt) diskAt(current Instance, total int) bool {
    return current.Ref == r.Disk.Instance && current.PaidDataDiskGB != nil && *current.PaidDataDiskGB == total-r.Disk.FreeGB
}
