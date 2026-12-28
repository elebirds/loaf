package cloud

import (
    "context"
    "reflect"
    "testing"
    "time"
)

type pagedStock struct {
    *fakeStock
    offsets []int
    windows func(int) InventoryPage
}

func (p *pagedStock) Search(_ context.Context, _ Plan, limit, offset int) (InventoryPage, error) {
    if limit != 100 {
        panic("limit changed")
    }
    p.offsets = append(p.offsets, offset)
    return p.windows(offset), nil
}
func TestPagedAcquisitionRotatesAndCreatesWithoutRescan(t *testing.T) {
    p := &pagedStock{fakeStock: &fakeStock{fakeProvider: &fakeProvider{}}}
    p.windows = func(offset int) InventoryPage {
        if offset == 0 {
            return InventoryPage{Examined: 100, HasMore: true, NextOffset: 100}
        }
        return InventoryPage{Examined: 1, ScanOffset: 100, Offers: []Offer{{ID: "later-host", GPUCount: 1, Available: ptr(true), ComputeHourlyPrice: &Money{Amount: "2", Currency: "CNY"}}}}
    }
    s, in := serviceFixture(t, p)
    in.Plan.WaitTimeout = WaitForever
    in.Plan.Requirements.MaxComputeHourlyPrice = &Money{Amount: "3", Currency: "CNY"}
    s.Wait = func(context.Context, time.Duration) error { return nil }
    receipt, err := s.Acquire(context.Background(), in, nil)
    if err != nil || receipt.Offer == nil || receipt.Offer.ID != "later-host" || p.creates != 1 || !reflect.DeepEqual(p.offsets, []int{0, 100}) {
        t.Fatal(receipt, err, p.offsets)
    }
}
func TestPinnedLaterWindowNeverSubstitutesOtherOffer(t *testing.T) {
    p := &pagedStock{fakeStock: &fakeStock{fakeProvider: &fakeProvider{}}}
    p.windows = func(offset int) InventoryPage {
        return InventoryPage{Examined: 1, ScanOffset: offset, Offers: []Offer{{ID: "replacement", GPUCount: 1, Available: ptr(true), ComputeHourlyPrice: &Money{Amount: "2", Currency: "CNY"}}}}
    }
    s, in := serviceFixture(t, p)
    in.Plan.OfferID = "wanted"
    in.Plan.InventoryOffset = 150
    in.Plan.Requirements.MaxComputeHourlyPrice = &Money{Amount: "3", Currency: "CNY"}
    receipt, err := s.Acquire(context.Background(), in, nil)
    if errorCode(err) != "NO_MATCH" || p.creates != 0 || receipt.Instance != nil || !reflect.DeepEqual(p.offsets, []int{150}) {
        t.Fatal(receipt, err, p.offsets)
    }
}
func TestPagedWatchWrapsWithoutClaimingSnapshot(t *testing.T) {
    p := &pagedStock{fakeStock: &fakeStock{fakeProvider: &fakeProvider{}}}
    p.windows = func(offset int) InventoryPage {
        if offset == 0 {
            return InventoryPage{Examined: 100, HasMore: true, NextOffset: 100}
        }
        return InventoryPage{Examined: 1, ScanOffset: 100}
    }
    s, in := serviceFixture(t, p)
    in.Plan.WaitTimeout = "1h"
    ctx, cancel := context.WithCancel(context.Background())
    defer cancel()
    s.Wait = func(context.Context, time.Duration) error {
        if len(p.offsets) >= 3 {
            cancel()
        }
        return ctx.Err()
    }
    _, _ = s.Search(ctx, p, in.Plan, 100, false, nil)
    if !reflect.DeepEqual(p.offsets, []int{0, 100, 0}) {
        t.Fatal(p.offsets)
    }
}

func TestQuoteStockRaceOnlyContinuesWhenWaiting(t *testing.T) {
    p := &fakeStock{fakeProvider: &fakeProvider{}}
    s, in := serviceFixture(t, p)
    p.search = func(n int) (InventoryPage, error) {
        if n <= 2 {
            return InventoryPage{}, &APIError{Code: "NO_STOCK", NoStock: true, RawCode: "NoStock", RawMessage: "just sold"}
        }
        return InventoryPage{Offers: []Offer{{ID: "next", GPUCount: 1, Available: ptr(true), ComputeHourlyPrice: &Money{Amount: "1", Currency: "CNY"}}}}, nil
    }
    if _, err := s.Acquire(t.Context(), in, nil); errorCode(err) != "NO_STOCK" || Diagnostic(err).ProviderMessage != "just sold" || p.creates != 0 {
        t.Fatal(err, p.creates)
    }
    in.Plan.WaitTimeout = "1m"
    s.Wait = func(context.Context, time.Duration) error { return nil }
    r, err := s.Acquire(t.Context(), in, nil)
    if err != nil || r.Status != "created" || r.Attempts != 1 || p.searches != 3 || p.creates != 1 {
        t.Fatal(r, err, p.searches, p.creates)
    }
}
