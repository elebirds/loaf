package cli

import (
    "context"
    "encoding/json"
    "maps"
    "os"
    "path/filepath"
    "slices"
    "strconv"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/i18n"
)

type instanceDetailsCloud struct {
    *uxCloud
    instances []cloud.Instance
}

func (p *instanceDetailsCloud) List(context.Context, int) (cloud.Page, error) {
    return cloud.Page{Instances: p.instances, Examined: len(p.instances), Complete: true}, nil
}

func (p *instanceDetailsCloud) Get(ctx context.Context, ref cloud.Ref) (cloud.Instance, error) {
    for _, instance := range p.instances {
        if instance.Ref == ref {
            return instance, nil
        }
    }
    return p.uxCloud.Get(ctx, ref)
}

func TestCloudListAndInfoRenderKnownInstanceDetails(t *testing.T) {
    o, base := uxFixture(t)
    ref := func(id string) cloud.Ref {
        return cloud.Ref{Provider: "autodl", Account: "main", Product: "standard", ID: id}
    }
    full := cloud.Instance{Ref: ref("training"), Name: "Training VM", Status: "running", Region: "west",
        GPUModel: "RTX 4090", GPUCount: 1, HourlyPrice: &cloud.Money{Amount: "2.50", Currency: "CNY"}, PayMode: "payg", NoGPU: true}
    sparse := cloud.Instance{Ref: ref("minimal"), Status: "stopped"}
    provider := &instanceDetailsCloud{uxCloud: base, instances: []cloud.Instance{full, sparse,
        {Ref: ref("only-model"), Status: "running", GPUModel: "RTX 3090"},
        {Ref: ref("only-count"), Status: "running", GPUCount: 2},
    }}
    o.Cloud.Open = func(context.Context, string, cloud.Account, string) (cloud.Provider, error) { return provider, nil }
    for _, tc := range []struct{ lang, payment, noGPU, gpuCount string }{
        {"en", "Payment: payg", "No-GPU mode", "GPU count: 2"},
        {"zh-Hans", "计费方式：payg", "无卡模式", "GPU 卡数：2"},
    } {
        for _, args := range [][]string{{"list"}, {"info", "training"}} {
            code, out, stderr := run(t, o, append([]string{"--lang", tc.lang, "cloud"}, args...)...)
            if code != 0 || stderr != "" || strings.Contains(out, "loaf cloud info") {
                t.Fatal(code, out, stderr)
            }
            for _, want := range []string{"Training VM", "RTX 4090 × 1", "2.50 CNY/h", tc.payment, tc.noGPU} {
                if !strings.Contains(out, want) {
                    t.Fatalf("missing %q in %q", want, out)
                }
            }
            if args[0] == "list" {
                if !strings.Contains(out, tc.gpuCount) || !strings.Contains(out, "RTX 3090\n") {
                    t.Fatal(out)
                }
                for _, line := range strings.Split(out, "\n") {
                    if strings.HasPrefix(line, "minimal ") && len(strings.Fields(line)) != 3 {
                        t.Fatal("unknown metadata added an empty column or a placeholder", line)
                    }
                }
            }
        }
    }
    code, out, stderr := run(t, o, "cloud", "info", "training", "--json")
    var decoded struct {
        Data        cloud.Instance
        Context     cloudContext
        NextActions []nextAction `json:"next_actions"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &decoded) != nil ||
        decoded.Context.InstanceID != full.Ref.ID || len(decoded.NextActions) != 0 ||
        decoded.Data.Name != full.Name || decoded.Data.GPUModel != full.GPUModel || decoded.Data.GPUCount != full.GPUCount ||
        deref(decoded.Data.HourlyPrice) != *full.HourlyPrice || decoded.Data.PayMode != full.PayMode || !decoded.Data.NoGPU {
        t.Fatal(code, out, stderr)
    }
}

func TestCloudSearchReportsSummaryByDefaultAndDetailsOnRequest(t *testing.T) {
    o, _ := uxFixture(t)
    args := []string{"cloud", "search", "--gpu-count", "2", "--max-compute-hourly-price", "1.50"}
    want := map[string]int{"gpu_count": 2, "price": 1}
    for _, tc := range []struct {
        flags []string
        full  bool
    }{
        {},
        {flags: []string{"--show-rejected=false"}},
        {flags: []string{"--show-rejected"}, full: true},
    } {
        code, out, stderr := run(t, o, slices.Concat(args, tc.flags, []string{"--json"})...)
        var res struct{ Data cloud.SearchResult }
        if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &res) != nil || !maps.Equal(res.Data.RejectedSummary, want) ||
            strings.Contains(out, `"rejected":`) != tc.full || len(res.Data.Matches) != 0 || res.Data.Examined != 2 {
            t.Fatal(code, out, stderr)
        }
        if tc.full {
            if !slices.Equal(res.Data.Rejected["cheap"], []string{"gpu_count"}) ||
                !slices.Equal(res.Data.Rejected["wanted"], []string{"gpu_count", "price"}) {
                t.Fatal(res.Data.Rejected)
            }
            // Older observations can still supply just the per-offer map.
            res.Data.RejectedSummary = nil
            locale, _ := i18n.New("en", nil)
            var rendered strings.Builder
            printCloud(&rendered, res.Data, locale)
            if !strings.Contains(rendered.String(), "GPU count mismatch: 2") {
                t.Fatal(rendered.String())
            }
        }
    }
    for _, tc := range []struct{ lang, summary string }{
        {"en", "GPU count mismatch: 2"}, {"zh-Hans", "GPU 卡数不符: 2"},
    } {
        code, out, stderr := run(t, o, append(args, "--lang", tc.lang)...)
        if code != 0 || stderr != "" || !strings.Contains(out, tc.summary) || strings.Contains(out, "wanted") {
            t.Fatal(code, out, stderr)
        }
    }
    o.Cloud.Wait = func(context.Context, time.Duration) error { return context.DeadlineExceeded }
    for _, show := range []bool{false, true} {
        code, out, stderr := run(t, o, append(args, "--watch=1m", "--poll-interval=3s", "--show-rejected="+strconv.FormatBool(show), "--json")...)
        rows := strings.Split(strings.TrimSpace(out), "\n")
        if code != 0 || stderr != "" || len(rows) != 2 {
            t.Fatal(code, out, stderr)
        }
        for i, kind := range []string{"change", "end"} {
            var res struct{ Data cloud.Event }
            if err := json.Unmarshal([]byte(rows[i]), &res); err != nil || res.Data.Type != kind {
                t.Fatal(rows[i], err)
            }
            got := res.Data.Observation
            if got == nil || got.Plan.PollInterval != "3s" || !maps.Equal(got.RejectedSummary, want) || (got.Rejected != nil) != show {
                t.Fatal(rows[i])
            }
        }
    }
}

func TestCloudBindingReportsAuthorizationOfDefaultSSHKey(t *testing.T) {
    o, _ := uxFixture(t)
    args := []string{"cloud", "bind", "gpu", "--instance", "running-fixture", "--ready-timeout=0s", "--progress=none"}
    code, out, stderr := run(t, o, append(args, "--lang=en")...)
    if code != 0 || stderr != "" || strings.Contains(out, "public key") {
        t.Fatal(code, out, stderr)
    }
    const key = "ssh-ed25519 AAAATEST fixture@local"
    home, err := os.UserHomeDir()
    if err != nil {
        t.Fatal(err)
    }
    sshDir := filepath.Join(home, ".ssh")
    if err = os.MkdirAll(sshDir, 0700); err != nil {
        t.Fatal(err)
    }
    if err = os.WriteFile(filepath.Join(sshDir, "id_ed25519.pub"), []byte(key+"\n"), 0600); err != nil {
        t.Fatal(err)
    }
    for _, tc := range []struct{ lang, note string }{
        {"en", "Authorized your default local SSH public key."},
        {"zh-Hans", "已授权本机默认的 SSH 公钥。"},
    } {
        code, out, stderr = run(t, o, append(args, "--lang", tc.lang)...)
        if code != 0 || stderr != "" || !strings.Contains(out, tc.note) || strings.Contains(out, key) {
            t.Fatal(code, out, stderr)
        }
    }
    code, out, stderr = run(t, o, append(args, "--json")...)
    if code != 0 || stderr != "" || !strings.Contains(out, `"ssh_key_authorized":true`) || strings.Contains(out, key) {
        t.Fatal(code, out, stderr)
    }
}
