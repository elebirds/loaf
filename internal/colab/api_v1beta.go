package colab

import (
    "context"
    "encoding/json"
    "errors"
    "net/http"
    "net/url"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

// V1Beta implements Google's official Colaboratory REST API
// (https://colaboratory.googleapis.com/v1beta) with LRO reconciliation.
type V1Beta struct {
    s *session
}

func (v *V1Beta) MinPollInterval() time.Duration     { return colabMinPollInterval }
func (v *V1Beta) DefaultPollInterval() time.Duration { return colabDefaultPollInterval }
func (v *V1Beta) MaxPollBackoff() time.Duration      { return colabMaxPollBackoff }

type v1RuntimeSpecKey struct {
    Variant     string `json:"variant"`
    Accelerator string `json:"accelerator"`
    Shape       string `json:"shape"`
}

type v1RuntimeSpec struct {
    Key      v1RuntimeSpecKey `json:"key"`
    Eligible bool             `json:"eligible"`
}

type v1ConnectionInfo struct {
    URL        string `json:"url"`
    Token      string `json:"token"`
    ExpireTime string `json:"expireTime"`
}

type v1Runtime struct {
    Name           string            `json:"name"`
    State          string            `json:"state"`
    RuntimeSpec    *v1RuntimeSpec    `json:"runtimeSpec"`
    ConnectionInfo *v1ConnectionInfo `json:"connectionInfo"`
}

type v1Operation struct {
    Name     string          `json:"name"`
    Done     bool            `json:"done"`
    Error    *v1OpError      `json:"error"`
    Response json.RawMessage `json:"response"`
}

type v1OpError struct {
    Code    int    `json:"code"`
    Message string `json:"message"`
    Status  string `json:"status"`
}

func canonicalRuntimeID(name string) string {
    trimmed := strings.TrimSpace(name)
    if i := strings.LastIndex(trimmed, "/"); i >= 0 {
        return trimmed[i+1:]
    }
    return trimmed
}

func canonicalOperationPath(opID string) string {
    trimmed := strings.TrimLeft(strings.TrimSpace(opID), "/")
    if strings.HasPrefix(trimmed, "v1beta/") {
        return "/" + trimmed
    }
    if strings.HasPrefix(trimmed, "operations/") {
        return "/v1beta/" + trimmed
    }
    return "/v1beta/operations/" + url.PathEscape(trimmed)
}

func (v *V1Beta) AccountInfo(ctx context.Context) (cloud.AccountInfo, error) {
    // Best-effort read-only CCU balance via ccu-info / v1/user-info; fall back to runtimespecs eligibility.
    if info, _, _, err := v.s.fetchUserInfo(ctx); err == nil {
        return info, nil
    }
    specs, err := v.listSpecs(ctx)
    if err != nil {
        return cloud.AccountInfo{}, err
    }
    info := cloud.AccountInfo{Provider: "colab"}
    seen := map[string]bool{}
    for _, spec := range specs {
        model := spec.Key.Accelerator
        if model == "" || model == "NONE" {
            model = "CPU"
        }
        if seen[model] {
            continue
        }
        seen[model] = true
        if spec.Eligible {
            info.EligibleModels = append(info.EligibleModels, model)
        } else {
            info.IneligibleModels = append(info.IneligibleModels, model)
        }
    }
    return info, nil
}

func (v *V1Beta) listSpecs(ctx context.Context) ([]v1RuntimeSpec, error) {
    status, hdr, data, err := v.s.do(ctx, requestOptions{
        method:       http.MethodGet,
        url:          v.s.v1betaBase + "/v1beta/runtimespecs",
        quotaProject: true,
    })
    if err != nil {
        return nil, &cloud.APIError{Code: "TRANSIENT_ERROR", BeforeMutation: true, Transient: true}
    }
    if status != http.StatusOK {
        return nil, classifyV1BetaError(status, hdr, data, v.s.now(), true)
    }
    var resp struct {
        RuntimeSpecs []v1RuntimeSpec `json:"runtimeSpecs"`
    }
    if err := json.Unmarshal(stripXSSI(data), &resp); err != nil {
        return nil, &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: status, BeforeMutation: true}
    }
    return resp.RuntimeSpecs, nil
}

func (v *V1Beta) Catalog(ctx context.Context, in cloud.CatalogInput) (cloud.CatalogPage, error) {
    if in.Category != "gpu" {
        return cloud.CatalogPage{}, &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY", BeforeMutation: true}
    }
    specs, err := v.listSpecs(ctx)
    if err != nil {
        return cloud.CatalogPage{}, err
    }
    query := strings.ToLower(strings.TrimSpace(in.Query))
    items := []cloud.CatalogItem{}
    seen := map[string]bool{}
    for _, spec := range specs {
        if !spec.Eligible {
            continue
        }
        variant := normalizeVariant(spec.Key.Variant, spec.Key.Accelerator)
        model := spec.Key.Accelerator
        if variant == "cpu" || model == "" || strings.EqualFold(model, "NONE") {
            model = "CPU"
        }
        key := variant + ":" + model
        if seen[key] {
            continue
        }
        seen[key] = true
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
    complete := true
    if in.Limit > 0 && len(items) > in.Limit {
        items = items[:in.Limit]
        complete = false
    }
    return cloud.CatalogPage{
        Account:    v.s.accountName,
        Product:    "api",
        Category:   "gpu",
        Source:     "colaboratory.googleapis.com/v1beta/runtimespecs",
        Items:      items,
        Examined:   len(specs),
        Complete:   complete,
        ObservedAt: v.s.now(),
    }, nil
}

func (v *V1Beta) toInstance(rt v1Runtime) cloud.Instance {
    id := canonicalRuntimeID(rt.Name)
    now := v.s.now()
    variant := "cpu"
    accel := ""
    shape := "standard"
    if rt.RuntimeSpec != nil {
        variant = normalizeVariant(rt.RuntimeSpec.Key.Variant, rt.RuntimeSpec.Key.Accelerator)
        accel = rt.RuntimeSpec.Key.Accelerator
        shape = normalizeShape(rt.RuntimeSpec.Key.Shape)
    }
    gpuCount := 0
    gpuModel := ""
    if variant == "gpu" || variant == "tpu" {
        gpuCount = 1
        gpuModel = accel
    }
    status := normalizeRuntimeState(rt.State)
    inst := cloud.Instance{
        Ref:                cloud.Ref{Provider: "colab", Product: "api", Account: v.s.accountName, ID: id},
        Name:               id,
        Status:             status,
        NativeStatus:       nonEmpty(rt.State, "RUNNING"),
        GPUModel:           gpuModel,
        GPUCount:           gpuCount,
        NoGPU:              variant == "cpu",
        AcceleratorVariant: variant,
        MachineShape:       shape,
        ObservedAt:         now,
    }
    if rt.ConnectionInfo != nil && rt.ConnectionInfo.URL != "" {
        inst.ProxyURL = rt.ConnectionInfo.URL
        if ts, err := time.Parse(time.RFC3339Nano, rt.ConnectionInfo.ExpireTime); err == nil {
            utc := ts.UTC()
            inst.ProxyExpiresAt = &utc
        }
    }
    return inst
}

func normalizeRuntimeState(state string) string {
    switch strings.ToUpper(strings.TrimSpace(state)) {
    case "", "RUNNING", "ACTIVE", "STATE_RUNNING":
        return "running"
    case "CREATING", "STARTING", "PROVISIONING", "PENDING":
        return "starting"
    case "DELETING", "STOPPING":
        return "stopping"
    case "DELETED", "STOPPED", "TERMINATED":
        return "released"
    default:
        return "running"
    }
}

func (v *V1Beta) List(ctx context.Context, limit int) (cloud.Page, error) {
    status, hdr, data, err := v.s.do(ctx, requestOptions{
        method:       http.MethodGet,
        url:          v.s.v1betaBase + "/v1beta/runtimes",
        quotaProject: true,
    })
    if err != nil {
        return cloud.Page{}, &cloud.APIError{Code: "TRANSIENT_ERROR", BeforeMutation: true, Transient: true}
    }
    if status != http.StatusOK {
        return cloud.Page{}, classifyV1BetaError(status, hdr, data, v.s.now(), true)
    }
    var resp struct {
        Runtimes []v1Runtime `json:"runtimes"`
    }
    if err := json.Unmarshal(stripXSSI(data), &resp); err != nil {
        return cloud.Page{}, &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: status, BeforeMutation: true}
    }
    instances := make([]cloud.Instance, 0, len(resp.Runtimes))
    for _, rt := range resp.Runtimes {
        if canonicalRuntimeID(rt.Name) == "" {
            continue
        }
        instances = append(instances, v.toInstance(rt))
    }
    complete := true
    if limit > 0 && len(instances) > limit {
        instances = instances[:limit]
        complete = false
    }
    return cloud.Page{
        Account:   v.s.accountName,
        Product:   "api",
        Instances: instances,
        Examined:  len(resp.Runtimes),
        Complete:  complete,
    }, nil
}

func (v *V1Beta) getRuntime(ctx context.Context, id string) (v1Runtime, error) {
    status, hdr, data, err := v.s.do(ctx, requestOptions{
        method:       http.MethodGet,
        url:          v.s.v1betaBase + "/v1beta/runtimes/" + url.PathEscape(id),
        quotaProject: true,
    })
    if err != nil {
        return v1Runtime{}, &cloud.APIError{Code: "TRANSIENT_ERROR", BeforeMutation: true, Transient: true}
    }
    if status != http.StatusOK {
        return v1Runtime{}, classifyV1BetaError(status, hdr, data, v.s.now(), true)
    }
    var rt v1Runtime
    if err := json.Unmarshal(stripXSSI(data), &rt); err != nil || canonicalRuntimeID(rt.Name) == "" {
        return v1Runtime{}, &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: status, BeforeMutation: true}
    }
    return rt, nil
}

func (v *V1Beta) Get(ctx context.Context, ref cloud.Ref) (cloud.Instance, error) {
    rt, err := v.getRuntime(ctx, ref.ID)
    if err != nil {
        return cloud.Instance{}, err
    }
    inst := v.toInstance(rt)
    if rt.ConnectionInfo != nil && rt.ConnectionInfo.URL != "" && rt.ConnectionInfo.Token != "" {
        proxy := v.proxyFromInfo(rt.ConnectionInfo)
        if kernels, kErr := v.s.probeKernels(ctx, proxy); kErr == nil {
            inst.Kernels = kernels
        }
    }
    return inst, nil
}

func (v *V1Beta) proxyFromInfo(ci *v1ConnectionInfo) cloud.ProxyConnection {
    out := cloud.ProxyConnection{URL: ci.URL, Token: ci.Token}
    if ts, err := time.Parse(time.RFC3339Nano, ci.ExpireTime); err == nil {
        utc := ts.UTC()
        out.ExpiresAt = &utc
    }
    return out
}

func (v *V1Beta) Proxy(ctx context.Context, ref cloud.Ref) (cloud.ProxyConnection, error) {
    rt, err := v.getRuntime(ctx, ref.ID)
    if err != nil {
        return cloud.ProxyConnection{}, err
    }
    if rt.ConnectionInfo == nil || rt.ConnectionInfo.URL == "" || rt.ConnectionInfo.Token == "" {
        return cloud.ProxyConnection{}, &cloud.APIError{Code: "PROVIDER_ERROR", BeforeMutation: true}
    }
    return v.proxyFromInfo(rt.ConnectionInfo), nil
}

func (v *V1Beta) Connection(context.Context, cloud.Ref) (cloud.Connection, error) {
    return cloud.Connection{}, &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
}

func (v *V1Beta) Create(context.Context, cloud.Plan, *cloud.Offer) (cloud.Ref, error) {
    return cloud.Ref{}, &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
}

func (v *V1Beta) Start(context.Context, cloud.Ref) error {
    return &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
}

func (v *V1Beta) Stop(context.Context, cloud.Ref) error {
    return &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
}

func v1SpecForPlan(plan cloud.Plan) v1RuntimeSpecKey {
    variant, accel := resolveAcceleratorSpec(plan)
    key := v1RuntimeSpecKey{Shape: "SHAPE_STANDARD"}
    if plan.Colab.HighMem {
        key.Shape = "SHAPE_HIGHMEM"
    }
    switch variant {
    case "gpu":
        key.Variant = "VARIANT_GPU"
        key.Accelerator = accel
    case "tpu":
        key.Variant = "VARIANT_TPU"
        key.Accelerator = accel
    default:
        key.Variant = "VARIANT_CPU"
        key.Accelerator = "NONE"
    }
    return key
}

func (v *V1Beta) CreateDirect(ctx context.Context, plan cloud.Plan, _ string, onOperation func(string) error) (cloud.Ref, error) {
    payload, err := json.Marshal(struct {
        RuntimeSpec struct {
            Key v1RuntimeSpecKey `json:"key"`
        } `json:"runtimeSpec"`
    }{
        RuntimeSpec: struct {
            Key v1RuntimeSpecKey `json:"key"`
        }{Key: v1SpecForPlan(plan)},
    })
    if err != nil {
        return cloud.Ref{}, err
    }
    status, hdr, data, err := v.s.do(ctx, requestOptions{
        method:       http.MethodPost,
        url:          v.s.v1betaBase + "/v1beta/runtimes",
        body:         payload,
        contentType:  "application/json",
        client:       v.s.assignHTTP,
        quotaProject: true,
    })
    if err != nil {
        return cloud.Ref{}, &cloud.APIError{Code: "UNCONFIRMED", Unconfirmed: true, Transient: true}
    }
    if status < 200 || status >= 300 {
        return cloud.Ref{}, classifyV1BetaError(status, hdr, data, v.s.now(), false)
    }
    cleaned := stripXSSI(data)
    // Response may be an Operation (LRO) or a direct Runtime.
    var op v1Operation
    if err := json.Unmarshal(cleaned, &op); err == nil && (strings.Contains(op.Name, "operations/") || op.Done || op.Error != nil || len(op.Response) > 0) {
        if op.Name != "" && onOperation != nil {
            if saveErr := onOperation(op.Name); saveErr != nil {
                return cloud.Ref{}, &cloud.APIError{Code: "UNCONFIRMED", Unconfirmed: true}
            }
        }
        if op.Done {
            return v.finishOperation(op)
        }
        if op.Name == "" {
            return cloud.Ref{}, &cloud.APIError{Code: "UNCONFIRMED", HTTPStatus: status, Unconfirmed: true}
        }
        return v.waitOperation(ctx, op.Name)
    }
    var rt v1Runtime
    if err := json.Unmarshal(cleaned, &rt); err == nil && canonicalRuntimeID(rt.Name) != "" {
        return cloud.Ref{Provider: "colab", Product: "api", Account: v.s.accountName, ID: canonicalRuntimeID(rt.Name)}, nil
    }
    return cloud.Ref{}, &cloud.APIError{Code: "UNCONFIRMED", HTTPStatus: status, Unconfirmed: true}
}

func (v *V1Beta) finishOperation(op v1Operation) (cloud.Ref, error) {
    if op.Error != nil {
        raw, _ := json.Marshal(struct {
            Error *v1OpError `json:"error"`
        }{Error: op.Error})
        status := http.StatusInternalServerError
        if op.Error.Code == 14 {
            status = http.StatusServiceUnavailable
        } else if op.Error.Code == 8 {
            status = http.StatusTooManyRequests
        } else if op.Error.Code == 9 {
            status = http.StatusPreconditionFailed
        } else if op.Error.Code == 7 {
            status = http.StatusForbidden
        }
        return cloud.Ref{}, classifyV1BetaError(status, nil, raw, v.s.now(), false)
    }
    var rt v1Runtime
    if err := json.Unmarshal(op.Response, &rt); err != nil || canonicalRuntimeID(rt.Name) == "" {
        return cloud.Ref{}, &cloud.APIError{Code: "UNCONFIRMED", Unconfirmed: true}
    }
    return cloud.Ref{Provider: "colab", Product: "api", Account: v.s.accountName, ID: canonicalRuntimeID(rt.Name)}, nil
}

func (v *V1Beta) waitOperation(ctx context.Context, opName string) (cloud.Ref, error) {
    waitCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
    defer cancel()
    pollEvery := v.s.opPollInterval
    if pollEvery <= 0 {
        pollEvery = 2 * time.Second
    }
    ticker := time.NewTicker(pollEvery)
    defer ticker.Stop()
    for {
        st, err := v.CheckOperation(waitCtx, opName)
        if err != nil {
            return cloud.Ref{}, &cloud.APIError{Code: "UNCONFIRMED", Unconfirmed: true}
        }
        if st.Done {
            if st.Err != nil {
                return cloud.Ref{}, st.Err
            }
            if st.Instance == nil {
                return cloud.Ref{}, &cloud.APIError{Code: "UNCONFIRMED", Unconfirmed: true}
            }
            return *st.Instance, nil
        }
        select {
        case <-waitCtx.Done():
            return cloud.Ref{}, &cloud.APIError{Code: "UNCONFIRMED", Unconfirmed: true}
        case <-ticker.C:
        }
    }
}

func (v *V1Beta) CheckOperation(ctx context.Context, opID string) (cloud.OperationStatus, error) {
    status, hdr, data, err := v.s.do(ctx, requestOptions{
        method:       http.MethodGet,
        url:          v.s.v1betaBase + canonicalOperationPath(opID),
        quotaProject: true,
    })
    if err != nil {
        return cloud.OperationStatus{}, &cloud.APIError{Code: "TRANSIENT_ERROR", BeforeMutation: true, Transient: true}
    }
    if status != http.StatusOK {
        return cloud.OperationStatus{}, classifyV1BetaError(status, hdr, data, v.s.now(), true)
    }
    var op v1Operation
    if err := json.Unmarshal(stripXSSI(data), &op); err != nil {
        return cloud.OperationStatus{}, &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: status, BeforeMutation: true}
    }
    if !op.Done {
        return cloud.OperationStatus{Done: false}, nil
    }
    ref, opErr := v.finishOperation(op)
    if opErr != nil {
        return cloud.OperationStatus{Done: true, Err: opErr}, nil
    }
    return cloud.OperationStatus{Done: true, Instance: &ref}, nil
}

func (v *V1Beta) Release(ctx context.Context, ref cloud.Ref) error {
    status, hdr, data, err := v.s.do(ctx, requestOptions{
        method:       http.MethodDelete,
        url:          v.s.v1betaBase + "/v1beta/runtimes/" + url.PathEscape(ref.ID),
        quotaProject: true,
    })
    if err != nil {
        return &cloud.APIError{Code: "UNCONFIRMED", Unconfirmed: true, Transient: true}
    }
    if status == http.StatusNotFound {
        return nil
    }
    if status < 200 || status >= 300 {
        return classifyV1BetaError(status, hdr, data, v.s.now(), false)
    }
    var op v1Operation
    if err := json.Unmarshal(stripXSSI(data), &op); err == nil && op.Name != "" && !op.Done {
        waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
        defer cancel()
        pollEvery := v.s.opPollInterval
        if pollEvery <= 0 {
            pollEvery = time.Second
        }
        ticker := time.NewTicker(pollEvery)
        defer ticker.Stop()
        for {
            opData, opErr := v.fetchOperation(waitCtx, op.Name)
            if opErr == nil && opData.Done {
                if opData.Error != nil {
                    _, err := v.finishOperation(opData)
                    var api *cloud.APIError
                    if errors.As(err, &api) && api.Code == "INSTANCE_NOT_FOUND" {
                        return nil
                    }
                    return err
                }
                return nil
            }
            select {
            case <-waitCtx.Done():
                return &cloud.APIError{Code: "UNCONFIRMED", Unconfirmed: true}
            case <-ticker.C:
            }
        }
    }
    return nil
}

func (v *V1Beta) fetchOperation(ctx context.Context, opID string) (v1Operation, error) {
    status, hdr, data, err := v.s.do(ctx, requestOptions{
        method:       http.MethodGet,
        url:          v.s.v1betaBase + canonicalOperationPath(opID),
        quotaProject: true,
    })
    if err != nil {
        return v1Operation{}, &cloud.APIError{Code: "TRANSIENT_ERROR", BeforeMutation: true, Transient: true}
    }
    if status != http.StatusOK {
        return v1Operation{}, classifyV1BetaError(status, hdr, data, v.s.now(), true)
    }
    var op v1Operation
    if err := json.Unmarshal(stripXSSI(data), &op); err != nil {
        return v1Operation{}, &cloud.APIError{Code: "PROVIDER_ERROR", HTTPStatus: status, BeforeMutation: true}
    }
    return op, nil
}

func (v *V1Beta) KeepAlive(ctx context.Context, ref cloud.Ref) (cloud.KeepAliveResult, error) {
    res := cloud.KeepAliveResult{ObservedAt: v.s.now()}
    proxy, err := v.Proxy(ctx, ref)
    if err != nil {
        return res, err
    }
    res.TokenRefreshed = true
    if err := v.s.pingTunnelKeepAlive(ctx, ref.ID); err == nil {
        res.TunnelPinged = true
    }
    if kernels, kErr := v.s.probeKernels(ctx, proxy); kErr == nil {
        res.Kernels = kernels
    } else {
        var api *cloud.APIError
        if errors.As(kErr, &api) && api.Code == "INSTANCE_NOT_FOUND" {
            return res, kErr
        }
    }
    return res, nil
}
