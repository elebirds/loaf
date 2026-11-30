package client

import (
    "context"
    "encoding/json"
    "errors"
    "io"
    "net/http"
    "net/http/httptest"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/webhook"
)

func TestCloudAcquireSendsOnlyAuthorizedTerminalWebhooks(t *testing.T) {
    for _, tc := range []struct {
        name, override, wantEvent, wantCode   string
        disabled, denied, dryRun, failBinding bool
        httpStatus                            int
    }{
        {name: "inherited ready", wantEvent: "cloud.acquire.ready"},
        {name: "override and rejected delivery", override: "/override", wantEvent: "cloud.acquire.ready", httpStatus: 500},
        {name: "binding failed", failBinding: true, wantEvent: "cloud.acquire.failed", wantCode: "CLOUD_NOT_READY"},
        {name: "explicit empty disables inheritance", disabled: true},
        {name: "invalid URL precedes approval", override: "invalid", wantCode: "BAD_CONFIG"},
        {name: "denied approval", denied: true},
        {name: "offline preview", dryRun: true},
    } {
        t.Run(tc.name, func(t *testing.T) {
            type delivery struct {
                path string
                webhook.Payload
            }
            received := make(chan delivery, 2)
            srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
                raw, err := io.ReadAll(r.Body)
                var payload webhook.Payload
                if err != nil || json.Unmarshal(raw, &payload) != nil || r.Method != http.MethodPost || strings.Contains(string(raw), "private-diagnostic") || r.Header.Get("Authorization") != "" {
                    t.Errorf("unsafe or invalid webhook request: %s %s", r.Method, raw)
                }
                select {
                case received <- delivery{r.URL.Path, payload}:
                default:
                    t.Error("duplicate webhook attempts")
                }
                if tc.httpStatus != 0 {
                    w.WriteHeader(tc.httpStatus)
                }
            }))
            defer srv.Close()
            available := true
            p := &cloudProviderFixture{offers: []cloud.Offer{{ID: "m", GPUCount: 1, Available: &available, ComputeHourlyPrice: &cloud.Money{Amount: "1.00", Currency: "CNY"}}}}
            ops := &cloudBindOps{}
            if tc.failBinding {
                ops.err = errors.New("private-diagnostic")
            }
            resources, _, _ := cloudResourcesFixture(t, p, ops)
            resources.Settings.Notify = config.NotifySettings{Webhook: srv.URL + "/default"}
            image, wait := "base-image", "0s"
            resources.Settings.Cloud.Defaults.AutoDL.Image = &image
            resources.Settings.Cloud.Defaults.WaitTimeout = &wait
            input := CloudAcquireInput{Name: "new-gpu", Limit: 10, DryRun: tc.dryRun}
            wantPath := "/default"
            switch {
            case tc.disabled:
                input.Webhook = new(string)
            case tc.override == "invalid":
                input.Webhook = &tc.override
            case tc.override != "":
                wantPath = tc.override
                u := srv.URL + tc.override
                input.Webhook = &u
            }
            denied := errors.New("declined")
            approvals := 0
            result, err := resources.CloudAcquire(t.Context(), input, func(context.Context, CloudApproval) error {
                approvals++
                if tc.denied {
                    return denied
                }
                return nil
            }, nil)
            var f *fault.Error
            switch {
            case tc.denied:
                if !errors.Is(err, denied) || result.Acquisition != nil || approvals != 1 {
                    t.Fatal(result, err, approvals)
                }
            case tc.dryRun:
                if err != nil || result.Preview == nil || approvals != 0 || result.Acquisition != nil {
                    t.Fatal(result, err, approvals)
                }
            case tc.override == "invalid":
                if !errors.As(err, &f) || f.Code != tc.wantCode || f.Input == nil || f.Input.Argument != "--webhook" || approvals != 0 || result.Acquisition != nil {
                    t.Fatal(result, err, approvals)
                }
            case tc.failBinding:
                if !errors.As(err, &f) || f.Code != tc.wantCode || result.Acquisition == nil || result.Acquisition.Status != "created" || approvals != 1 {
                    t.Fatal(result, err, approvals)
                }
            default:
                if err != nil || result.Binding == nil || result.Binding.Status != "ready" || approvals != 1 {
                    t.Fatal(result, err, approvals)
                }
            }
            if tc.wantEvent != "" {
                select {
                case got := <-received:
                    wantStatus := strings.TrimPrefix(tc.wantEvent, "cloud.acquire.")
                    if got.Event != tc.wantEvent || got.Status != wantStatus || got.Target != input.Name || got.path != wantPath || got.Reason != tc.wantCode || got.OccurredAt.IsZero() {
                        t.Fatal(got)
                    }
                default:
                    t.Fatalf("no %s webhook posted", tc.wantEvent)
                }
            }
            if len(received) != 0 {
                t.Fatal("unexpected webhook delivery")
            }
        })
    }
}
