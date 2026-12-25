package cli

import (
    "context"
    "encoding/json"
    "net/http"
    "net/http/httptest"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/webhook"
)

type instanceCLI struct {
    *uxCloud
    idle, starts, expanded, quotes int
}

func (p *instanceCLI) Get(_ context.Context, ref cloud.Ref) (cloud.Instance, error) {
    v := cloud.Instance{Ref: ref, Status: "stopped", GPUModel: "RTX 4090", GPUCount: 1, PayMode: "payg", IdleGPUs: new(p.idle), PaidDataDiskGB: new(50 + p.expanded*100)}
    if p.starts != 0 {
        v.Status = "running"
        v.StartMode = "gpu"
    }
    return v, nil
}
func (p *instanceCLI) StartPrice(context.Context, cloud.Ref) (*cloud.Money, error) {
    return &cloud.Money{Amount: "2.50", Currency: "CNY"}, nil
}
func (p *instanceCLI) Start(context.Context, cloud.Ref) error { p.starts++; return nil }
func (p *instanceCLI) QuoteDisk(_ context.Context, ref cloud.Ref, target int) (cloud.DiskQuote, error) {
    p.quotes++
    return cloud.DiskQuote{Instance: ref, CurrentGB: 100, TargetGB: target, FreeGB: 50, DailyPrice: cloud.Money{Amount: "1.100", Currency: "CNY"}, RestartRequired: true, MaxIncreaseGB: 200}, nil
}
func (p *instanceCLI) ExpandDisk(context.Context, cloud.DiskQuote) error { p.expanded++; return nil }

func TestCloudInstanceCLI(t *testing.T) {
    o, base := uxFixture(t)
    p := &instanceCLI{uxCloud: base}
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return p, nil }
    for _, args := range [][]string{
        {"start", "a", "--wait-gpu", "0s", "--continuous", "-y"},
        {"start", "a", "--wait-gpu", "forever", "--no-gpu", "-y"},
        {"start", "a", "--wait-gpu=forever", "-y"},
        {"start", "a", "--wait-gpu=-1ns", "--max-compute-hourly-price=3", "-y"},
        {"start", "a", "--wait-gpu=", "--max-compute-hourly-price=3", "-y"},
        {"start", "a", "--wait-gpu", "1h", "-y"},
        {"start", "a", "--wait-gpu", "25h", "-y"},
        {"start", "a", "--run", "r_1", "-y"},
        {"stop", "--run", "r_1", "--account", "main", "-y"},
        {"stop", "--run=", "-y"},
        {"resize", "a", "--data-disk", "200GB", "-y"},
        {"resize", "a", "--data-disk", "200GB"},
        {"resize", "a", "--data-disk", "-1GB", "--quote"},
        {"resize", "a", "--data-disk", "200", "--quote"},
    } {
        code, out, stderr := run(t, o, append(append([]string{"cloud"}, args...), "--json")...)
        if code != 2 || stderr != "" || !json.Valid([]byte(out)) || p.starts+p.expanded+p.quotes != 0 {
            t.Fatal(args, code, out, stderr)
        }
    }
    code, out, stderr := run(t, o, "cloud", "resize", "a", "--data-disk", "200GB", "--quote", "--json")
    if code != 0 || stderr != "" || !strings.Contains(out, `"status":"quoted"`) || !strings.Contains(out, `"restart_required":true`) || p.expanded != 0 {
        t.Fatal(code, out, stderr)
    }
    code, out, stderr = run(t, o, "cloud", "resize", "a", "--data-disk", "200GB", "--max-storage-daily-price", "1.09", "-y", "--json")
    if code != 1 || !strings.Contains(out, "PRICE_LIMIT_EXCEEDED") || p.expanded != 0 {
        t.Fatal(code, out, stderr)
    }
    code, out, stderr = run(t, o, "--lang", "zh-Hans", "cloud", "resize", "a", "--data-disk", "200GB", "--max-storage-daily-price", "1.10", "-y")
    if code != 0 || !strings.Contains(out, "100 → 200 GB") || !strings.Contains(out, "重启") || p.expanded != 1 {
        t.Fatal(code, out, stderr)
    }
    hook := make(chan webhook.Payload, 1)
    server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        var payload webhook.Payload
        if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
            t.Error(err)
        }
        hook <- payload
        w.WriteHeader(500)
    }))
    defer server.Close()
    o.Cloud.Wait = func(context.Context, time.Duration) error {
        p.idle++
        if p.idle > 1 {
            t.Fatal("unexpected wait")
        }
        return nil
    }
    code, out, stderr = run(t, o, "cloud", "start", "a", "--wait-gpu", "forever", "--wait", "2m", "--max-compute-hourly-price", "2.5", "--progress=json", "--webhook", server.URL, "-y", "--json")
    if code != 0 || p.starts != 1 || !json.Valid([]byte(out)) || !strings.Contains(out, `"status":"completed"`) || !strings.Contains(stderr, `"stage":"waiting_gpu"`) || !strings.Contains(stderr, `"idle_gpus":0`) || strings.Contains(out, server.URL) {
        t.Fatal(code, out, stderr)
    }
    select {
    case payload := <-hook:
        if payload.Event != "cloud.start.completed" || payload.Target != "a" {
            t.Fatal(payload)
        }
    default:
        t.Fatal("missing notification")
    }
}

func TestWaitGPUStopsWhenAliasRebound(t *testing.T) {
    o, base := uxFixture(t)
    p := &instanceCLI{uxCloud: base}
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return p, nil }
    settings, err := o.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    target := config.Target{RemoteBase: "~/projects", Cloud: &cloud.Binding{Settings: settings.Cloud.Accounts["main"], Ref: cloud.Ref{Provider: "autodl", Account: "main", Product: "standard", ID: "old"}}}
    if err := o.Config.Add(t.Context(), "gpu", target, false); err != nil {
        t.Fatal(err)
    }
    o.Cloud.Wait = func(context.Context, time.Duration) error {
        if p.idle != 0 {
            t.Fatal("repeated wait")
        }
        p.idle = 1
        target.Cloud.Ref.ID = "replacement"
        return o.Config.Add(t.Context(), "gpu", target, true)
    }
    code, out, stderr := run(t, o, "cloud", "start", "gpu", "--wait-gpu", "30m", "--max-compute-hourly-price", "3.00", "-y", "--json")
    if code != 1 || !strings.Contains(out, "INSTANCE_CHANGED") || !strings.Contains(out, "old") || stderr != "" || p.starts != 0 {
        t.Fatal(code, out, stderr)
    }
}

func TestCloudStoppedInstanceWarnings(t *testing.T) {
    o, base := uxFixture(t)
    release := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
    retire := release.Add(24 * time.Hour)
    v := cloud.Instance{
        Ref:    cloud.Ref{Provider: "autodl", Account: "main", Product: "standard", ID: "old"},
        Status: "stopped", PayMode: "payg", IdleGPUs: new(0), TotalGPUs: new(8),
        PaidDataDiskGB: new(50), StorageDailyPrice: &cloud.Money{Amount: "0.350", Currency: "CNY"},
        ReleaseAt: &release, ReleaseSoon: true, RentDeadline: &retire, RetiringSoon: true,
    }
    p := &instanceDetailsCloud{uxCloud: base, instances: []cloud.Instance{v}}
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return p, nil }
    for _, args := range [][]string{{"cloud", "list"}, {"cloud", "info", "old"}} {
        code, out, stderr := run(t, o, append([]string{"--lang", "zh-Hans"}, args...)...)
        if code != 0 || stderr != "" || strings.Count(out, "请尽快备份") != 2 {
            t.Fatal(code, out, stderr)
        }
        for _, want := range []string{"原机空闲 GPU 0/8", "付费盘 50 GB", "0.350 CNY/d", "关机仍计盘费", release.Format(time.RFC3339), retire.Format(time.RFC3339)} {
            if !strings.Contains(out, want) {
                t.Fatal(want, out)
            }
        }
        code, out, stderr = run(t, o, append(args, "--json")...)
        if code != 0 || stderr != "" || !json.Valid([]byte(out)) {
            t.Fatal(code, out, stderr)
        }
        for _, want := range []string{`"idle_gpus":0`, `"paid_data_disk_gb":50`, `"storage_daily_price":`, `"release_soon":true`, `"retiring_soon":true`} {
            if !strings.Contains(out, want) {
                t.Fatal(want, out)
            }
        }
    }
}
