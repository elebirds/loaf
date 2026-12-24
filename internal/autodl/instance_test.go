package autodl

import (
    "context"
    "encoding/json"
    "fmt"
    "net/http"
    "path/filepath"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

func TestStandardInstanceAndDiskHTTP(t *testing.T) {
    paid := 50
    orders := 0
    f := factory(t, func(r *http.Request) *http.Response {
        switch r.URL.Path {
        case "/api/v1/instance":
            return response(200, fmt.Sprintf(`{"code":"Success","data":{"list":[{"uuid":"old","machine_id":"host-1","status":"shutdown","region_sign":"west-D","req_gpu_amount":2,"gpu_idle_num":0,"gpu_all_num":8,"expand_data_disk_size":%d,"disk_expand_available":268435456000,"charge_type":"payg","rent_deadline":"2027-01-01T00:00:00Z","created_at":"2026-10-01T00:00:00Z","stopped_at":{"Valid":true,"Time":"2026-12-01T00:00:00Z"}}]}}`, int64(paid)<<30))
        case "/api/v1/instance/snapshot":
            if r.Method != "GET" || r.URL.Query().Get("instance_uuid") != "old" {
                t.Fatal(r.URL)
            }
            return response(200, fmt.Sprintf(`{"code":"Success","data":{"machine_info_snapshot":{"max_instance_disk_size":64424509440},"expand_data_disk_size":%d,"payg_price":2321,"root_password":"secret"}}`, int64(paid)<<30))
        case "/api/v1/order/data_disk/change/preview", "/api/v1/order/data_disk/change":
            var body struct {
                Instance string `json:"instance_uuid"`
                Machine  string `json:"machine_id"`
                Opt      string `json:"opt_type"`
                Delta    int64  `json:"change_size"`
                Size     int64  `json:"data_disk_expand_size"`
            }
            if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Instance != "old" || body.Machine != "host-1" || body.Opt != "data_disk_expand" {
                t.Errorf("bad request %+v", body)
                return response(400, "")
            }
            if strings.HasSuffix(r.URL.Path, "/preview") {
                if body.Size != body.Delta+int64(paid)<<30 {
                    t.Errorf("bad paid total %+v", body)
                }
                return response(200, fmt.Sprintf(`{"code":"Success","data":{"data_disk_deal_daily_price":%d,"max_expand_size":268435456000,"prepay_expand_data_disk":false}}`, (body.Size>>30)*7))
            }
            if body.Delta != 90<<30 || body.Size != 90<<30 {
                t.Fatalf("bad change request %+v", body)
            }
            orders++
            paid = 140
            return response(200, `{"code":"Success","data":null}`)
        default:
            t.Errorf("unexpected endpoint %s", r.URL)
            return response(404, "")
        }
    })
    ctx := t.Context()
    a := account("standard")
    ref := ref("standard", "old")
    p, err := f.Open(ctx, "demo", a, "standard")
    if err != nil {
        t.Fatal(err)
    }
    s := p.(*Standard)
    price, err := s.StartPrice(ctx, ref)
    if err != nil || price.Amount != "2.321" {
        t.Fatal(price, err)
    }
    page, err := s.List(ctx, 30)
    if err != nil || len(page.Instances) != 1 {
        t.Fatal(page, err)
    }
    v := page.Instances[0]
    if *v.IdleGPUs != 0 || *v.TotalGPUs != 8 || *v.PaidDataDiskGB != 50 || *v.ExpandableGB != 250 || v.StorageDailyPrice.Amount != "0.350" || v.ReleaseAt.Day() != 16 || !v.ReleaseEstimated || v.RentDeadline.Year() != 2027 {
        t.Fatal(v)
    }
    details, err := s.Info(ctx, ref)
    if err != nil || *details.DataDiskGB != 110 {
        t.Fatal(details, err)
    }
    service := cloud.Service{Open: f.Open, Receipts: cloud.Receipts{Dir: filepath.Join(t.TempDir(), "cloud")}}
    b := cloud.Binding{Ref: ref, Settings: a}
    quote, err := service.Resize(ctx, b, 200, nil, true, nil)
    if err != nil || quote.Disk.DailyPrice.Amount != "0.980" || quote.Disk.CurrentPrice.Amount != "0.350" || quote.Disk.CurrentGB != 110 || quote.ID != "" || orders != 0 {
        t.Fatal(quote, err)
    }
    raw, _ := json.Marshal(quote)
    if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "host-1") {
        t.Fatal(string(raw))
    }
    result, err := service.Resize(ctx, b, 200, nil, false, func(cloud.DiskQuote) error { return nil })
    if err != nil || result.Status != "completed" || orders != 1 {
        t.Fatal(result, err)
    }
    if _, err := s.QuoteDisk(context.Background(), ref, 180); err == nil || orders != 1 {
        t.Fatal("shrink accepted", err)
    }
}

func TestStandardInstanceMissingFieldsAreUnknown(t *testing.T) {
    row := object{}
    if err := json.Unmarshal([]byte(`{"uuid":"a","status":"shutdown","charge_type":"payg","gpu_idle_num":-1,"expand_data_disk_size":1,"rent_deadline":"invalid","stopped_at":{"Valid":false,"Time":"2026-12-01T00:00:00Z"}}`), &row); err != nil {
        t.Fatal(err)
    }
    v, err := (&api{product: "standard"}).instance(row)
    if err != nil || v.IdleGPUs != nil || v.PaidDataDiskGB != nil || v.ReleaseAt != nil || v.RentDeadline != nil || v.StorageDailyPrice != nil {
        t.Fatal(v, err)
    }
}

func TestStandardTimersAndRestartRequests(t *testing.T) {
    deadline := time.Date(time.Now().Year()+1, 1, 1, 22, 30, 0, 0, time.UTC)
    calls := 0
    f := factory(t, func(r *http.Request) *http.Response {
        calls++
        var data map[string]any
        if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&data) != nil || data["instance_uuid"] != "old" {
            t.Fatal(r.URL, data)
        }
        switch calls {
        case 1, 2:
            at, exists := data["shutdown_at"]
            if r.URL.Path != "/api/v1/instance/timed/shutdown" || !exists || calls == 1 && at != fmt.Sprintf("%04d-01-02 06:30", deadline.Year()) || calls == 2 && at != nil {
                t.Fatal(r.URL, data)
            }
        case 3:
            if r.URL.Path != "/api/v1/instance/restart" {
                t.Fatal(r.URL)
            }
            return response(502, "")
        default:
            t.Fatal("mutation replayed")
        }
        return response(200, `{"code":"Success","data":null}`)
    })
    ctx := t.Context()
    p, err := f.Open(ctx, "demo", account("standard"), "standard")
    if err != nil {
        t.Fatal(err)
    }
    s := p.(*Standard)
    ref := ref("standard", "old")
    for _, at := range []*time.Time{&deadline, nil} {
        if err := s.SetShutdown(ctx, ref, at); err != nil {
            t.Fatal(err)
        }
    }
    if err, ok := s.Restart(ctx, ref).(*cloud.APIError); !ok || !err.Unconfirmed || calls != 3 {
        t.Fatal(err, calls)
    }
    for _, tc := range []struct {
        raw            string
        known, enabled bool
    }{
        {`{"Valid":false}`, true, false}, {`{"Valid":true,"Time":"2027-01-02T06:30:00+08:00"}`, true, true},
        {`{"Valid":true,"Time":"bad"}`, false, false}, {`null`, false, false},
    } {
        var v cloud.Instance
        standardFields(object{"timed_shutdown_at": json.RawMessage(tc.raw)}, &v)
        if v.ShutdownKnown != tc.known || (v.ShutdownAt != nil) != tc.enabled {
            t.Fatal(tc, v)
        }
    }
}

func TestResolveDiskUsesDestinationAllowanceAndSourceFloor(t *testing.T) {
    for _, tc := range []struct{ total, free, paid int }{
        {300, 100, 200}, {300, 50, 250}, {200, 50, 150}, {199, 40, -1}, {200, 100, -1}, {300, 0, -1},
    } {
        plan := cloud.Plan{DataDiskGB: tc.total, Clone: &cloud.CloneSource{DataDiskGB: 200, ExpandDataDiskGB: 150}}
        if ok := resolveDisk(&plan, &cloud.Offer{FreeDataDiskGB: &tc.free}); ok != (tc.paid >= 0) || ok && plan.AutoDL.ExpandDataDiskGB != tc.paid {
            t.Fatal(tc, plan)
        }
    }
}
