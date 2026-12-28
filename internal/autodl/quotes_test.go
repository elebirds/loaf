package autodl

import (
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "net/http"
    "path/filepath"
    "slices"
    "strings"
    "sync"
    "sync/atomic"
    "testing"
    "testing/synctest"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

type quoteMachine struct {
    ID, Model  string
    Idle, Hint int
}

func hintedMachines(count int) []quoteMachine {
    rows := make([]quoteMachine, 0, count)
    for i := range count {
        rows = append(rows, quoteMachine{ID: fmt.Sprintf("m-%02d", i), Idle: 1, Hint: 1000 + i})
    }
    return rows
}

func quoteInventory(rows []quoteMachine) *http.Response {
    machines := make([]map[string]any, len(rows))
    for i, r := range rows {
        machines[i] = map[string]any{"machine_id": r.ID, "gpu_name": r.Model, "gpu_idle_num": r.Idle, "payg_price": r.Hint, "region_sign": "west"}
    }
    list, _ := json.Marshal(machines)
    return response(200, `{"code":"Success","data":{"list":`+string(list)+`}}`)
}

func quoteFixtureList(count int) *http.Response {
    return quoteInventory(hintedMachines(count))
}

func TestSearchWindowQuotesByBudgetAndRank(t *testing.T) {
    top := hintedMachines(25)
    for i := range top {
        top[i].Hint = 3000 + i*10
        if i >= 20 {
            top[i].Idle, top[i].Hint = 0, 100
        }
    }
    for i, hint := range map[int]int{17: 1100, 4: 1200, 19: 1300, 2: 1400, 11: 1500} {
        top[i].Hint = hint
    }
    bounded := hintedMachines(30)
    const quoteBudget = 25
    boundedIDs := make([]string, quoteBudget)
    for i, row := range bounded[:quoteBudget] {
        boundedIDs[i] = row.ID
    }
    pool := []quoteMachine{
        {"top-a", "RTX 4090", 1, 2500}, {"top-b", "RTX 4090", 1, 2400},
        {"maybe-top", "RTX 4090", 1, 2800}, {"pinned-x", "RTX 4090D", 1, 9999},
    }
    for i := range 6 {
        pool = append(pool, quoteMachine{fmt.Sprintf("d-%d", i), "RTX 4090D", 1, 1500 + i*10})
    }
    fallback := []quoteMachine{{"t1-a", "RTX 4090D", 1, 1600}, {"t1-b", "RTX 4090D", 1, 1700}}
    for i := range 8 {
        fallback = append(fallback, quoteMachine{fmt.Sprintf("over-%d", i), "RTX 4090", 1, 2500 + i*50})
    }
    discounts := []quoteMachine{{"student", "RTX 4090", 1, 2600}, {"full-price", "RTX 4090", 1, 2650}, {"outside-margin", "RTX 4090", 1, 3000}}
    tiers := func(first, second string) []cloud.PoolTier {
        return []cloud.PoolTier{
            {GPUModel: "RTX 4090", MaxComputeHourlyPrice: &cloud.Money{Amount: first, Currency: "CNY"}},
            {GPUModel: "RTX 4090D", MaxComputeHourlyPrice: &cloud.Money{Amount: second, Currency: "CNY"}},
        }
    }
    cap := &cloud.Money{Amount: "2.50", Currency: "CNY"}
    for _, tc := range []struct {
        name             string
        rows             []quoteMachine
        plan             cloud.Plan
        quoted, matches  []string
        prices           map[string]int
        checkDiscount    bool
        checkPoolRanking bool
    }{
        {name: "top K", rows: top, quoted: []string{"m-02", "m-04", "m-11", "m-17", "m-19"}},
        {name: "25 quote budget", rows: bounded, plan: cloud.Plan{QuoteLimit: quoteBudget}, quoted: boundedIDs},
        {name: "tier priority and pinned offer", rows: pool,
            plan:   cloud.Plan{OfferID: "pinned-x", Requirements: cloud.Requirements{Pool: tiers("2.60", "2.20")}},
            quoted: []string{"d-0", "maybe-top", "pinned-x", "top-a", "top-b"},
            prices: map[string]int{"top-a": 2500, "top-b": 2500}, checkPoolRanking: true},
        {name: "overpriced tier yields to fallback", rows: fallback,
            plan:   cloud.Plan{Requirements: cloud.Requirements{Pool: tiers("2.00", "1.80")}},
            quoted: []string{"t1-a", "t1-b"}, matches: []string{"t1-a", "t1-b"},
            prices: map[string]int{"t1-a": 1650, "t1-b": 1650}},
        {name: "member discount under global cap", rows: discounts,
            plan:   cloud.Plan{Requirements: cloud.Requirements{MaxComputeHourlyPrice: cap}},
            quoted: []string{"full-price", "student"}, matches: []string{"student"}, checkDiscount: true},
        {name: "member discount under tier cap", rows: discounts,
            plan:   cloud.Plan{Requirements: cloud.Requirements{Pool: []cloud.PoolTier{{GPUModel: "RTX 4090", MaxComputeHourlyPrice: cap}}}},
            quoted: []string{"full-price", "student"}, matches: []string{"student"}, checkDiscount: true},
    } {
        t.Run(tc.name, func(t *testing.T) {
            synctest.Test(t, func(t *testing.T) {
                var mu sync.Mutex
                var quoted, requestedModels []string
                inFlight, peak := 0, 0
                f := factory(t, func(r *http.Request) *http.Response {
                    var body struct {
                        Models []string `json:"gpu_type_name"`
                        ID     string   `json:"machine_id"`
                    }
                    if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
                        t.Error(err)
                        return response(400, `{"code":"InvalidParameter"}`)
                    }
                    switch r.URL.Path {
                    case "/api/v1/user/machine/list":
                        requestedModels = body.Models
                        return quoteInventory(tc.rows)
                    case "/api/v1/order/price/preview":
                        mu.Lock()
                        quoted = append(quoted, body.ID)
                        inFlight++
                        peak = max(peak, inFlight)
                        mu.Unlock()
                        time.Sleep(time.Second) // All runnable quotes in this batch overlap in fake time.
                        mu.Lock()
                        inFlight--
                        mu.Unlock()
                        switch body.ID {
                        case "student":
                            return response(200, `{"code":"Success","data":{"discount_list":[{"product_type":"instance","origin_price":2600,"total_reduction":260}]}}`)
                        case "full-price":
                            return quoteFixturePrice(2650, 0)
                        }
                        price := tc.prices[body.ID]
                        if price == 0 {
                            price = 2000
                        }
                        return quoteFixturePrice(price, 0)
                    default:
                        t.Errorf("unexpected quote fixture route %s", r.URL.Path)
                        return response(404, `{"code":"NotFound"}`)
                    }
                })
                provider, err := f.Open(t.Context(), "demo", account("standard"), "standard")
                if err != nil {
                    t.Fatal(err)
                }
                plan := tc.plan
                plan.Product, plan.Requirements.GPUCount = "standard", 1
                plan.Requirements.Regions = []string{"west"}
                page, err := provider.(cloud.Inventory).Search(t.Context(), plan, 100, 0)
                slices.Sort(quoted)
                if err != nil || len(page.Offers) != len(tc.rows) || !slices.Equal(quoted, tc.quoted) || peak != min(maxParallelQuotes, len(tc.quoted)) {
                    t.Fatalf("quotes=%v peak=%d offers=%d err=%v", quoted, peak, len(page.Offers), err)
                }
                for _, offer := range page.Offers {
                    if (offer.ComputeHourlyPrice != nil) != slices.Contains(tc.quoted, offer.ID) {
                        t.Fatalf("unexpected quote for %s: %v", offer.ID, offer.ComputeHourlyPrice)
                    }
                }
                selection := cloud.Select(page, plan)
                if tc.matches != nil {
                    var matches []string
                    for _, offer := range selection.Matches {
                        matches = append(matches, offer.ID)
                    }
                    if !slices.Equal(matches, tc.matches) {
                        t.Fatalf("matches %v, want %v", matches, tc.matches)
                    }
                }
                if tc.checkPoolRanking && (!slices.Equal(requestedModels, []string{"RTX 4090", "RTX 4090D"}) ||
                    len(selection.Matches) < 3 || selection.Matches[0].Model != "RTX 4090" || selection.Matches[1].Model != "RTX 4090") {
                    t.Fatalf("pool ranking or query models changed: %v %+v", requestedModels, selection.Matches)
                }
                if tc.checkDiscount && (selection.Matches[0].ComputeHourlyPrice.Amount != "2.340" ||
                    !slices.Contains(selection.Rejected["full-price"], "price") || !slices.Contains(selection.Rejected["outside-margin"], "price_unknown")) {
                    t.Fatalf("member discount or rejection reasons changed: %+v", selection)
                }
            })
        })
    }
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
        Regions:               []string{"west"},
        WaitTimeout:           new(cloud.WaitForever),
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
    plan := cloud.Plan{Requirements: cloud.Requirements{GPUCount: 1, Regions: []string{"west"}}}
    page, err := p.(cloud.Inventory).Search(t.Context(), plan, 100, 0)
    matches := cloud.Select(page, plan).Matches
    if err != nil || page.Examined != 3 || len(matches) != 1 || matches[0].ID != "m-02" || matches[0].ComputeHourlyPrice == nil {
        t.Fatal(page, matches, err)
    }
}

func TestAutoDLReportsFailedQuotesInCandidateOrder(t *testing.T) {
    for _, tc := range []struct {
        name, pinned string
        replies      []string
        want         string
        delay        time.Duration
    }{
        {"business rejection", "", []string{"InvalidParameter", "Unexpected"}, "InvalidParameter", 0},
        {"mixed failures", "", []string{"NoStock", "Busy", "Unexpected"}, "Unexpected", 0},
        {"longest retry", "", []string{"Busy", "Busy"}, "Busy", 2 * time.Second},
        {"stock race", "", []string{"NoStock"}, "NoStock", 0},
        {"pinned failure", "m-01", []string{"Success", "Unexpected"}, "Unexpected", 0},
    } {
        t.Run(tc.name, func(t *testing.T) {
            f := factory(t, func(r *http.Request) *http.Response {
                if r.URL.Path == "/api/v1/user/machine/list" {
                    return quoteFixtureList(len(tc.replies))
                }
                var body object
                var index int
                if json.NewDecoder(r.Body).Decode(&body) != nil {
                    t.Error("invalid price request")
                }
                if _, err := fmt.Sscanf(text(body, "machine_id"), "m-%d", &index); err != nil {
                    t.Error(err)
                }
                code := tc.replies[index]
                if code == "Success" {
                    return quoteFixturePrice(1000, 0)
                }
                res := response(200, fmt.Sprintf(`{"code":%q,"msg":"price refused"}`, code))
                if code == "Busy" {
                    res.StatusCode = 503
                    res.Header.Set("Retry-After", fmt.Sprint(index+1))
                }
                return res
            })
            p, err := f.Open(t.Context(), "demo", account("standard"), "standard")
            if err != nil {
                t.Fatal(err)
            }
            plan := cloud.Plan{OfferID: tc.pinned, Requirements: cloud.Requirements{GPUCount: 1, Regions: []string{"west"}}}
            page, err := p.(cloud.Inventory).Search(t.Context(), plan, 100, 0)
            var api *cloud.APIError
            if !errors.As(err, &api) || api.RawCode != tc.want || api.RawMessage != "price refused" || api.RetryAfter != tc.delay || len(page.Offers) != 0 {
                t.Fatal(page, api, err)
            }
        })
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
        plan := cloud.Plan{QuoteLimit: 8, Requirements: cloud.Requirements{GPUCount: 1, Regions: []string{"west"}}}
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
    plan := cloud.Plan{QuoteLimit: budget, Requirements: cloud.Requirements{GPUCount: 1, Regions: []string{"west"}}}
    _, err = p.(cloud.Inventory).Search(t.Context(), plan, 100, 0)
    var api *cloud.APIError
    if !errors.As(err, &api) || api.Code != "TRANSPORT" || !api.Transient || quotes.Load() != budget {
        t.Fatal(err, quotes.Load())
    }
}

func TestStandardCreateEnforcesPoolTierBudget(t *testing.T) {
    creates := 0
    f := factory(t, func(r *http.Request) *http.Response {
        if r.URL.Path == "/api/v1/order/price/preview" {
            // Requoted at 2.30 CNY/h, exceeding RTX 4090D<=2.2 cap.
            return response(200, `{"code":"Success","data":{"discount_list":[{"product_type":"instance","origin_price":2300,"total_reduction":0}]}}`)
        }
        creates++
        return response(200, `{"code":"Success","data":"should-not-create"}`)
    })
    p, err := f.Open(context.Background(), "demo", account("standard"), "standard")
    if err != nil {
        t.Fatal(err)
    }
    image := "base-img"
    req, err := cloud.Resolve(cloud.Ceiling{}, cloud.Profile{
        Pool:   []string{"RTX 4090<=2.6", "RTX 4090D<=2.2"},
        AutoDL: cloud.AutoDLProfile{Image: &image},
    })
    if err != nil {
        t.Fatal(err)
    }
    req.Product = "standard"
    _, err = p.Create(context.Background(), req, &cloud.Offer{ID: "m-1", Model: "RTX 4090D"})
    var api *cloud.APIError
    if !errors.As(err, &api) || api.Code != "OFFER_CHANGED" || !api.BeforeMutation || creates != 0 {
        t.Fatalf("expected pre-mutation OFFER_CHANGED without order, got err=%v creates=%d", err, creates)
    }
}
