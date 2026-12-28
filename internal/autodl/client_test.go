package autodl

import (
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "io"
    "net/http"
    "slices"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(code int, data string) *http.Response {
    return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(data))}
}

func factory(t *testing.T, handle func(*http.Request) *http.Response) Factory {
    t.Helper()
    return Factory{HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
        if r.Header.Get("Authorization") != "fixture-token" {
            t.Fatal("missing/wrong control-plane credential")
        }
        return handle(r), nil
    })}, LookupEnv: func(name string) (string, bool) {
        if name != "TEST_TOKEN" {
            t.Fatal(name)
        }
        return "fixture-token", true
    }}
}

func account(product string) cloud.Account {
    return cloud.Account{Provider: "autodl", DefaultProduct: product, Credential: cloud.CredentialRef{Mode: map[string]string{"standard": "session", "pro": "developer"}[product], Env: "TEST_TOKEN"}}
}
func ref(product, id string) cloud.Ref {
    return cloud.Ref{Provider: "autodl", Product: product, Account: "demo", ID: id}
}
func plan() cloud.Plan {
    return cloud.Plan{Requirements: cloud.Requirements{GPUCount: 2}, AutoDL: cloud.ImageOptions{Image: "image-fixture", GPUSpecUUID: "spec", CUDAFrom: 118}, WaitTimeout: "0s", PollInterval: "10s"}
}

func TestAutoDLReleasedInstanceStatusIsRecognized(t *testing.T) {
    f := factory(t, func(r *http.Request) *http.Response {
        if r.URL.Path != "/api/v1/instance" {
            t.Fatal(r.URL)
        }
        return response(200, `{"code":"Success","data":{"list":[{"uuid":"gone","status":"released"}]}}`)
    })
    p, err := f.Open(t.Context(), "demo", account("standard"), "standard")
    if err != nil {
        t.Fatal(err)
    }
    instance, err := p.Get(t.Context(), ref("standard", "gone"))
    if err != nil || instance.Status != "released" {
        t.Fatal(instance, err)
    }
}

func TestAutoDLInstanceMetadataIsAllowlistedAndExact(t *testing.T) {
    f := factory(t, func(r *http.Request) *http.Response {
        if r.URL.Path != "/api/v1/instance" {
            t.Fatal(r.URL)
        }
        return response(200, `{"code":"Success","data":{"list":[
            {"uuid":"full","status":"running","name":"training","machine_alias":"physical-machine",
             "snapshot_gpu_alias_name":"RTX 4090","req_gpu_amount":2,"payg_price":4307,
             "charge_type":"payg","start_mode":"non_gpu","root_password":"private-password","jupyter_token":"private-token"},
            {"uuid":"minimal","status":"shutdown"},
            {"uuid":"unknown-price","status":"running","price":4307,"price_unit":"unknown","payg_price":0}
        ]}}`)
    })
    p, err := f.Open(t.Context(), "demo", account("standard"), "standard")
    if err != nil {
        t.Fatal(err)
    }
    page, err := p.List(t.Context(), 10)
    if err != nil || len(page.Instances) != 3 {
        t.Fatal(page, err)
    }
    full := page.Instances[0]
    if full.Name != "training" || full.GPUModel != "RTX 4090" || full.GPUCount != 2 || full.PayMode != "payg" || !full.NoGPU || full.HourlyPrice == nil || *full.HourlyPrice != (cloud.Money{Amount: "4.307", Currency: "CNY"}) {
        t.Fatal(full)
    }
    raw, err := json.Marshal(full)
    if err != nil || strings.Contains(string(raw), "private-") || strings.Contains(string(raw), "physical-machine") {
        t.Fatal(string(raw), err)
    }
    for _, row := range page.Instances[1:] {
        raw, err := json.Marshal(row)
        if err != nil {
            t.Fatal(err)
        }
        for _, key := range []string{"name", "gpu_model", "gpu_count", "pay_mode", "no_gpu", "hourly_price"} {
            if strings.Contains(string(raw), `"`+key+`":`) {
                t.Errorf("%s unexpectedly contains %s: %s", row.Ref.ID, key, raw)
            }
        }
    }
}

func TestWebProInfoRetainsDetailsWhenStatusComesFromList(t *testing.T) {
    f := factory(t, func(r *http.Request) *http.Response {
        switch r.URL.Path {
        case "/api/v1/instance/pro/snapshot":
            return response(200, `{"code":"Success","data":{"snapshot_gpu_alias_name":"PRO 6000","payg_price":1970}}`)
        case "/api/v1/instance/pro":
            return response(200, `{"code":"Success","data":{"list":[{"uuid":"pro-fixture","status":"running","name":"train","req_gpu_amount":1,"charge_type":"payg","start_mode":"gpu"}]}}`)
        default:
            t.Fatal(r.URL)
            return nil
        }
    })
    acc := account("pro")
    acc.Credential.Mode = "session"
    p, err := f.Open(t.Context(), "demo", acc, "pro")
    if err != nil {
        t.Fatal(err)
    }
    got, err := p.Get(t.Context(), ref("pro", "pro-fixture"))
    if err != nil || got.Status != "running" || got.Name != "train" || got.GPUModel != "PRO 6000" || got.GPUCount != 1 || got.PayMode != "payg" || got.NoGPU || got.HourlyPrice == nil || got.HourlyPrice.Amount != "1.970" {
        t.Fatal(got, err)
    }
}

func TestProductsUseSeparateHostsAndContracts(t *testing.T) {
    for _, product := range []string{"standard", "pro"} {
        calls := []string{}
        f := factory(t, func(r *http.Request) *http.Response {
            host := map[string]string{"standard": "www.autodl.com", "pro": "api.autodl.com"}[product]
            if r.URL.Host != host {
                t.Fatal(r.URL)
            }
            calls = append(calls, r.Method+" "+r.URL.Path)
            if strings.HasSuffix(r.URL.Path, "/status") {
                if r.Method != "GET" || r.URL.Query().Get("instance_uuid") != "fixture" || r.ContentLength > 0 {
                    t.Fatal(r.Method, r.URL, r.ContentLength)
                }
                return response(200, `{"code":"Success","data":"shutdown"}`)
            }
            if strings.HasSuffix(r.URL.Path, "/snapshot") {
                return response(200, `{"code":"Success","data":{"proxy_host":"gpu.example.com","ssh_port":2200,"root_password":"SSH-secret","jupyter_token":"never-expose"}}`)
            }
            if strings.HasSuffix(r.URL.Path, "/power_on") || strings.HasSuffix(r.URL.Path, "/power_off") {
                if r.Method != "POST" {
                    t.Fatal(r.Method)
                }
                var body map[string]string
                _ = json.NewDecoder(r.Body).Decode(&body)
                if body["instance_uuid"] != "fixture" {
                    t.Fatal(body)
                }
                if strings.HasSuffix(r.URL.Path, "/power_on") && body["payload"] != "gpu" {
                    t.Fatal(body)
                }
                return response(200, `{"code":"Success","data":null}`)
            }
            return response(200, `{"code":"Success","data":{"list":[{"uuid":"fixture","status":"shutdown","ssh_command":"ssh -p 2200 root@gpu.example.com","root_password":"SSH-secret","jupyter_token":"never-expose"}],"result_total":1}}`)
        })
        p, err := f.Open(context.Background(), "demo", account(product), product)
        if err != nil {
            t.Fatal(err)
        }
        v, err := p.Get(context.Background(), ref(product, "fixture"))
        if err != nil || v.Status != "stopped" {
            t.Fatal(v, err)
        }
        c, err := p.Connection(context.Background(), ref(product, "fixture"))
        if err != nil || c.Host != "gpu.example.com" || c.Port != 2200 || c.Password != "SSH-secret" {
            t.Fatal(c, err)
        }
        public, _ := json.Marshal([]any{v, c})
        if strings.Contains(string(public), "secret") || strings.Contains(string(public), "never-expose") {
            t.Fatal("credential leak")
        }
        if p.Start(context.Background(), ref(product, "fixture")) != nil || p.Stop(context.Background(), ref(product, "fixture")) != nil {
            t.Fatal(calls)
        }
        if _, ok := p.(cloud.Inventory); ok != (product == "standard") {
            t.Fatal("Pro incorrectly claims read-only inventory")
        }
    }
}

func TestCreateUsesProductBodiesAndCorrectDiskUnits(t *testing.T) {
    for _, product := range []string{"standard", "pro"} {
        f := factory(t, func(r *http.Request) *http.Response {
            if r.URL.Path == "/api/v1/order/price/preview" {
                return response(200, `{"code":"Success","data":{"discount_list":[{"product_type":"instance","origin_price":1000,"total_reduction":0}]}}`)
            }
            var body map[string]any
            if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
                t.Fatal(err)
            }
            if product == "standard" {
                if r.URL.Path != "/api/v1/order/instance/create/payg" {
                    t.Fatal(r.URL)
                }
                info, price := body["instance_info"].(map[string]any), body["price_info"].(map[string]any)
                if info["req_gpu_amount"] != float64(2) || info["expand_data_disk"] != float64(32<<30) || price["expand_data_disk"] != float64(32<<30) || price["num"] != float64(2) || info["machine_id"] != "machine" {
                    t.Fatal(body)
                }
                if info["base_image_uuid"] != "image-fixture" || info["image"] != nil {
                    t.Fatal("outdated ordinary image contract", body)
                }
            } else {
                if r.URL.Path != "/api/v1/dev/instance/pro/create" || body["req_gpu_amount"] != float64(2) || body["cuda_v_from"] != float64(118) || body["gpu_spec_uuid"] != "spec" || body["image_uuid"] != "image-fixture" || body["expand_system_disk_by_gb"] != float64(32) || body["start_command"] != nil {
                    t.Fatal(body, r.URL)
                }
            }
            return response(200, `{"code":"Success","data":"new-instance"}`)
        })
        p, err := f.Open(context.Background(), "demo", account(product), product)
        if err != nil {
            t.Fatal(err)
        }
        plan := plan()
        if product == "standard" {
            plan.AutoDL.ExpandDataDiskGB = 32
            plan.AutoDL.GPUSpecUUID = ""
            plan.AutoDL.CUDAFrom = 0
        } else {
            plan.AutoDL.ExpandSystemDiskGB = 32
        }
        created, err := p.Create(context.Background(), plan, &cloud.Offer{ID: "machine"})
        if err != nil || created != ref(product, "new-instance") {
            t.Fatal(created, err)
        }
    }
}

func TestOrdinaryPrivateImageUsesItsOwnUUID(t *testing.T) {
    calls := 0
    f := factory(t, func(r *http.Request) *http.Response {
        if r.URL.Path == "/api/v1/order/price/preview" {
            return response(200, `{"code":"Success","data":{"discount_list":[{"product_type":"instance","origin_price":1000,"total_reduction":0}]}}`)
        }
        calls++
        var body map[string]map[string]any
        if json.NewDecoder(r.Body).Decode(&body) != nil || body["instance_info"]["base_image_uuid"] != "" || body["instance_info"]["private_image_uuid"] != "image-private" {
            t.Fatal(body)
        }
        return response(200, `{"code":"Success","data":"created"}`)
    })
    p, _ := f.Open(context.Background(), "demo", account("standard"), "standard")
    q := plan()
    q.AutoDL.Image = ""
    q.AutoDL.PrivateImageUUID = "image-private"
    if _, err := p.Create(context.Background(), q, &cloud.Offer{ID: "m"}); err != nil || calls != 1 {
        t.Fatal(err, calls)
    }
    q.AutoDL.Image = "image-base"
    if _, err := p.Create(context.Background(), q, &cloud.Offer{ID: "m"}); err == nil || calls != 1 {
        t.Fatal("ambiguous image selector sent a paid request")
    }
}

func TestOrdinaryHardwareIsPerCardAndQuoteIsWholeInstance(t *testing.T) {
    f := factory(t, func(r *http.Request) *http.Response {
        if r.URL.Path == "/api/v1/order/price/preview" {
            var body object
            json.NewDecoder(r.Body).Decode(&body)
            if *integer(body, "num") != 2 || text(body, "machine_id") != "m" {
                t.Fatal("quote body")
            }
            return response(200, `{"code":"Success","data":{"discount_list":[{"product_type":"instance","origin_price":2502,"total_reduction":200},{"product_type":"data_disk","origin_price":0,"total_reduction":0}]}}`)
        }
        if r.URL.Path != "/api/v1/user/machine/list" {
            t.Fatal(r.URL)
        }
        return response(200, fmt.Sprintf(`{"code":"Success","data":{"list":[{"machine_id":"m","gpu_name":"RTX fixture","chip_corp":"nvidia","gpu_idle_num":2,"gpu_memory":%d,"cpu_per_gpu":8,"mem_per_gpu":%d,"max_instance_disk_size":%d,"max_instance_num":4,"binding_instance_num":3,"on_line":1,"payg_price":1,"region_sign":"west"}]}}`, 24<<30, 32<<30, 100<<30))
    })
    p, err := f.Open(context.Background(), "demo", account("standard"), "standard")
    if err != nil {
        t.Fatal(err)
    }
    request := plan()
    request.Requirements.Regions = []string{"west"}
    request.Requirements.MaxStorageDailyPrice = &cloud.Money{Amount: "1.00", Currency: "CNY"}
    page, err := p.(cloud.Inventory).Search(context.Background(), request, 100, 0)
    if err != nil || len(page.Offers) != 1 {
        t.Fatal(page, err)
    }
    o := page.Offers[0]
    if o.Model != "RTX fixture" || *o.GPUMemoryGiB != 24 || *o.CPUs != 16 || *o.MemoryGiB != 64 || *o.DiskGiB != 100 || !*o.Available || o.ComputeHourlyPrice.Amount != "2.302" {
        t.Fatal(o)
    }
}

func TestBoundedPaginationKeepsPageSizeStable(t *testing.T) {
    requests := 0
    f := factory(t, func(r *http.Request) *http.Response {
        requests++
        var body struct{ Page, Size int }
        var raw map[string]int
        _ = json.NewDecoder(r.Body).Decode(&raw)
        body.Page, body.Size = raw["page_index"], raw["page_size"]
        if body.Size != 100 || body.Page != requests {
            t.Fatal(body)
        }
        rows := []string{}
        for i := 0; i < 100; i++ {
            rows = append(rows, fmt.Sprintf(`{"uuid":"i-%d","status":"running"}`, 100*(requests-1)+i))
        }
        return response(200, `{"code":"Success","data":{"list":[`+strings.Join(rows, ",")+`],"result_total":200}}`)
    })
    p, err := f.Open(context.Background(), "demo", account("pro"), "pro")
    if err != nil {
        t.Fatal(err)
    }
    page, err := p.List(context.Background(), 150)
    if err != nil || len(page.Instances) != 150 || page.Examined != 150 || page.Complete || page.Instances[100].Ref.ID != "i-100" {
        t.Fatal(page, err)
    }
}

func TestFailuresDoNotExposeBodiesOrReplayMutations(t *testing.T) {
    for _, tc := range []struct {
        status               int
        body                 string
        rawCode, rawMessage  string
        unconfirmed, noStock bool
    }{
        {500, `{"code":"Success","data":"made"}`, "", "", true, false},
        {200, `{"code":"Success","data":{}}`, "", "", true, false},
        {200, `{"code":"SomethingUnexpected","msg":" fixture-token SSH-secret ","message":"ignored","data":{"token":"private"}}`, "SomethingUnexpected", " fixture-token SSH-secret ", true, false},
        {200, `{"code":42901,"message":"错误说明"}`, "42901", "错误说明", true, false},
        {503, `{"code":9007199254740993,"msg":"busy"}`, "9007199254740993", "busy", true, false},
        {200, `{"code":{"unexpected":"secret"},"msg":"failed"}`, "", "failed", true, false},
        {503, `{"code":"Busy","message":"稍后重试"}`, "Busy", "稍后重试", true, false},
        {200, `{"code":"NoStock","msg":{"private":"object"}}`, "NoStock", "", false, true},
        {200, `{"code":"MachineGpuNumUpdateFailed","msg":"库存不足"}`, "MachineGpuNumUpdateFailed", "库存不足", false, true},
        {401, `{"code":"InvalidToken","msg":"fixture-token"}`, "InvalidToken", "fixture-token", false, false},
    } {
        calls := 0
        f := factory(t, func(*http.Request) *http.Response { calls++; return response(tc.status, tc.body) })
        p, err := f.Open(context.Background(), "demo", account("pro"), "pro")
        if err != nil {
            t.Fatal(err)
        }
        _, err = p.Create(context.Background(), plan(), nil)
        var api *cloud.APIError
        if !errors.As(err, &api) || api.Unconfirmed != tc.unconfirmed || api.NoStock != tc.noStock || calls != 1 || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "fixture-token") {
            t.Fatal(tc, err, calls)
        }
        got := cloud.Diagnostic(cloud.Failure(err))
        if got.ProviderCode != tc.rawCode || got.ProviderMessage != tc.rawMessage || got.HTTPStatus != api.HTTPStatus {
            t.Fatal(tc, got)
        }
    }
}

func TestRedirectAndTransportAmbiguity(t *testing.T) {
    calls := 0
    f := factory(t, func(*http.Request) *http.Response {
        calls++
        r := response(307, "")
        r.Header.Set("Location", "https://attacker.invalid/")
        return r
    })
    p, _ := f.Open(context.Background(), "demo", account("pro"), "pro")
    if _, err := p.Create(context.Background(), plan(), nil); err == nil || calls != 1 {
        t.Fatal(err, calls)
    }
    f.HTTP.Transport = roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("fixture-token must not leak") })
    p, _ = f.Open(context.Background(), "demo", account("pro"), "pro")
    _, err := p.Create(context.Background(), plan(), nil)
    var api *cloud.APIError
    if !errors.As(err, &api) || !api.Unconfirmed || strings.Contains(err.Error(), "fixture-token") {
        t.Fatal(err)
    }
    if d := retryAfter("120"); d != 2*time.Minute {
        t.Fatal(d)
    }
}

func TestStartNoGPUAndReleaseAcrossProducts(t *testing.T) {
    main, sub, developer := account("standard"), account("standard"), account("pro")
    sub.Credential.Identity = cloud.Identity{Kind: "sub", ID: "123", Username: "student@master"}
    for _, tc := range []struct {
        name, product, prefix string
        account               cloud.Account
        noGPU                 bool
    }{
        {"standard main", "standard", "www.autodl.com/api/v1/instance", main, true},
        {"standard subaccount", "standard", "www.autodl.com/api/v1/sub_user/instance", sub, true},
        {"web pro", "pro", "www.autodl.com/api/v1/instance/pro", main, true},
        {"developer pro", "pro", "api.autodl.com/api/v1/dev/instance/pro", developer, false},
    } {
        t.Run(tc.name, func(t *testing.T) {
            var calls []string
            f := factory(t, func(r *http.Request) *http.Response {
                if r.URL.Path == "/api/v1/sub_user" {
                    return response(200, `{"code":"Success","data":{"uuid":"parent","id":123,"sub_name":"student@master","roles":{"instance":"all","instance_pro":"all"}}}`)
                }
                var body map[string]string
                if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
                    t.Fatal(err)
                }
                calls = append(calls, r.URL.Host+r.URL.Path+":"+body["instance_uuid"]+":"+body["payload"])
                return response(200, `{"code":"Success","data":null}`)
            })
            provider, err := f.Open(t.Context(), "demo", tc.account, tc.product)
            if err != nil {
                t.Fatal(err)
            }
            id := ref(tc.product, "inst-1")
            err = provider.(cloud.OptionStarter).StartWithOptions(t.Context(), id, cloud.StartOptions{NoGPU: true})
            var want []string
            if tc.noGPU {
                if err != nil {
                    t.Fatal(err)
                }
                want = append(want, tc.prefix+"/power_on:inst-1:non_gpu")
            } else {
                var api *cloud.APIError
                if !errors.As(err, &api) || api.Code != "UNSUPPORTED_CAPABILITY" || len(calls) != 0 {
                    t.Fatalf("developer no-GPU start must be rejected before HTTP: %v, calls=%v", err, calls)
                }
            }
            if err := provider.(cloud.Releaser).Release(t.Context(), id); err != nil {
                t.Fatal(err)
            }
            want = append(want, tc.prefix+"/release:inst-1:")
            if !slices.Equal(calls, want) {
                t.Fatalf("got %v, want %v", calls, want)
            }
        })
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
