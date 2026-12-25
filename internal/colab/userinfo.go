package colab

import (
    "context"
    "encoding/json"
    "net/http"
    "net/url"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

type acceleratorGroup struct {
    Variant string   `json:"variant"`
    Models  []string `json:"models"`
}

type userInfoResponse struct {
    SubscriptionTier        json.RawMessage    `json:"subscriptionTier"`
    PaidComputeUnitsBalance *float64           `json:"paidComputeUnitsBalance"`
    EligibleAccelerators    []acceleratorGroup `json:"eligibleAccelerators"`
    IneligibleAccelerators  []acceleratorGroup `json:"ineligibleAccelerators"`
}

func parseSubscriptionTier(raw json.RawMessage) string {
    trimmed := strings.TrimSpace(string(raw))
    if trimmed == "" || trimmed == "null" {
        return ""
    }
    var n int
    if err := json.Unmarshal(raw, &n); err == nil {
        switch n {
        case 0:
            return "free"
        case 1:
            return "pro"
        case 2:
            return "pro_plus"
        default:
            return "paid"
        }
    }
    var s string
    if err := json.Unmarshal(raw, &s); err == nil {
        s = strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(s)), "SUBSCRIPTION_TIER_")
        return strings.ToLower(s)
    }
    return ""
}

type ccuInfoResponse struct {
    CurrentBalance        *float64 `json:"currentBalance"`
    ConsumptionRateHourly *float64 `json:"consumptionRateHourly"`
    AssignmentsCount      *int     `json:"assignmentsCount"`
    EligibleGPUs          []string `json:"eligibleGpus"`
    EligibleTPUs          []string `json:"eligibleTpus"`
}

func (s *session) fetchCCUInfo(ctx context.Context) (ccuInfoResponse, error) {
    status, hdr, data, err := s.do(ctx, requestOptions{
        method:  http.MethodGet,
        url:     s.tunBase + "/tun/m/ccu-info?authuser=0",
        headers: map[string]string{"X-Colab-Client-Agent": "colab-cli"},
    })
    if err != nil {
        return ccuInfoResponse{}, &cloud.APIError{Code: "TRANSIENT_ERROR", BeforeMutation: true, Transient: true}
    }
    if status != http.StatusOK {
        return ccuInfoResponse{}, classifyHTTPReadError(status, hdr, data, s.now())
    }
    var resp ccuInfoResponse
    if err := json.Unmarshal(stripXSSI(data), &resp); err != nil {
        return ccuInfoResponse{}, &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: status, BeforeMutation: true}
    }
    return resp, nil
}

func (s *session) fetchUserInfo(ctx context.Context) (cloud.AccountInfo, []acceleratorGroup, string, error) {
    info := cloud.AccountInfo{Provider: "colab"}
    var groups []acceleratorGroup
    source := ""

    // Query /tun/m/ccu-info first: works with zero-GCP credentials and returns
    // live balance, hourly burn rate, active assignment count, and eligible GPUs/TPUs.
    ccu, ccuErr := s.fetchCCUInfo(ctx)
    if ccuErr == nil {
        source = "colab.research.google.com/tun/m/ccu-info"
        info.ComputeUnitsBalance = ccu.CurrentBalance
        info.ConsumptionRateHourly = ccu.ConsumptionRateHourly
        info.ActiveAssignments = ccu.AssignmentsCount
        if len(ccu.EligibleGPUs) > 0 {
            groups = append(groups, acceleratorGroup{Variant: "GPU", Models: ccu.EligibleGPUs})
            info.EligibleModels = append(info.EligibleModels, ccu.EligibleGPUs...)
        }
        if len(ccu.EligibleTPUs) > 0 {
            groups = append(groups, acceleratorGroup{Variant: "TPU", Models: ccu.EligibleTPUs})
            info.EligibleModels = append(info.EligibleModels, ccu.EligibleTPUs...)
        }
    }

    // Consult colab.pa.googleapis.com/v1/user-info when ccu-info failed, omitted
    // accelerator eligibility, or a GCP quota project is configured.
    if ccuErr != nil || len(groups) == 0 || s.quotaProject != "" {
        status, hdr, data, err := s.do(ctx, requestOptions{
            method:  http.MethodGet,
            url:     s.userInfoBase + "/v1/user-info",
            headers: map[string]string{"X-Colab-Client-Agent": "colab-cli"},
        })
        var uiErr error
        if err != nil {
            uiErr = &cloud.APIError{Code: "TRANSIENT_ERROR", BeforeMutation: true, Transient: true}
        } else if status != http.StatusOK {
            uiErr = classifyHTTPReadError(status, hdr, data, s.now())
        } else {
            var resp userInfoResponse
            if jErr := json.Unmarshal(stripXSSI(data), &resp); jErr != nil {
                uiErr = &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: status, BeforeMutation: true}
            } else {
                if tier := parseSubscriptionTier(resp.SubscriptionTier); tier != "" {
                    info.SubscriptionTier = tier
                }
                if info.ComputeUnitsBalance == nil && resp.PaidComputeUnitsBalance != nil {
                    info.ComputeUnitsBalance = resp.PaidComputeUnitsBalance
                }
                if len(groups) == 0 && len(resp.EligibleAccelerators) > 0 {
                    groups = resp.EligibleAccelerators
                    source = "colab.pa.googleapis.com/v1/user-info"
                    for _, g := range resp.EligibleAccelerators {
                        info.EligibleModels = append(info.EligibleModels, g.Models...)
                    }
                }
                for _, g := range resp.IneligibleAccelerators {
                    info.IneligibleModels = append(info.IneligibleModels, g.Models...)
                }
                if source == "" {
                    source = "colab.pa.googleapis.com/v1/user-info"
                }
            }
        }
        if ccuErr != nil && uiErr != nil {
            return cloud.AccountInfo{}, nil, "", uiErr
        }
    }
    if source == "" {
        source = "colab.research.google.com/tun/m/ccu-info"
    }
    return info, groups, source, nil
}

func (s *session) validProxyURL(raw string) bool {
    u, err := url.Parse(strings.TrimSpace(raw))
    if err != nil || u.Host == "" {
        return false
    }
    if u.Scheme == "https" {
        return true
    }
    return s.allowHTTPProxy && u.Scheme == "http"
}

// probeKernels queries the runtime's Jupyter `/api/kernels` endpoint read-only
// to surface execution activity and idle-reclamation visibility.
func (s *session) probeKernels(ctx context.Context, proxy cloud.ProxyConnection) (*cloud.KernelSummary, error) {
    if !s.validProxyURL(proxy.URL) || proxy.Token == "" {
        return nil, &cloud.APIError{Code: "PROVIDER_ERROR", BeforeMutation: true}
    }
    endpoint := strings.TrimRight(proxy.URL, "/") + "/api/kernels"
    req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
    if err != nil {
        return nil, err
    }
    req.Header.Set("X-Colab-Runtime-Proxy-Token", proxy.Token)
    req.Header.Set("Accept", "application/json")
    resp, err := s.http.Do(req)
    if err != nil {
        return nil, &cloud.APIError{Code: "TRANSIENT_ERROR", BeforeMutation: true, Transient: true}
    }
    defer resp.Body.Close()
    data, err := readBounded(resp.Body, maxResponseBytes)
    if err != nil {
        return nil, &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: resp.StatusCode, BeforeMutation: true}
    }
    if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
        return nil, &cloud.APIError{Code: "INSTANCE_NOT_FOUND", HTTPStatus: resp.StatusCode, BeforeMutation: true}
    }
    if resp.StatusCode != http.StatusOK {
        return nil, classifyHTTPReadError(resp.StatusCode, resp.Header, data, s.now())
    }
    var kernels []struct {
        ExecutionState string `json:"execution_state"`
        Connections    int    `json:"connections"`
        LastActivity   string `json:"last_activity"`
    }
    if err := json.Unmarshal(stripXSSI(data), &kernels); err != nil {
        return nil, &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: resp.StatusCode, BeforeMutation: true}
    }
    summary := &cloud.KernelSummary{Count: len(kernels)}
    for _, k := range kernels {
        if strings.EqualFold(k.ExecutionState, "busy") {
            summary.BusyCount++
        }
        summary.Connections += k.Connections
        if k.LastActivity != "" {
            if ts, err := time.Parse(time.RFC3339Nano, k.LastActivity); err == nil {
                utc := ts.UTC()
                if summary.LastActivity == nil || utc.After(*summary.LastActivity) {
                    summary.LastActivity = &utc
                }
            }
        }
    }
    return summary, nil
}

func (s *session) pingTunnelKeepAlive(ctx context.Context, endpointID string) error {
    if endpointID == "" {
        return &cloud.APIError{Code: "BAD_REQUEST"}
    }
    u := s.tunBase + "/tun/m/" + url.PathEscape(endpointID) + "/keep-alive/?authuser=0"
    status, hdr, data, err := s.do(ctx, requestOptions{
        method: http.MethodGet,
        url:    u,
        headers: map[string]string{
            "X-Colab-Tunnel":       "Google",
            "X-Colab-Client-Agent": "colab-cli",
        },
    })
    if err != nil {
        return &cloud.APIError{Code: "TRANSIENT_ERROR", BeforeMutation: true, Transient: true}
    }
    if status >= 200 && status < 300 {
        return nil
    }
    return classifyHTTPReadError(status, hdr, data, s.now())
}
