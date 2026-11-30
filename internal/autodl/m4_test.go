package autodl

import (
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "net/http"
    "slices"
    "strings"
    "sync"
    "sync/atomic"
    "testing"
    "testing/synctest"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

func TestSearchWindowTopKParallelQuotes(t *testing.T) {
    // 20 eligible machines with payg_price hints scattered out of order, plus 5 out-of-stock rows.
    // Cheapest 5 by payg_price: m-17 (1100), m-04 (1200), m-19 (1300), m-02 (1400), m-11 (1500).
    prices := map[int]int{17: 1100, 4: 1200, 19: 1300, 2: 1400, 11: 1500}
    rows := make([]string, 0, 25)
    for i := 0; i < 20; i++ {
        p := 3000 + i*10
        if cheap, ok := prices[i]; ok {
            p = cheap
        }
        rows = append(rows, fmt.Sprintf(`{"machine_id":"m-%02d","gpu_name":"RTX 4090","chip_corp":"nvidia","gpu_idle_num":1,"payg_price":%d,"region_sign":"west"}`, i, p))
    }
    for i := 20; i < 25; i++ {
        rows = append(rows, fmt.Sprintf(`{"machine_id":"m-%02d","gpu_name":"RTX 4090","chip_corp":"nvidia","gpu_idle_num":0,"payg_price":100,"region_sign":"west"}`, i))
    }
    listJSON := `{"code":"Success","data":{"list":[` + strings.Join(rows, ",") + `],"result_total":25}}`

    var quoteCalls atomic.Int32
    var inFlight atomic.Int32
    var maxInFlight atomic.Int32
    var mu sync.Mutex
    quotedIDs := []string{}
    barrier := make(chan struct{})
    var barrierOnce sync.Once

    f := factory(t, func(r *http.Request) *http.Response {
        switch r.URL.Path {
        case "/api/v1/user/machine/list":
            return response(200, listJSON)
        case "/api/v1/order/price/preview":
            var body object
            _ = json.NewDecoder(r.Body).Decode(&body)
            id := text(body, "machine_id")
            cur := inFlight.Add(1)
            for {
                prev := maxInFlight.Load()
                if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
                    break
                }
            }
            // Wait briefly until at least 2 goroutines overlap to prove parallel execution.
            if cur >= 2 {
                barrierOnce.Do(func() { close(barrier) })
            }
            select {
            case <-barrier:
            case <-time.After(200 * time.Millisecond):
            }
            inFlight.Add(-1)
            quoteCalls.Add(1)
            mu.Lock()
            quotedIDs = append(quotedIDs, id)
            mu.Unlock()
            return response(200, `{"code":"Success","data":{"discount_list":[{"product_type":"instance","origin_price":2000,"total_reduction":0}]}}`)
        default:
            t.Fatalf("unexpected path: %s", r.URL.Path)
            return nil
        }
    })
    p, err := f.Open(context.Background(), "demo", account("standard"), "standard")
    if err != nil {
        t.Fatal(err)
    }
    req := cloud.Plan{Product: "standard", Requirements: cloud.Requirements{GPUCount: 1}, WaitTimeout: "0s", PollInterval: "2s"}
    page, err := p.(cloud.Inventory).Search(context.Background(), req, 100, 0)
    if err != nil {
        t.Fatal(err)
    }
    if quoteCalls.Load() != maxParallelQuotes {
        t.Fatalf("expected %d quote calls, got %d", maxParallelQuotes, quoteCalls.Load())
    }
    if maxInFlight.Load() < 2 {
        t.Fatalf("expected parallel quotes, max in-flight was %d", maxInFlight.Load())
    }
    slices.Sort(quotedIDs)
    want := []string{"m-02", "m-04", "m-11", "m-17", "m-19"}
    if !slices.Equal(quotedIDs, want) {
        t.Fatalf("quoted wrong Top-K machines: got %v, want %v", quotedIDs, want)
    }
    quotedCount := 0
    for _, offer := range page.Offers {
        if offer.ComputeHourlyPrice != nil {
            quotedCount++
        }
    }
    if quotedCount != maxParallelQuotes || len(page.Offers) != 25 {
        t.Fatalf("unexpected offers: total=%d quoted=%d", len(page.Offers), quotedCount)
    }
}

func TestSearchWindowQuoteLimitKeepsConcurrencyBounded(t *testing.T) {
    synctest.Test(t, func(t *testing.T) {
        const quoteLimit = 25
        rows := make([]string, 0, quoteLimit+5)
        for i := range quoteLimit + 5 {
            rows = append(rows, fmt.Sprintf(`{"machine_id":"m-%02d","gpu_idle_num":1,"payg_price":%d}`, i, 1000+i))
        }
        listJSON := `{"code":"Success","data":{"list":[` + strings.Join(rows, ",") + `]}}`
        var mu sync.Mutex
        calls, inFlight, maxInFlight := 0, 0, 0
        f := factory(t, func(r *http.Request) *http.Response {
            switch r.URL.Path {
            case "/api/v1/user/machine/list":
                return response(200, listJSON)
            case "/api/v1/order/price/preview":
                mu.Lock()
                calls++
                inFlight++
                maxInFlight = max(maxInFlight, inFlight)
                mu.Unlock()
                // Fake time advances only after all runnable quotes have started.
                time.Sleep(time.Second)
                mu.Lock()
                inFlight--
                mu.Unlock()
                return response(200, `{"code":"Success","data":{"discount_list":[{"product_type":"instance","origin_price":1000,"total_reduction":0}]}}`)
            default:
                return response(404, `{"code":"NotFound"}`)
            }
        })
        ctx := context.Background()
        p, err := f.Open(ctx, "demo", account("standard"), "standard")
        if err != nil {
            t.Fatal(err)
        }
        req := cloud.Plan{Product: "standard", QuoteLimit: quoteLimit, Requirements: cloud.Requirements{GPUCount: 1}}
        page, err := p.(cloud.Inventory).Search(ctx, req, 100, 0)
        if err != nil {
            t.Fatal(err)
        }
        if calls != quoteLimit || maxInFlight != maxParallelQuotes || len(page.Offers) != len(rows) {
            t.Fatalf("quotes=%d, max in flight=%d, offers=%d", calls, maxInFlight, len(page.Offers))
        }
        for i, offer := range page.Offers {
            if (offer.ComputeHourlyPrice != nil) != (i < quoteLimit) {
                t.Fatalf("offer %s has quote %v; want quoted=%v", offer.ID, offer.ComputeHourlyPrice, i < quoteLimit)
            }
        }
    })
}

func TestSearchWindowQuotesPotentialMemberDiscounts(t *testing.T) {
    cap := &cloud.Money{Amount: "2.50", Currency: "CNY"}
    for _, tc := range []struct {
        name string
        req  cloud.Requirements
    }{
        {"global_cap", cloud.Requirements{GPUCount: 1, MaxComputeHourlyPrice: cap}},
        {"pool_tier_cap", cloud.Requirements{GPUCount: 1, Pool: []cloud.PoolTier{{GPUModel: "RTX 4090", MaxComputeHourlyPrice: cap}}}},
    } {
        t.Run(tc.name, func(t *testing.T) {
            f := factory(t, func(r *http.Request) *http.Response {
                switch r.URL.Path {
                case "/api/v1/user/machine/list":
                    return response(200, `{"code":"Success","data":{"list":[
                        {"machine_id":"student","gpu_name":"RTX 4090","gpu_idle_num":1,"payg_price":2600},
                        {"machine_id":"full-price","gpu_name":"RTX 4090","gpu_idle_num":1,"payg_price":2650},
                        {"machine_id":"outside-margin","gpu_name":"RTX 4090","gpu_idle_num":1,"payg_price":3000}
                    ]}}`)
                case "/api/v1/order/price/preview":
                    var body object
                    _ = json.NewDecoder(r.Body).Decode(&body)
                    switch text(body, "machine_id") {
                    case "student":
                        return response(200, `{"code":"Success","data":{"discount_list":[{"product_type":"instance","origin_price":2600,"total_reduction":260}]}}`)
                    case "full-price":
                        return response(200, `{"code":"Success","data":{"discount_list":[{"product_type":"instance","origin_price":2650,"total_reduction":0}]}}`)
                    }
                }
                return response(404, `{"code":"NotFound"}`)
            })
            ctx := context.Background()
            p, err := f.Open(ctx, "demo", account("standard"), "standard")
            if err != nil {
                t.Fatal(err)
            }
            req := cloud.Plan{Product: "standard", Requirements: tc.req}
            page, err := p.(cloud.Inventory).Search(ctx, req, 100, 0)
            if err != nil {
                t.Fatal(err)
            }
            result := cloud.Select(page, req)
            if len(result.Matches) != 1 || result.Matches[0].ID != "student" || result.Matches[0].ComputeHourlyPrice == nil || result.Matches[0].ComputeHourlyPrice.Amount != "2.340" {
                t.Fatalf("expected only the verified member discount to match: %+v", result)
            }
            if !slices.Contains(result.Rejected["full-price"], "price") || !slices.Contains(result.Rejected["outside-margin"], "price_unknown") {
                t.Fatalf("expected live price rejection and skipped over-margin quote: %v", result.Rejected)
            }
        })
    }
}

func TestSearchWindowPoolPriorityAndPinnedOfferRanking(t *testing.T) {
    // Exact tier 0 hints rank ahead of tier 1. A possible tier 0 discount
    // does not displace those within-budget hints or the pinned offer.
    rows := []string{}
    for i := 0; i < 6; i++ {
        rows = append(rows, fmt.Sprintf(`{"machine_id":"d-%d","gpu_name":"RTX 4090D","chip_corp":"nvidia","gpu_idle_num":1,"payg_price":%d,"region_sign":"west"}`, i, 1500+i*10))
    }
    rows = append(rows,
        `{"machine_id":"top-a","gpu_name":"RTX 4090","chip_corp":"nvidia","gpu_idle_num":1,"payg_price":2500,"region_sign":"west"}`,
        `{"machine_id":"top-b","gpu_name":"RTX 4090","chip_corp":"nvidia","gpu_idle_num":1,"payg_price":2400,"region_sign":"west"}`,
        `{"machine_id":"maybe-top","gpu_name":"RTX 4090","chip_corp":"nvidia","gpu_idle_num":1,"payg_price":2800,"region_sign":"west"}`,
        `{"machine_id":"pinned-x","gpu_name":"RTX 4090D","chip_corp":"nvidia","gpu_idle_num":1,"payg_price":9999,"region_sign":"west"}`,
    )
    listJSON := `{"code":"Success","data":{"list":[` + strings.Join(rows, ",") + `]}}`

    var mu sync.Mutex
    quoted := map[string]bool{}
    var queriedModels []string
    f := factory(t, func(r *http.Request) *http.Response {
        var body map[string]any
        _ = json.NewDecoder(r.Body).Decode(&body)
        if r.URL.Path == "/api/v1/user/machine/list" {
            if rawModels, ok := body["gpu_type_name"].([]any); ok {
                for _, m := range rawModels {
                    queriedModels = append(queriedModels, fmt.Sprint(m))
                }
            }
            return response(200, listJSON)
        }
        id := fmt.Sprint(body["machine_id"])
        mu.Lock()
        quoted[id] = true
        mu.Unlock()
        price := 2000
        if id == "top-a" || id == "top-b" {
            price = 2500
        }
        return response(200, fmt.Sprintf(`{"code":"Success","data":{"discount_list":[{"product_type":"instance","origin_price":%d,"total_reduction":0}]}}`, price))
    })
    p, err := f.Open(context.Background(), "demo", account("standard"), "standard")
    if err != nil {
        t.Fatal(err)
    }
    req, err := cloud.Resolve(cloud.Ceiling{}, cloud.Profile{
        Pool: []string{"RTX 4090<=2.6", "RTX 4090D<=2.2"},
    })
    if err != nil {
        t.Fatal(err)
    }
    req.Product = "standard"
    req.OfferID = "pinned-x"
    page, err := p.(cloud.Inventory).Search(context.Background(), req, 100, 0)
    if err != nil {
        t.Fatal(err)
    }
    if !slices.Equal(queriedModels, []string{"RTX 4090", "RTX 4090D"}) {
        t.Fatalf("pool models not sent to search API: %v", queriedModels)
    }
    if !quoted["pinned-x"] || !quoted["top-a"] || !quoted["top-b"] || quoted["maybe-top"] || len(quoted) != maxParallelQuotes {
        t.Fatalf("expected pinned offer then within-budget candidates in Top-5, got %v", quoted)
    }
    // Verify Select orders tier 0 (RTX 4090 @ 2.50) before cheaper tier 1 (RTX 4090D @ 2.00).
    selected := cloud.Select(page, req)
    if len(selected.Matches) < 3 || selected.Matches[0].Model != "RTX 4090" || selected.Matches[1].Model != "RTX 4090" {
        t.Fatalf("expected tier 0 RTX 4090 ranked first, got %+v", selected.Matches)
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

func TestSilentSessionRefreshOn401AndTokenExpired(t *testing.T) {
    for _, mode := range []string{"http401", "token_expired"} {
        t.Run(mode, func(t *testing.T) {
            digest := strings.Repeat("a", 40)
            savedTokens := []string{}
            var loginCalls atomic.Int32
            var quoteCalls atomic.Int32

            f := Factory{
                HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
                    switch r.URL.Path {
                    case "/api/v1/user/detail":
                        tok := r.Header.Get("Authorization")
                        if tok != "old-token" && tok != "fresh-token" {
                            return response(401, `{"code":"InvalidToken","data":null}`), nil
                        }
                        return response(200, `{"code":"Success","data":{"uuid":"u-1","username":"13800000000"}}`), nil
                    case "/api/v1/login_failed/count":
                        return response(200, `{"code":"Success","data":{"sms_2fa":false,"pv":0}}`), nil
                    case "/api/v1/new_login":
                        loginCalls.Add(1)
                        return response(200, `{"code":"Success","data":{"ticket":"t-1","user":{"uuid":"u-1","username":"13800000000"}}}`), nil
                    case "/api/v1/passport":
                        return response(200, `{"code":"Success","data":{"token":"fresh-token"}}`), nil
                    case "/api/v1/user/machine/list":
                        rows := []string{}
                        for i := 0; i < 5; i++ {
                            rows = append(rows, fmt.Sprintf(`{"machine_id":"m-%d","gpu_name":"RTX 4090","chip_corp":"nvidia","gpu_idle_num":1,"region_sign":"west"}`, i))
                        }
                        return response(200, `{"code":"Success","data":{"list":[`+strings.Join(rows, ",")+`],"result_total":5}}`), nil
                    case "/api/v1/order/price/preview":
                        quoteCalls.Add(1)
                        if r.Header.Get("Authorization") == "old-token" {
                            if mode == "http401" {
                                return response(401, `{"code":"TokenExpired","data":null}`), nil
                            }
                            return response(200, `{"code":"TokenExpired","data":null}`), nil
                        }
                        if r.Header.Get("Authorization") != "fresh-token" {
                            return response(401, `{"code":"InvalidToken","data":null}`), nil
                        }
                        return response(200, `{"code":"Success","data":{"discount_list":[{"product_type":"instance","origin_price":2100,"total_reduction":0}]}}`), nil
                    default:
                        return response(404, `{"code":"NotFound"}`), nil
                    }
                })},
                ReadSession: func(context.Context, cloud.CredentialRef) (cloud.Session, error) {
                    return cloud.Session{
                        Identity:  cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
                        Username:  "13800000000",
                        PhoneArea: "+86",
                        DeviceID:  "dev-1",
                        Token:     "old-token",
                        Digest:    digest,
                        Standard:  true,
                    }, nil
                },
                SaveSession: func(_ context.Context, _ cloud.Account, s cloud.Session) error {
                    savedTokens = append(savedTokens, s.Token)
                    return nil
                },
            }
            a := cloud.Account{
                Provider:       "autodl",
                DefaultProduct: "standard",
                Credential: cloud.CredentialRef{
                    Mode:     "session",
                    Key:      "s_1234567890abcdef",
                    Store:    "keyring",
                    Identity: cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
                },
            }
            p, err := f.Open(context.Background(), "demo", a, "standard")
            if err != nil {
                t.Fatal(err)
            }
            req := cloud.Plan{Product: "standard", Requirements: cloud.Requirements{GPUCount: 1}, WaitTimeout: "0s", PollInterval: "2s"}
            page, err := p.(cloud.Inventory).Search(context.Background(), req, 100, 0)
            if err != nil {
                t.Fatalf("expected seamless refresh, got %v", err)
            }
            if loginCalls.Load() != 1 {
                t.Fatalf("expected exactly 1 deduplicated login refresh across 5 parallel quotes, got %d", loginCalls.Load())
            }
            if len(savedTokens) != 1 || savedTokens[0] != "fresh-token" {
                t.Fatalf("expected refreshed token persisted once, got %v", savedTokens)
            }
            for _, o := range page.Offers {
                if o.ComputeHourlyPrice == nil || o.ComputeHourlyPrice.Amount != "2.100" {
                    t.Fatalf("missing quote after refresh: %+v", o)
                }
            }
        })
    }
}

func TestSessionRefreshStopsOnChallengeWithoutLooping(t *testing.T) {
    for _, tc := range []struct {
        name      string
        preflight string
        loginResp string
        wantCode  string
        wantLog   int32
    }{
        {"sms_2fa", `{"code":"Success","data":{"sms_2fa":true,"pv":0}}`, "", "AUTH_CHALLENGE_REQUIRED", 0},
        {"captcha_pv", `{"code":"Success","data":{"sms_2fa":false,"pv":3}}`, "", "AUTH_CHALLENGE_REQUIRED", 0},
        {"login_captcha_code", `{"code":"Success","data":{"sms_2fa":false,"pv":0}}`, `{"code":"NeedCaptcha","data":null}`, "AUTH_CHALLENGE_REQUIRED", 1},
    } {
        t.Run(tc.name, func(t *testing.T) {
            var preflightCalls, loginCalls, listCalls atomic.Int32
            f := Factory{
                HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
                    switch r.URL.Path {
                    case "/api/v1/user/detail":
                        return response(200, `{"code":"Success","data":{"uuid":"u-1","username":"13800000000"}}`), nil
                    case "/api/v1/login_failed/count":
                        preflightCalls.Add(1)
                        return response(200, tc.preflight), nil
                    case "/api/v1/new_login":
                        loginCalls.Add(1)
                        return response(200, tc.loginResp), nil
                    case "/api/v1/instance":
                        listCalls.Add(1)
                        return response(401, `{"code":"TokenExpired","data":null}`), nil
                    default:
                        return response(404, `{}`), nil
                    }
                })},
                ReadSession: func(context.Context, cloud.CredentialRef) (cloud.Session, error) {
                    return cloud.Session{
                        Identity:  cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
                        Username:  "13800000000",
                        PhoneArea: "+86",
                        DeviceID:  "dev-1",
                        Token:     "expired-token",
                        Digest:    strings.Repeat("b", 40),
                        Standard:  true,
                    }, nil
                },
            }
            a := cloud.Account{
                Provider:       "autodl",
                DefaultProduct: "standard",
                Credential: cloud.CredentialRef{
                    Mode:     "session",
                    Key:      "s_1234567890abcdef",
                    Store:    "file",
                    Identity: cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
                },
            }
            p, err := f.Open(context.Background(), "demo", a, "standard")
            if err != nil {
                t.Fatal(err)
            }
            _, err = p.List(context.Background(), 10)
            var api *cloud.APIError
            if !errors.As(err, &api) || api.Code != tc.wantCode || preflightCalls.Load() != 1 || loginCalls.Load() != tc.wantLog || listCalls.Load() != 1 {
                t.Fatalf("got err=%v preflight=%d login=%d list=%d", err, preflightCalls.Load(), loginCalls.Load(), listCalls.Load())
            }
        })
    }
}

func TestStartNoGPUAndReleaseAcrossProducts(t *testing.T) {
    t.Run("standard_main_and_sub", func(t *testing.T) {
        for _, sub := range []bool{false, true} {
            prefix := "/api/v1/instance"
            a := account("standard")
            if sub {
                prefix = "/api/v1/sub_user/instance"
                a.Credential.Identity = cloud.Identity{Kind: "sub", ID: "123", Username: "student@master"}
            }
            calls := []string{}
            f := factory(t, func(r *http.Request) *http.Response {
                if r.URL.Path == "/api/v1/sub_user" {
                    return response(200, `{"code":"Success","data":{"uuid":"parent","id":123,"sub_name":"student@master","roles":{"instance":"all","instance_pro":"all"}}}`)
                }
                var body map[string]string
                _ = json.NewDecoder(r.Body).Decode(&body)
                calls = append(calls, r.URL.Path+":"+body["instance_uuid"]+":"+body["payload"])
                return response(200, `{"code":"Success","data":null}`)
            })
            p, err := f.Open(context.Background(), "demo", a, "standard")
            if err != nil {
                t.Fatal(err)
            }
            id := ref("standard", "inst-1")
            if err := p.(cloud.OptionStarter).StartWithOptions(context.Background(), id, cloud.StartOptions{NoGPU: true}); err != nil {
                t.Fatal(err)
            }
            if err := p.(cloud.Releaser).Release(context.Background(), id); err != nil {
                t.Fatal(err)
            }
            want := []string{prefix + "/power_on:inst-1:non_gpu", prefix + "/release:inst-1:"}
            if !slices.Equal(calls, want) {
                t.Fatalf("sub=%v got calls %v, want %v", sub, calls, want)
            }
        }
    })

    t.Run("webpro_nogpu_and_release", func(t *testing.T) {
        calls := []string{}
        f := factory(t, func(r *http.Request) *http.Response {
            var body map[string]string
            _ = json.NewDecoder(r.Body).Decode(&body)
            calls = append(calls, r.URL.Host+r.URL.Path+":"+body["payload"])
            return response(200, `{"code":"Success","data":null}`)
        })
        p, err := f.Open(context.Background(), "demo", account("standard"), "pro")
        if err != nil {
            t.Fatal(err)
        }
        id := ref("pro", "pro-1")
        if err := p.(cloud.OptionStarter).StartWithOptions(context.Background(), id, cloud.StartOptions{NoGPU: true}); err != nil {
            t.Fatal(err)
        }
        if err := p.(cloud.Releaser).Release(context.Background(), id); err != nil {
            t.Fatal(err)
        }
        want := []string{"www.autodl.com/api/v1/instance/pro/power_on:non_gpu", "www.autodl.com/api/v1/instance/pro/release:"}
        if !slices.Equal(calls, want) {
            t.Fatalf("got %v, want %v", calls, want)
        }
    })

    t.Run("pro_developer_rejects_nogpu_and_supports_release", func(t *testing.T) {
        calls := []string{}
        f := factory(t, func(r *http.Request) *http.Response {
            var body map[string]string
            _ = json.NewDecoder(r.Body).Decode(&body)
            calls = append(calls, r.URL.Host+r.URL.Path+":"+body["instance_uuid"])
            return response(200, `{"code":"Success","data":null}`)
        })
        p, err := f.Open(context.Background(), "demo", account("pro"), "pro")
        if err != nil {
            t.Fatal(err)
        }
        id := ref("pro", "pro-dev-1")
        err = p.(cloud.OptionStarter).StartWithOptions(context.Background(), id, cloud.StartOptions{NoGPU: true})
        var api *cloud.APIError
        if !errors.As(err, &api) || api.Code != "UNSUPPORTED_CAPABILITY" || len(calls) != 0 {
            t.Fatalf("expected UNSUPPORTED_CAPABILITY without HTTP call, got err=%v calls=%v", err, calls)
        }
        if err := p.(cloud.Releaser).Release(context.Background(), id); err != nil {
            t.Fatal(err)
        }
        if !slices.Equal(calls, []string{"api.autodl.com/api/v1/dev/instance/pro/release:pro-dev-1"}) {
            t.Fatalf("unexpected release call: %v", calls)
        }
    })
}

func TestCloneSourceExtractsGPUModelAndCount(t *testing.T) {
    f := factory(t, func(r *http.Request) *http.Response {
        switch r.URL.Path {
        case "/api/v1/instance":
            return response(200, `{"code":"Success","data":{"list":[{"uuid":"src-1","status":"shutdown","region_sign":"west-D","snapshot_gpu_alias_name":"RTX 4090","req_gpu_amount":2,"expand_data_disk_size":53687091200}],"result_total":1}}`)
        case "/api/v1/instance/snapshot":
            return response(200, `{"code":"Success","data":{"image":{"image_name":"base-img","image_type":"public","chip_corp":"nvidia","cpu_arch":"x86","cuda_version":"12.4"}}}`)
        default:
            t.Fatalf("unexpected %s", r.URL.Path)
            return nil
        }
    })
    p, err := f.Open(context.Background(), "demo", account("standard"), "standard")
    if err != nil {
        t.Fatal(err)
    }
    src, err := p.(cloud.Cloner).CloneSource(context.Background(), ref("standard", "src-1"))
    if err != nil {
        t.Fatal(err)
    }
    if src.GPUModel != "RTX 4090" || src.GPUCount != 2 || src.ExpandDataDiskGB != 50 {
        t.Fatalf("unexpected clone source: %+v", src)
    }
}

func TestSearchWindowPoolOverpricedTier0DoesNotStarveTier1(t *testing.T) {
    // 8 overpriced RTX 4090 machines (tier 0 cap 2.0) + 2 affordable RTX 4090D machines (tier 1 cap 1.8).
    rows := []string{}
    for i := 0; i < 8; i++ {
        rows = append(rows, fmt.Sprintf(`{"machine_id":"over-%d","gpu_name":"RTX 4090","chip_corp":"nvidia","gpu_idle_num":1,"payg_price":%d,"region_sign":"west"}`, i, 2500+i*50))
    }
    rows = append(rows,
        `{"machine_id":"t1-a","gpu_name":"RTX 4090D","chip_corp":"nvidia","gpu_idle_num":1,"payg_price":1600,"region_sign":"west"}`,
        `{"machine_id":"t1-b","gpu_name":"RTX 4090D","chip_corp":"nvidia","gpu_idle_num":1,"payg_price":1700,"region_sign":"west"}`,
    )
    listJSON := `{"code":"Success","data":{"list":[` + strings.Join(rows, ",") + `],"result_total":10}}`

    var mu sync.Mutex
    quoted := []string{}
    f := factory(t, func(r *http.Request) *http.Response {
        if r.URL.Path == "/api/v1/user/machine/list" {
            return response(200, listJSON)
        }
        var body object
        _ = json.NewDecoder(r.Body).Decode(&body)
        id := text(body, "machine_id")
        mu.Lock()
        quoted = append(quoted, id)
        mu.Unlock()
        return response(200, `{"code":"Success","data":{"discount_list":[{"product_type":"instance","origin_price":1650,"total_reduction":0}]}}`)
    })
    p, err := f.Open(context.Background(), "demo", account("standard"), "standard")
    if err != nil {
        t.Fatal(err)
    }
    req, err := cloud.Resolve(cloud.Ceiling{}, cloud.Profile{
        Pool: []string{"RTX 4090<=2.0", "RTX 4090D<=1.8"},
    })
    if err != nil {
        t.Fatal(err)
    }
    req.Product = "standard"
    page, err := p.(cloud.Inventory).Search(context.Background(), req, 100, 0)
    if err != nil {
        t.Fatal(err)
    }
    slices.Sort(quoted)
    if !slices.Equal(quoted, []string{"t1-a", "t1-b"}) {
        t.Fatalf("overpriced tier-0 hints starved tier-1 quotes: quoted=%v", quoted)
    }
    selected := cloud.Select(page, req)
    if len(selected.Matches) != 2 || selected.Matches[0].Model != "RTX 4090D" {
        t.Fatalf("expected affordable tier-1 matches, got %+v", selected.Matches)
    }
}

func TestProAndWebProGetMap404AndNotFoundToInstanceNotFound(t *testing.T) {
    for _, tc := range []struct {
        name       string
        acct       cloud.Account
        httpStatus int
        body       string
    }{
        {"pro_404", account("pro"), 404, `{"code":"NotFound","data":null}`},
        {"pro_404_plain", account("pro"), 404, `not found`},
        {"pro_envelope_not_found", account("pro"), 200, `{"code":"InstanceNotFound","data":null}`},
        {"webpro_404", account("standard"), 404, `{"code":"InstanceNotFound","data":null}`},
    } {
        t.Run(tc.name, func(t *testing.T) {
            f := factory(t, func(*http.Request) *http.Response {
                return response(tc.httpStatus, tc.body)
            })
            p, err := f.Open(context.Background(), "demo", tc.acct, "pro")
            if err != nil {
                t.Fatal(err)
            }
            _, err = p.Get(context.Background(), ref("pro", "missing-1"))
            var api *cloud.APIError
            if !errors.As(err, &api) || api.Code != "INSTANCE_NOT_FOUND" {
                t.Fatalf("expected INSTANCE_NOT_FOUND, got %v", err)
            }
        })
    }
}

func TestSessionRefreshTransientAndCancelDoNotPoisonLaterRefresh(t *testing.T) {
    digest := strings.Repeat("c", 40)
    var refreshAttempts atomic.Int32
    var savedCtxErr error
    saved := 0
    var activeCancel context.CancelFunc

    f := Factory{
        HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
            if err := r.Context().Err(); err != nil {
                return nil, err
            }
            switch r.URL.Path {
            case "/api/v1/user/detail":
                return response(200, `{"code":"Success","data":{"uuid":"u-1","username":"13800000000"}}`), nil
            case "/api/v1/login_failed/count":
                attempt := refreshAttempts.Add(1)
                if attempt == 1 {
                    return nil, errors.New("transient network blip")
                }
                if attempt == 2 {
                    if activeCancel != nil {
                        activeCancel()
                    }
                    return nil, context.Canceled
                }
                return response(200, `{"code":"Success","data":{"sms_2fa":false,"pv":0}}`), nil
            case "/api/v1/new_login":
                return response(200, `{"code":"Success","data":{"ticket":"t-1","user":{"uuid":"u-1","username":"13800000000"}}}`), nil
            case "/api/v1/passport":
                return response(200, `{"code":"Success","data":{"token":"fresh-token"}}`), nil
            case "/api/v1/instance":
                if r.Header.Get("Authorization") != "fresh-token" {
                    return response(401, `{"code":"TokenExpired","data":null}`), nil
                }
                return response(200, `{"code":"Success","data":{"list":[],"result_total":0}}`), nil
            default:
                return response(404, `{}`), nil
            }
        })},
        ReadSession: func(context.Context, cloud.CredentialRef) (cloud.Session, error) {
            return cloud.Session{
                Identity:  cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
                Username:  "13800000000",
                PhoneArea: "+86",
                DeviceID:  "dev-1",
                Token:     "expired-token",
                Digest:    digest,
                Standard:  true,
            }, nil
        },
        SaveSession: func(ctx context.Context, _ cloud.Account, s cloud.Session) error {
            saved++
            savedCtxErr = ctx.Err()
            return nil
        },
    }
    a := cloud.Account{
        Provider:       "autodl",
        DefaultProduct: "standard",
        Credential: cloud.CredentialRef{
            Mode:     "session",
            Key:      "s_1234567890abcdef",
            Store:    "file",
            Identity: cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
        },
    }
    p, err := f.Open(context.Background(), "demo", a, "standard")
    if err != nil {
        t.Fatal(err)
    }
    // 1. Transient transport error during refresh must NOT poison refreshFailedToken.
    if _, err := p.List(context.Background(), 10); err == nil {
        t.Fatal("expected first call to fail on transient refresh error")
    }
    // 2. Context cancellation during refresh must NOT poison refreshFailedToken.
    reqCtx, cancel := context.WithCancel(context.Background())
    activeCancel = cancel
    if _, err := p.List(reqCtx, 10); err == nil {
        t.Fatal("expected canceled refresh call to fail")
    }
    activeCancel = nil
    // 3. Subsequent call succeeds and persists refreshed token.
    if _, err := p.List(context.Background(), 10); err != nil {
        t.Fatalf("refresh was poisoned by transient/canceled failure: %v", err)
    }
    if refreshAttempts.Load() != 3 || saved != 1 || savedCtxErr != nil {
        t.Fatalf("expected 3 refresh attempts and 1 live saveSession, got attempts=%d saved=%d err=%v", refreshAttempts.Load(), saved, savedCtxErr)
    }
}

func TestNonPublicCloneSourceRequiresPrivateOrReproductionUUID(t *testing.T) {
    f := factory(t, func(r *http.Request) *http.Response {
        switch r.URL.Path {
        case "/api/v1/instance":
            return response(200, `{"code":"Success","data":{"list":[{"uuid":"src-priv","status":"shutdown","region_sign":"west-D","expand_data_disk_size":0,"private_image_uuid":"","reproduction_uuid":""}],"result_total":1}}`)
        case "/api/v1/instance/snapshot":
            return response(200, `{"code":"Success","data":{"image":{"image_name":"looks-like-base","image_type":"private","chip_corp":"nvidia","cpu_arch":"x86","cuda_version":"12.4"}}}`)
        default:
            t.Fatalf("unexpected %s", r.URL.Path)
            return nil
        }
    })
    p, err := f.Open(context.Background(), "demo", account("standard"), "standard")
    if err != nil {
        t.Fatal(err)
    }
    _, err = p.(cloud.Cloner).CloneSource(context.Background(), ref("standard", "src-priv"))
    var api *cloud.APIError
    if !errors.As(err, &api) || api.Code != "CLONE_SOURCE_INVALID" {
        t.Fatalf("expected CLONE_SOURCE_INVALID for non-public image without private/reproduction UUID, got %v", err)
    }
}
