package colab

import (
    "context"
    "crypto/sha256"
    "encoding/json"
    "errors"
    "fmt"
    "net/http"
    "net/url"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

// Tun implements Colab's zero-GCP tunnel control plane (/tun/m/* + /v1/user-info).
type Tun struct {
    s *session
}

func (t *Tun) MinPollInterval() time.Duration     { return colabMinPollInterval }
func (t *Tun) DefaultPollInterval() time.Duration { return colabDefaultPollInterval }
func (t *Tun) MaxPollBackoff() time.Duration      { return colabMaxPollBackoff }

func (t *Tun) AccountInfo(ctx context.Context) (cloud.AccountInfo, error) {
    info, _, _, err := t.s.fetchUserInfo(ctx)
    return info, err
}

func (t *Tun) Catalog(ctx context.Context, in cloud.CatalogInput) (cloud.CatalogPage, error) {
    if in.Category != "gpu" {
        return cloud.CatalogPage{}, &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY", BeforeMutation: true}
    }
    _, groups, source, err := t.s.fetchUserInfo(ctx)
    if err != nil {
        return cloud.CatalogPage{}, err
    }
    query := strings.ToLower(strings.TrimSpace(in.Query))
    items := []cloud.CatalogItem{}
    examined := 0
    for _, g := range groups {
        variant := strings.ToLower(strings.TrimSpace(g.Variant))
        for _, model := range g.Models {
            examined++
            if query != "" && !strings.Contains(strings.ToLower(model), query) && !strings.Contains(variant, query) {
                continue
            }
            items = append(items, cloud.CatalogItem{
                ID:     model,
                Name:   model,
                Kind:   variant,
                Vendor: acceleratorVendor(variant),
            })
        }
    }
    // CPU runtime is always available on Colab at 0 CCU/h.
    if query == "" || strings.Contains("cpu", query) {
        examined++
        items = append(items, cloud.CatalogItem{ID: "CPU", Name: "CPU (0 CCU/h)", Kind: "cpu"})
    }
    complete := true
    if in.Limit > 0 && len(items) > in.Limit {
        items = items[:in.Limit]
        complete = false
    }
    return cloud.CatalogPage{
        Account:    t.s.accountName,
        Product:    "tun",
        Category:   "gpu",
        Source:     source,
        Items:      items,
        Examined:   examined,
        Complete:   complete,
        ObservedAt: t.s.now(),
    }, nil
}

// flexEnum accepts either an integer enum or a string enum in Colab tunnel JSON.
type flexEnum struct {
    Int  int
    Text string
    Set  bool
}

func (f *flexEnum) UnmarshalJSON(data []byte) error {
    trimmed := strings.TrimSpace(string(data))
    if trimmed == "" || trimmed == "null" {
        return nil
    }
    var n int
    if err := json.Unmarshal(data, &n); err == nil {
        f.Int = n
        f.Set = true
        return nil
    }
    var s string
    if err := json.Unmarshal(data, &s); err == nil {
        f.Text = strings.TrimSpace(s)
        f.Set = true
        return nil
    }
    return nil
}

func (f flexEnum) variantString() string {
    if !f.Set {
        return ""
    }
    if f.Text != "" {
        return f.Text
    }
    switch f.Int {
    case 1:
        return "GPU"
    case 2:
        return "TPU"
    default:
        return "DEFAULT"
    }
}

func (f flexEnum) shapeString() string {
    if !f.Set {
        return ""
    }
    if f.Text != "" {
        return f.Text
    }
    if f.Int == 1 {
        return "HIGH_RAM"
    }
    return "STANDARD"
}

type tunAssignment struct {
    Endpoint         string           `json:"endpoint"`
    Accelerator      string           `json:"accelerator"`
    Variant          flexEnum         `json:"variant"`
    MachineShape     flexEnum         `json:"machineShape"`
    Shape            flexEnum         `json:"shape"`
    RuntimeProxyInfo *tunProxyPayload `json:"runtimeProxyInfo"`
}

type tunProxyPayload struct {
    Token                 string `json:"token"`
    TokenExpiresInSeconds int64  `json:"tokenExpiresInSeconds"`
    URL                   string `json:"url"`
}

func (t *Tun) listAssignments(ctx context.Context) ([]tunAssignment, error) {
    status, hdr, data, err := t.s.do(ctx, requestOptions{
        method:  http.MethodGet,
        url:     t.s.tunBase + "/tun/m/assignments?authuser=0",
        headers: map[string]string{"X-Colab-Client-Agent": "colab-cli"},
    })
    if err != nil {
        return nil, &cloud.APIError{Code: "TRANSIENT_ERROR", BeforeMutation: true, Transient: true}
    }
    if status != http.StatusOK {
        return nil, classifyHTTPReadError(status, hdr, data, t.s.now())
    }
    var resp struct {
        Assignments []tunAssignment `json:"assignments"`
    }
    if err := json.Unmarshal(stripXSSI(data), &resp); err != nil {
        return nil, &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: status, BeforeMutation: true}
    }
    return resp.Assignments, nil
}

func (t *Tun) toInstance(a tunAssignment) cloud.Instance {
    now := t.s.now()
    variant := normalizeVariant(a.Variant.variantString(), a.Accelerator)
    gpuCount := 0
    gpuModel := ""
    if variant == "gpu" || variant == "tpu" {
        gpuCount = 1
        gpuModel = a.Accelerator
    }
    shapeRaw := a.MachineShape.shapeString()
    if shapeRaw == "" {
        shapeRaw = a.Shape.shapeString()
    }
    inst := cloud.Instance{
        Ref:                cloud.Ref{Provider: "colab", Product: "tun", Account: t.s.accountName, ID: a.Endpoint},
        Name:               a.Endpoint,
        Status:             "running",
        NativeStatus:       "ASSIGNED",
        GPUModel:           gpuModel,
        GPUCount:           gpuCount,
        NoGPU:              variant == "cpu",
        AcceleratorVariant: variant,
        MachineShape:       normalizeShape(shapeRaw),
        ObservedAt:         now,
    }
    if a.RuntimeProxyInfo != nil && a.RuntimeProxyInfo.URL != "" {
        inst.ProxyURL = a.RuntimeProxyInfo.URL
        if a.RuntimeProxyInfo.TokenExpiresInSeconds > 0 {
            exp := now.Add(time.Duration(a.RuntimeProxyInfo.TokenExpiresInSeconds) * time.Second).UTC()
            inst.ProxyExpiresAt = &exp
        }
    }
    return inst
}

func (t *Tun) List(ctx context.Context, limit int) (cloud.Page, error) {
    assignments, err := t.listAssignments(ctx)
    if err != nil {
        return cloud.Page{}, err
    }
    instances := make([]cloud.Instance, 0, len(assignments))
    for _, a := range assignments {
        if a.Endpoint == "" {
            continue
        }
        instances = append(instances, t.toInstance(a))
    }
    complete := true
    if limit > 0 && len(instances) > limit {
        instances = instances[:limit]
        complete = false
    }
    return cloud.Page{
        Account:   t.s.accountName,
        Product:   "tun",
        Instances: instances,
        Examined:  len(assignments),
        Complete:  complete,
    }, nil
}

func (t *Tun) Get(ctx context.Context, ref cloud.Ref) (cloud.Instance, error) {
    assignments, err := t.listAssignments(ctx)
    if err != nil {
        return cloud.Instance{}, err
    }
    for _, a := range assignments {
        if a.Endpoint == ref.ID {
            inst := t.toInstance(a)
            var proxy cloud.ProxyConnection
            var pErr error
            if a.RuntimeProxyInfo != nil && a.RuntimeProxyInfo.URL != "" && a.RuntimeProxyInfo.Token != "" {
                proxy = cloud.ProxyConnection{URL: a.RuntimeProxyInfo.URL, Token: a.RuntimeProxyInfo.Token, ExpiresAt: inst.ProxyExpiresAt}
            } else {
                proxy, pErr = t.proxyFromEndpoint(ctx, ref)
                if pErr == nil {
                    inst.ProxyURL = proxy.URL
                    inst.ProxyExpiresAt = proxy.ExpiresAt
                }
            }
            if pErr == nil && proxy.URL != "" && proxy.Token != "" {
                if kernels, kErr := t.s.probeKernels(ctx, proxy); kErr == nil {
                    inst.Kernels = kernels
                }
            }
            return inst, nil
        }
    }
    return cloud.Instance{}, &cloud.APIError{Code: "INSTANCE_NOT_FOUND", BeforeMutation: true}
}

func (t *Tun) Proxy(ctx context.Context, ref cloud.Ref) (cloud.ProxyConnection, error) {
    if assignments, err := t.listAssignments(ctx); err == nil {
        for _, a := range assignments {
            if a.Endpoint == ref.ID {
                if a.RuntimeProxyInfo != nil && a.RuntimeProxyInfo.URL != "" && a.RuntimeProxyInfo.Token != "" {
                    out := cloud.ProxyConnection{URL: a.RuntimeProxyInfo.URL, Token: a.RuntimeProxyInfo.Token}
                    if a.RuntimeProxyInfo.TokenExpiresInSeconds > 0 {
                        exp := t.s.now().Add(time.Duration(a.RuntimeProxyInfo.TokenExpiresInSeconds) * time.Second).UTC()
                        out.ExpiresAt = &exp
                    }
                    return out, nil
                }
                break
            }
        }
    }
    return t.proxyFromEndpoint(ctx, ref)
}

func (t *Tun) proxyFromEndpoint(ctx context.Context, ref cloud.Ref) (cloud.ProxyConnection, error) {
    q := url.Values{}
    q.Set("endpoint", ref.ID)
    q.Set("port", "8080")
    q.Set("authuser", "0")
    status, hdr, data, err := t.s.do(ctx, requestOptions{
        method:  http.MethodGet,
        url:     t.s.tunBase + "/tun/m/runtime-proxy-token?" + q.Encode(),
        headers: map[string]string{"X-Colab-Client-Agent": "colab-cli"},
    })
    if err != nil {
        return cloud.ProxyConnection{}, &cloud.APIError{Code: "TRANSIENT_ERROR", BeforeMutation: true, Transient: true}
    }
    if status != http.StatusOK {
        return cloud.ProxyConnection{}, classifyHTTPReadError(status, hdr, data, t.s.now())
    }
    var resp tunProxyPayload
    if err := json.Unmarshal(stripXSSI(data), &resp); err != nil || resp.URL == "" || resp.Token == "" {
        return cloud.ProxyConnection{}, &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: status, BeforeMutation: true}
    }
    out := cloud.ProxyConnection{URL: resp.URL, Token: resp.Token}
    if resp.TokenExpiresInSeconds > 0 {
        exp := t.s.now().Add(time.Duration(resp.TokenExpiresInSeconds) * time.Second).UTC()
        out.ExpiresAt = &exp
    }
    return out, nil
}

func (t *Tun) Connection(context.Context, cloud.Ref) (cloud.Connection, error) {
    return cloud.Connection{}, &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
}

func (t *Tun) Create(context.Context, cloud.Plan, *cloud.Offer) (cloud.Ref, error) {
    return cloud.Ref{}, &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
}

func (t *Tun) Start(context.Context, cloud.Ref) error {
    return &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
}

func (t *Tun) Stop(context.Context, cloud.Ref) error {
    return &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
}

// notebookHash formats a deterministic 44-character web-safe UUID expected by /tun/m/assign.
func notebookHash(requestID string) string {
    sum := sha256.Sum256([]byte("loaf-colab:" + requestID))
    sum[6] = (sum[6] & 0x0f) | 0x50
    sum[8] = (sum[8] & 0x3f) | 0x80
    uuidStr := fmt.Sprintf("%08x_%04x_%04x_%04x_%012x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
    return uuidStr + strings.Repeat(".", 44-len(uuidStr))
}

func isHighMemOnlyAccelerator(accel string) bool {
    switch strings.ToUpper(strings.TrimSpace(accel)) {
    case "L4", "V5E1", "V6E1":
        return true
    default:
        return false
    }
}

func tunAssignParams(plan cloud.Plan, requestID string) url.Values {
    q := url.Values{}
    q.Set("nbh", notebookHash(requestID))
    q.Set("authuser", "0")
    variant, accel := resolveAcceleratorSpec(plan)
    switch variant {
    case "gpu":
        q.Set("variant", "GPU")
        q.Set("accelerator", accel)
    case "tpu":
        q.Set("variant", "TPU")
        q.Set("accelerator", accel)
    default:
        q.Set("variant", "DEFAULT")
        q.Set("accelerator", "NONE")
    }
    if plan.Colab.HighMem && !isHighMemOnlyAccelerator(accel) {
        q.Set("shape", "hm")
    }
    return q
}

func (t *Tun) CreateDirect(ctx context.Context, plan cloud.Plan, requestID string, _ func(string) error) (cloud.Ref, error) {
    q := tunAssignParams(plan, requestID)
    assignURL := t.s.tunBase + "/tun/m/assign?" + q.Encode()

    // Phase 1: GET obtains an XSRF token (or discovers an already assigned endpoint for this nbh).
    status, hdr, data, err := t.s.do(ctx, requestOptions{
        method:  http.MethodGet,
        url:     assignURL,
        headers: map[string]string{"X-Colab-Client-Agent": "colab-cli"},
    })
    if err != nil {
        return cloud.Ref{}, &cloud.APIError{Code: "TRANSIENT_ERROR", BeforeMutation: true, Transient: true}
    }
    if status != http.StatusOK {
        apiErr := classifyTunAssignError(status, hdr, data, t.s.now())
        apiErr.BeforeMutation = true
        return cloud.Ref{}, apiErr
    }
    var probe struct {
        Token    string       `json:"token"`
        Endpoint string       `json:"endpoint"`
        Outcome  outcomeValue `json:"outcome"`
    }
    if err := json.Unmarshal(stripXSSI(data), &probe); err != nil {
        return cloud.Ref{}, &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: status, BeforeMutation: true}
    }
    if probe.Endpoint != "" {
        return cloud.Ref{Provider: "colab", Product: "tun", Account: t.s.accountName, ID: probe.Endpoint}, nil
    }
    if probe.Outcome.isDenylisted() {
        return cloud.Ref{}, &cloud.APIError{Code: "ACCOUNT_RESTRICTED", HTTPStatus: status, BeforeMutation: true}
    }
    if probe.Token == "" {
        return cloud.Ref{}, &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: status, BeforeMutation: true}
    }

    // Phase 2: POST allocates the runtime with X-Goog-Colab-Token.
    status, hdr, data, err = t.s.do(ctx, requestOptions{
        method: http.MethodPost,
        url:    assignURL,
        client: t.s.assignHTTP,
        headers: map[string]string{
            "X-Colab-Client-Agent": "colab-cli",
            "X-Goog-Colab-Token":   probe.Token,
        },
    })
    if err != nil {
        if errors.Is(err, context.Canceled) {
            return cloud.Ref{}, &cloud.APIError{Code: "UNCONFIRMED", Unconfirmed: true}
        }
        return cloud.Ref{}, &cloud.APIError{Code: "UNCONFIRMED", Unconfirmed: true, Transient: true}
    }
    if status != http.StatusOK {
        return cloud.Ref{}, classifyTunAssignError(status, hdr, data, t.s.now())
    }
    var assigned struct {
        Endpoint string       `json:"endpoint"`
        Outcome  outcomeValue `json:"outcome"`
    }
    if err := json.Unmarshal(stripXSSI(data), &assigned); err != nil {
        return cloud.Ref{}, &cloud.APIError{Code: "UNCONFIRMED", HTTPStatus: status, Unconfirmed: true}
    }
    if assigned.Outcome.isDenylisted() {
        return cloud.Ref{}, &cloud.APIError{Code: "ACCOUNT_RESTRICTED", HTTPStatus: status}
    }
    if assigned.Outcome.isQuotaExceeded() {
        return cloud.Ref{}, &cloud.APIError{Code: "QUOTA_EXCEEDED", HTTPStatus: status}
    }
    if assigned.Outcome.isVariantUnavailable() {
        return cloud.Ref{}, &cloud.APIError{Code: "NO_STOCK", HTTPStatus: status, NoStock: true, Transient: true}
    }
    if assigned.Endpoint == "" {
        return cloud.Ref{}, &cloud.APIError{Code: "UNCONFIRMED", HTTPStatus: status, Unconfirmed: true}
    }
    return cloud.Ref{Provider: "colab", Product: "tun", Account: t.s.accountName, ID: assigned.Endpoint}, nil
}

func (t *Tun) Release(ctx context.Context, ref cloud.Ref) error {
    unassignURL := t.s.tunBase + "/tun/m/unassign/" + url.PathEscape(ref.ID) + "?authuser=0"
    status, hdr, data, err := t.s.do(ctx, requestOptions{
        method:  http.MethodGet,
        url:     unassignURL,
        headers: map[string]string{"X-Colab-Client-Agent": "colab-cli"},
    })
    if err != nil {
        return &cloud.APIError{Code: "TRANSIENT_ERROR", BeforeMutation: true, Transient: true}
    }
    if status == http.StatusNotFound {
        return nil
    }
    if status != http.StatusOK {
        return classifyHTTPReadError(status, hdr, data, t.s.now())
    }
    var probe struct {
        Token string `json:"token"`
    }
    if err := json.Unmarshal(stripXSSI(data), &probe); err != nil || probe.Token == "" {
        return &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: status, BeforeMutation: true}
    }
    status, hdr, data, err = t.s.do(ctx, requestOptions{
        method: http.MethodPost,
        url:    unassignURL,
        headers: map[string]string{
            "X-Colab-Client-Agent": "colab-cli",
            "X-Goog-Colab-Token":   probe.Token,
        },
    })
    if err != nil {
        return &cloud.APIError{Code: "UNCONFIRMED", Unconfirmed: true, Transient: true}
    }
    if status == http.StatusOK || status == http.StatusNoContent || status == http.StatusNotFound {
        return nil
    }
    if status >= 500 {
        return &cloud.APIError{Code: "UNCONFIRMED", HTTPStatus: status, Unconfirmed: true}
    }
    return classifyHTTPReadError(status, hdr, data, t.s.now())
}

func (t *Tun) KeepAlive(ctx context.Context, ref cloud.Ref) (cloud.KeepAliveResult, error) {
    res := cloud.KeepAliveResult{ObservedAt: t.s.now()}
    if err := t.s.pingTunnelKeepAlive(ctx, ref.ID); err != nil {
        return res, err
    }
    res.TunnelPinged = true
    proxy, err := t.Proxy(ctx, ref)
    if err != nil {
        return res, err
    }
    res.TokenRefreshed = true
    if kernels, kErr := t.s.probeKernels(ctx, proxy); kErr == nil {
        res.Kernels = kernels
    } else {
        var api *cloud.APIError
        if errors.As(kErr, &api) && api.Code == "INSTANCE_NOT_FOUND" {
            return res, kErr
        }
    }
    return res, nil
}

func resolveAcceleratorSpec(plan cloud.Plan) (variant, accel string) {
    variant = strings.ToLower(strings.TrimSpace(plan.Colab.Variant))
    if variant == "cpu" {
        return "cpu", "NONE"
    }
    if len(plan.Requirements.GPUModels) > 0 {
        accel = strings.ToUpper(strings.TrimSpace(plan.Requirements.GPUModels[0]))
    }
    if variant == "" {
        if strings.HasPrefix(accel, "V2") || strings.HasPrefix(accel, "V5") || strings.HasPrefix(accel, "V6") || strings.Contains(accel, "TPU") {
            variant = "tpu"
        } else if accel == "" || accel == "CPU" || accel == "NONE" {
            return "cpu", "NONE"
        } else {
            variant = "gpu"
        }
    }
    return variant, accel
}

func normalizeVariant(raw, accel string) string {
    v := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(raw)), "VARIANT_")
    switch v {
    case "GPU":
        return "gpu"
    case "TPU":
        return "tpu"
    case "CPU", "DEFAULT", "NONE", "":
        if strings.TrimSpace(accel) != "" && !strings.EqualFold(accel, "NONE") {
            return "gpu"
        }
        return "cpu"
    default:
        return strings.ToLower(v)
    }
}

func normalizeShape(raw string) string {
    s := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(raw)), "SHAPE_")
    switch s {
    case "HM", "HIGHMEM", "HIGH_MEM", "HIGH_RAM", "HIGH_MEMORY":
        return "highmem"
    default:
        return "standard"
    }
}

func acceleratorVendor(variant string) string {
    switch variant {
    case "gpu":
        return "nvidia"
    case "tpu":
        return "google"
    default:
        return ""
    }
}
