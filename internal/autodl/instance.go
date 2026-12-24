package autodl

import (
    "context"
    "encoding/json"
    "math"
    "sync"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

func dateField(o object, key string) *time.Time {
    raw := text(o, key)
    if raw == "" {
        var nullable struct {
            Time  string
            Valid bool
        }
        if json.Unmarshal(o[key], &nullable) != nil || !nullable.Valid {
            return nil
        }
        raw = nullable.Time
    }
    t, err := time.Parse(time.RFC3339, raw)
    if err != nil || t.IsZero() {
        return nil
    }
    return &t
}

func diskGB(o object, key string) *int {
    b := integer64(o, key)
    if b == nil || *b%(1<<30) != 0 || *b>>30 > math.MaxInt {
        return nil
    }
    return new(int(*b >> 30))
}

func standardFields(o object, v *cloud.Instance) {
    v.StartedAt = dateField(o, "started_at")
    v.ShutdownAt = dateField(o, "timed_shutdown_at")
    var timer struct{ Valid *bool }
    v.ShutdownKnown = v.ShutdownAt != nil || json.Unmarshal(o["timed_shutdown_at"], &timer) == nil && timer.Valid != nil && !*timer.Valid
    v.IdleGPUs, v.TotalGPUs = integer(o, "gpu_idle_num"), integer(o, "gpu_all_num")
    if v.IdleGPUs != nil && v.TotalGPUs != nil && *v.IdleGPUs > *v.TotalGPUs {
        v.IdleGPUs = nil
    }
    v.PaidDataDiskGB = diskGB(o, "expand_data_disk_size")
    if available := integer64(o, "disk_expand_available"); available != nil && *available>>30 <= math.MaxInt {
        v.ExpandableGB = new(int(*available >> 30))
    }
    v.RentDeadline = dateField(o, "rent_deadline")
    if v.Status != "stopped" || v.PayMode != "payg" {
        return
    }
    v.ReleaseAt = dateField(o, "release_at")
    if v.ReleaseAt != nil {
        return
    }
    // The Standard console derives its retention warning from stopped_at.
    // Older instances and wave-A have different retention periods.
    stopped, created := dateField(o, "stopped_at"), dateField(o, "created_at")
    if stopped == nil || created == nil || v.Region == "" {
        return
    }
    days := 15
    if v.Region == "wave-A" {
        days = 7
    } else if !created.After(time.Date(2023, 7, 20, 0, 0, 0, 0, time.FixedZone("CST", 8*3600))) {
        days = 30
    }
    release := stopped.AddDate(0, 0, days)
    if v.RentDeadline != nil && v.RentDeadline.Sub(v.ObservedAt) <= 7*24*time.Hour && v.RentDeadline.Before(release) {
        release = *v.RentDeadline
    }
    v.ReleaseAt, v.ReleaseEstimated = &release, true
}

func (s *Standard) snapshotDetails(ctx context.Context, ref cloud.Ref) (object, error) {
    if err := s.check(ref); err != nil {
        return nil, err
    }
    raw, err := s.request(ctx, "GET", "/api/v1/instance/snapshot", map[string]string{"instance_uuid": ref.ID}, false)
    if err != nil {
        return nil, err
    }
    var detail object
    if json.Unmarshal(raw, &detail) != nil || detail == nil || text(detail, "uuid") != "" && text(detail, "uuid") != ref.ID {
        return nil, &cloud.APIError{Code: "INVALID_RESPONSE"}
    }
    return detail, nil
}

func (s *Standard) StartPrice(ctx context.Context, ref cloud.Ref) (*cloud.Money, error) {
    snap, err := s.snapshotDetails(ctx, ref)
    if err != nil {
        return nil, err
    }
    price := integer64(snap, "payg_price")
    if price == nil || *price <= 0 {
        return nil, &cloud.APIError{Code: "PRICE_UNVERIFIABLE"}
    }
    return cloud.MilliCNY(*price, 1)
}

func diskRequest(ref cloud.Ref, machine string, change, paid int) map[string]any {
    return map[string]any{"instance_uuid": ref.ID, "machine_id": machine, "opt_type": "data_disk_expand", "change_size": int64(change) << 30, "data_disk_expand_size": int64(paid) << 30}
}

// Preview uses the resulting paid capacity. The change endpoint takes the
// increment in BOTH size fields, even if the instance already owns paid space.
func (a *api) diskPrice(ctx context.Context, ref cloud.Ref, machine string, change, paid int) (*cloud.Money, *int64, error) {
    if !validID.MatchString(machine) {
        return nil, nil, &cloud.APIError{Code: "INVALID_RESPONSE"}
    }
    raw, err := a.request(ctx, "POST", "/api/v1/order/data_disk/change/preview", diskRequest(ref, machine, change, paid), false)
    if err != nil {
        return nil, nil, err
    }
    var data object
    if json.Unmarshal(raw, &data) != nil || string(data["prepay_expand_data_disk"]) == "true" {
        return nil, nil, &cloud.APIError{Code: "INVALID_RESPONSE"}
    }
    price := integer64(data, "data_disk_deal_daily_price")
    if price == nil {
        return nil, nil, &cloud.APIError{Code: "PRICE_UNVERIFIABLE"}
    }
    amount, err := cloud.MilliCNY(*price, 1)
    return amount, integer64(data, "max_expand_size"), err
}

// Enrich only the bounded inventory, never ordinary status polling. Failed
// previews leave the known paid capacity visible with an unknown price.
func (a *api) storagePrices(ctx context.Context, rows []object, instances []cloud.Instance) {
    ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
    defer cancel()
    slots := make(chan struct{}, maxParallelQuotes)
    var workers sync.WaitGroup
    defer workers.Wait()
    budget := defaultQuoteBudget
    for i := range instances {
        v := &instances[i]
        if v.Status != "stopped" || v.PayMode != "payg" || v.PaidDataDiskGB == nil || *v.PaidDataDiskGB == 0 {
            continue
        }
        if budget == 0 || ctx.Err() != nil {
            return
        }
        machine := text(rows[i], "machine_id")
        if !validID.MatchString(machine) {
            continue
        }
        budget--
        slots <- struct{}{}
        workers.Go(func() {
            defer func() { <-slots }()
            v.StorageDailyPrice, _, _ = a.diskPrice(ctx, v.Ref, machine, 0, *v.PaidDataDiskGB)
        })
    }
}

func diskSizes(snapshot object) (*int, *int) {
    var machine object
    if json.Unmarshal(snapshot["machine_info_snapshot"], &machine) != nil {
        return nil, nil
    }
    return diskGB(machine, "max_instance_disk_size"), diskGB(snapshot, "expand_data_disk_size")
}

// Info can supplement a list row without making all Get callers fetch prices.
func (s *Standard) Info(ctx context.Context, ref cloud.Ref) (cloud.Instance, error) {
    row, err := s.listedInstance(ctx, ref)
    if err != nil {
        return cloud.Instance{}, err
    }
    v, err := s.instance(row)
    if err != nil || v.Status == "released" {
        return v, err
    }
    if snap, e := s.snapshotDetails(ctx, ref); e == nil {
        free, paid := diskSizes(snap)
        if free != nil && paid != nil && *free <= math.MaxInt-*paid {
            v.DataDiskGB, v.PaidDataDiskGB = new(*free+*paid), paid
        }
    }
    if v.PayMode == "payg" && v.PaidDataDiskGB != nil && *v.PaidDataDiskGB > 0 {
        v.StorageDailyPrice, _, _ = s.diskPrice(ctx, ref, text(row, "machine_id"), 0, *v.PaidDataDiskGB)
    }
    return v, ctx.Err()
}

func (s *Standard) QuoteDisk(ctx context.Context, ref cloud.Ref, target int) (cloud.DiskQuote, error) {
    q := cloud.DiskQuote{Instance: ref, TargetGB: target}
    row, err := s.listedInstance(ctx, ref)
    if err != nil {
        return q, err
    }
    v, err := s.instance(row)
    if err != nil {
        return q, err
    }
    if v.PayMode != "payg" || v.Status != "running" && v.Status != "stopped" {
        return q, &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
    }
    q.Machine = text(row, "machine_id")
    snapshot, err := s.snapshotDetails(ctx, ref)
    if err != nil {
        return q, err
    }
    free, paid := diskSizes(snapshot)
    if free == nil || *free <= 0 || paid == nil || *free > math.MaxInt-*paid || v.PaidDataDiskGB != nil && *v.PaidDataDiskGB != *paid || text(snapshot, "machine_id") != "" && text(snapshot, "machine_id") != q.Machine {
        return q, &cloud.APIError{Code: "INVALID_RESPONSE"}
    }
    q.FreeGB, q.CurrentGB = *free, *free+*paid
    if target < q.CurrentGB || int64(target) > math.MaxInt64>>30 {
        return q, &cloud.APIError{Code: "DISK_SIZE_UNAVAILABLE"}
    }
    delta := target - q.CurrentGB
    q.RestartRequired = v.Status == "running" && delta > 0
    if delta > 0 && *paid > 0 {
        q.CurrentPrice, _, err = s.diskPrice(ctx, ref, q.Machine, 0, *paid)
        if err != nil {
            return q, err
        }
    }
    price, limit, err := s.diskPrice(ctx, ref, q.Machine, delta, target-*free)
    if err != nil {
        return q, err
    }
    if limit == nil || *limit>>30 > math.MaxInt {
        return q, &cloud.APIError{Code: "INVALID_RESPONSE"}
    }
    q.MaxIncreaseGB, q.DailyPrice = int(*limit>>30), *price
    return q, nil
}

func (s *Standard) ExpandDisk(ctx context.Context, q cloud.DiskQuote) error {
    delta := q.TargetGB - q.CurrentGB
    if s.check(q.Instance) != nil || !validID.MatchString(q.Machine) || q.CurrentGB < q.FreeGB || q.FreeGB <= 0 || delta <= 0 || delta > q.MaxIncreaseGB || int64(q.TargetGB) > math.MaxInt64>>30 {
        return &cloud.APIError{Code: "BAD_REQUEST"}
    }
    _, err := s.request(ctx, "POST", "/api/v1/order/data_disk/change", diskRequest(q.Instance, q.Machine, delta, delta), true)
    return err
}

func (s *Standard) SetShutdown(ctx context.Context, ref cloud.Ref, at *time.Time) error {
    if err := s.check(ref); err != nil {
        return err
    }
    var value any
    if at != nil {
        if at.Second() != 0 || at.Nanosecond() != 0 || time.Until(*at) < time.Minute {
            return &cloud.APIError{Code: "BAD_REQUEST"}
        }
        value = at.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04")
    }
    _, err := s.request(ctx, "POST", "/api/v1/instance/timed/shutdown", map[string]any{"instance_uuid": ref.ID, "shutdown_at": value}, true)
    return err
}

func (s *Standard) Restart(ctx context.Context, ref cloud.Ref) error {
    if err := s.check(ref); err != nil {
        return err
    }
    _, err := s.request(ctx, "POST", "/api/v1/instance/restart", map[string]string{"instance_uuid": ref.ID}, true)
    return err
}

// Each host may include a different free allowance. Resolve the same target
// for stock filtering, price preview and the final order.
func resolveDisk(plan *cloud.Plan, offer *cloud.Offer) bool {
    if plan.DataDiskGB == 0 {
        return true
    }
    if offer == nil || offer.FreeDataDiskGB == nil || *offer.FreeDataDiskGB <= 0 || int64(plan.DataDiskGB) > math.MaxInt64>>30 {
        return false
    }
    extra := plan.DataDiskGB - *offer.FreeDataDiskGB
    if extra < 0 || plan.Clone != nil && (plan.Clone.DataDiskGB <= 0 || plan.DataDiskGB < plan.Clone.DataDiskGB || extra < plan.Clone.ExpandDataDiskGB) {
        return false
    }
    plan.AutoDL.ExpandDataDiskGB = extra
    return true
}
