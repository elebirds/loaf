package autodl

import (
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "net/http"
    "path/filepath"
    "strings"
    "sync"
    "sync/atomic"
    "testing"
    "testing/synctest"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

func quoteFixtureList(count int) *http.Response {
    rows := make([]string, 0, count)
    for i := range count {
        rows = append(rows, fmt.Sprintf(`{"machine_id":"m-%02d","gpu_idle_num":1,"payg_price":%d}`, i, 1000+i))
    }
    return response(200, `{"code":"Success","data":{"list":[`+strings.Join(rows, ",")+`]}}`)
}

func quoteFixturePrice(compute, disk int) *http.Response {
    return response(200, fmt.Sprintf(`{"code":"Success","data":{"discount_list":[
        {"product_type":"instance","origin_price":%d,"total_reduction":0},
        {"product_type":"data_disk","origin_price":%d,"total_reduction":0}
    ]}}`, compute, disk))
}

func TestAutoDLContinuousAcquireQuotesNextBatchAfterStaleOrOverBudgetOffers(t *testing.T) {
    var mu sync.Mutex
    quoted := map[string]int{}
    scans, creates := 0, 0
    f := factory(t, func(r *http.Request) *http.Response {
        switch r.URL.Path {
        case "/api/v1/user/machine/list":
            scans++
            return quoteFixtureList(13)
        case "/api/v1/order/price/preview":
            var body object
            _ = json.NewDecoder(r.Body).Decode(&body)
            id := text(body, "machine_id")
            mu.Lock()
            quoted[id]++
            mu.Unlock()
            switch id {
            case "m-00":
                return response(200, `{"code":"NoStock","data":null}`)
            case "m-01":
                return response(200, `{"code":"InvalidParameter","data":null}`)
            case "m-02":
                return quoteFixturePrice(1500, 600) // Storage cap fails.
            case "m-05":
                return quoteFixturePrice(1500, 200)
            default:
                return quoteFixturePrice(2500, 200) // Compute cap fails.
            }
        case "/api/v1/order/instance/create/payg":
            creates++
            var body struct {
                Instance object `json:"instance_info"`
            }
            _ = json.NewDecoder(r.Body).Decode(&body)
            if id := text(body.Instance, "machine_id"); id != "m-05" {
                t.Fatalf("attempted to create on %q", id)
            }
            return response(200, `{"code":"Success","data":"created-instance"}`)
        }
        return response(404, `{"code":"NotFound"}`)
    })
    svc := cloud.Service{Open: f.Open, Receipts: cloud.Receipts{Dir: filepath.Join(t.TempDir(), "receipts")}, Wait: func(context.Context, time.Duration) error {
        t.Error("matching second quote batch did not avoid a rescan")
        return context.Canceled
    }}
    plan, err := cloud.Resolve(cloud.Ceiling{}, cloud.Profile{
        Continuous:            new(true),
        MaxComputeHourlyPrice: new("2.00"),
        MaxStorageDailyPrice:  new("0.50"),
        AutoDL:                cloud.AutoDLProfile{Image: new("image")},
    })
    if err != nil {
        t.Fatal(err)
    }
    plan.Product = "standard"
    r, err := svc.Acquire(t.Context(), cloud.AcquireInput{
        Account: "demo", Settings: account("standard"), Target: "gpu", Plan: plan, Limit: 100,
    }, nil)
    if err != nil || r.Instance == nil || r.Instance.ID != "created-instance" || scans != 1 || creates != 1 {
        t.Fatal(r, err, scans, creates)
    }
    if len(quoted) != 10 || quoted["m-05"] != 2 {
        t.Fatal("expected two quote batches plus one re-quote of the selected offer", quoted)
    }
}

func TestAutoDLQuoteFailuresCannotMatchEvenWithoutPriceCaps(t *testing.T) {
    f := factory(t, func(r *http.Request) *http.Response {
        if r.URL.Path == "/api/v1/user/machine/list" {
            return quoteFixtureList(3)
        }
        var body object
        _ = json.NewDecoder(r.Body).Decode(&body)
        switch text(body, "machine_id") {
        case "m-00":
            return response(200, `{"code":"NoStock","data":null}`)
        case "m-01":
            return response(200, `{"code":"OtherOfferError","data":null}`)
        default:
            return quoteFixturePrice(1400, 0)
        }
    })
    p, err := f.Open(t.Context(), "demo", account("standard"), "standard")
    if err != nil {
        t.Fatal(err)
    }
    plan := cloud.Plan{Requirements: cloud.Requirements{GPUCount: 1}}
    page, err := p.(cloud.Inventory).Search(t.Context(), plan, 100, 0)
    matches := cloud.Select(page, plan).Matches
    if err != nil || page.Examined != 3 || len(matches) != 1 || matches[0].ID != "m-02" || matches[0].ComputeHourlyPrice == nil {
        t.Fatal(page, matches, err)
    }
}

func TestAutoDLQuoteAuthFailureCancelsSiblingsAndStopsSearch(t *testing.T) {
    synctest.Test(t, func(t *testing.T) {
        started := make(chan struct{})
        var canceled, laterBatch atomic.Bool
        f := factory(t, func(r *http.Request) *http.Response {
            if r.URL.Path == "/api/v1/user/machine/list" {
                return quoteFixtureList(8)
            }
            var body object
            _ = json.NewDecoder(r.Body).Decode(&body)
            switch id := text(body, "machine_id"); id {
            case "m-00":
                <-started
                return response(401, `{"code":"TokenExpired","data":null}`)
            case "m-01":
                close(started)
                <-r.Context().Done()
                canceled.Store(true)
            default:
                if id >= "m-05" {
                    laterBatch.Store(true)
                }
            }
            return quoteFixturePrice(1000, 0)
        })
        p, err := f.Open(t.Context(), "demo", account("standard"), "standard")
        if err != nil {
            t.Fatal(err)
        }
        s := p.(*Standard)
        s.session = &cloud.Session{Digest: strings.Repeat("a", 40)}
        s.refresh = func(context.Context, cloud.LoginInput) (cloud.Session, error) {
            return cloud.Session{}, &cloud.APIError{Code: "AUTH_FAILED"}
        }
        plan := cloud.Plan{QuoteLimit: 8, Requirements: cloud.Requirements{GPUCount: 1}}
        at := time.Now()
        _, err = s.Search(t.Context(), plan, 100, 0)
        var api *cloud.APIError
        if !errors.As(err, &api) || api.Code != "AUTH_FAILED" || !canceled.Load() || laterBatch.Load() || time.Since(at) != 0 {
            t.Fatal(err, canceled.Load(), laterBatch.Load(), time.Since(at))
        }
    })
}

func TestAutoDLQuoteTransportFailureUsesOnlyTheSearchBudget(t *testing.T) {
    var quotes atomic.Int32
    f := Factory{HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
        if r.URL.Path == "/api/v1/user/machine/list" {
            return quoteFixtureList(10), nil
        }
        quotes.Add(1)
        return nil, errors.New("fixture network failure")
    })}, LookupEnv: func(string) (string, bool) { return "fixture-token", true }}
    p, err := f.Open(t.Context(), "demo", account("standard"), "standard")
    if err != nil {
        t.Fatal(err)
    }
    const budget = 6
    plan := cloud.Plan{QuoteLimit: budget, Requirements: cloud.Requirements{GPUCount: 1}}
    _, err = p.(cloud.Inventory).Search(t.Context(), plan, 100, 0)
    var api *cloud.APIError
    if !errors.As(err, &api) || api.Code != "TRANSPORT" || !api.Transient || quotes.Load() != budget {
        t.Fatal(err, quotes.Load())
    }
}
