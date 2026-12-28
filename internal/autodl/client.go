// Package autodl adapts ordinary/Pro web sessions and the Pro developer API.
// It never sends platform credentials to the remote experiment runner.
package autodl

import (
    "bytes"
    "cmp"
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "io"
    "math"
    "net/http"
    "net/url"
    "regexp"
    "slices"
    "sort"
    "strconv"
    "strings"
    "sync"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

const (
    maxParallelQuotes        = 5
    defaultQuoteBudget       = 25
    discountedHintPercentage = 85
)

// Factory manually composes the two concrete products. HTTP is an injectable
// transport for contract tests, not a configurable platform/token destination.
type Factory struct {
    HTTP        *http.Client
    LookupEnv   func(string) (string, bool)
    ReadSession func(context.Context, cloud.CredentialRef) (cloud.Session, error)
    SaveSession func(context.Context, cloud.Account, cloud.Session) error
}

// Open resolves a user-owned credential reference only when an API is needed.
func (f Factory) Open(ctx context.Context, name string, a cloud.Account, product string) (cloud.Provider, error) {
    if err := a.Validate(); err != nil {
        return nil, err
    }
    if !cloud.ValidProduct(product) {
        return nil, &cloud.APIError{Code: "BAD_REQUEST"}
    }
    if a.Credential.Mode == "developer" && product != "pro" {
        return nil, &cloud.APIError{Code: "UNSUPPORTED_AUTH_PRODUCT"}
    }
    if err := ctx.Err(); err != nil {
        return nil, err
    }
    token := ""
    var session *cloud.Session
    if a.Credential.Env != "" && f.LookupEnv != nil {
        token, _ = f.LookupEnv(a.Credential.Env)
    } else if a.Credential.Key != "" {
        if f.ReadSession == nil {
            return nil, &cloud.APIError{Code: "CREDENTIAL_STORE_UNAVAILABLE"}
        }
        s, err := f.ReadSession(ctx, a.Credential)
        if err != nil {
            var api *cloud.APIError
            if errors.As(err, &api) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
                return nil, err
            }
            return nil, &cloud.APIError{Code: "CREDENTIAL_STORE_UNAVAILABLE"}
        }
        token = s.Token
        session = &s
    }
    if token == "" || strings.ContainsAny(token, "\r\n\x00") {
        return nil, &cloud.APIError{Code: "AUTH_REQUIRED"}
    }
    api := f.newAPI(a, product, token)
    api.account = name
    api.session = session
    api.refresh = f.Login
    api.saveSession = f.SaveSession
    if a.Credential.Identity != (cloud.Identity{}) {
        actual, standard, pro, err := api.inspectIdentity(ctx)
        if err != nil {
            return nil, err
        }
        if actual != a.Credential.Identity {
            return nil, &cloud.APIError{Code: "IDENTITY_MISMATCH"}
        }
        if product == "standard" && !standard || product == "pro" && pro != nil && !*pro {
            return nil, &cloud.APIError{Code: "PermissionDenied"}
        }
    }
    if a.Credential.Mode == "developer" {
        return &Pro{api}, nil
    }
    if product == "pro" {
        return &WebPro{api}, nil
    }
    return &Standard{api: api}, nil
}

func (f Factory) newAPI(a cloud.Account, product, token string) *api {
    client := http.Client{Timeout: 20 * time.Second}
    if f.HTTP != nil {
        client = *f.HTTP
    }
    // Even same-host redirects are not part of this API's contract. Never copy
    // Authorization to a redirected URL, and never replay a redirected POST.
    client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
    if client.Timeout == 0 || client.Timeout > 30*time.Second {
        client.Timeout = 20 * time.Second
    }
    api := &api{settings: a, product: product, token: token, http: &client, host: "https://www.autodl.com", prefix: "/api/v1/instance"}
    if product == "pro" {
        api.prefix = "/api/v1/instance/pro"
    }
    if a.Credential.Mode == "developer" {
        api.host, api.prefix = "https://api.autodl.com", "/api/v1/dev/instance/pro"
    }
    return api
}

type api struct {
    account            string
    settings           cloud.Account
    product            string
    mu                 sync.Mutex
    token              string
    session            *cloud.Session
    refresh            func(context.Context, cloud.LoginInput) (cloud.Session, error)
    saveSession        func(context.Context, cloud.Account, cloud.Session) error
    noRefresh          bool
    refreshFailedToken string
    refreshErr         error
    http               *http.Client
    host, prefix       string
}

func (a *api) currentToken() string {
    a.mu.Lock()
    defer a.mu.Unlock()
    return a.token
}

func (a *api) setToken(token string) {
    a.mu.Lock()
    a.token = token
    a.mu.Unlock()
}

func (a *api) canRefresh() bool {
    a.mu.Lock()
    defer a.mu.Unlock()
    return !a.noRefresh && a.settings.Credential.Mode == "session" && a.session != nil && a.session.Digest != "" && a.refresh != nil
}

func permanentRefreshFailure(err error) bool {
    if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
        return false
    }
    var api *cloud.APIError
    if !errors.As(err, &api) {
        return false
    }
    switch api.Code {
    case "AUTH_CHALLENGE_REQUIRED", "AUTH_INVALID_CREDENTIALS", "AUTH_FAILED", "IDENTITY_MISMATCH":
        return true
    }
    return false
}

// refreshSession transparently re-authenticates once using the stored SHA-1 digest.
// Concurrent callers observing the same expired token share one login attempt;
// challenges (captcha/SMS) stop cleanly without looping.
func (a *api) refreshSession(ctx context.Context, failedToken string) (string, error) {
    a.mu.Lock()
    defer a.mu.Unlock()
    if a.token != "" && a.token != failedToken {
        return a.token, nil
    }
    if a.refreshErr != nil && a.refreshFailedToken == failedToken {
        return "", a.refreshErr
    }
    if a.noRefresh || a.settings.Credential.Mode != "session" || a.session == nil || a.session.Digest == "" || a.refresh == nil {
        return "", nil
    }
    in := cloud.LoginInput{
        Username:  a.session.Username,
        PhoneArea: a.session.PhoneArea,
        Digest:    a.session.Digest,
        DeviceID:  a.session.DeviceID,
    }
    fresh, err := a.refresh(ctx, in)
    if err != nil {
        if permanentRefreshFailure(err) {
            a.refreshFailedToken = failedToken
            a.refreshErr = err
        }
        return "", err
    }
    if a.settings.Credential.Identity != (cloud.Identity{}) && fresh.Identity != a.settings.Credential.Identity {
        err = &cloud.APIError{Code: "IDENTITY_MISMATCH"}
        a.refreshFailedToken = failedToken
        a.refreshErr = err
        return "", err
    }
    a.token = fresh.Token
    updated := fresh
    a.session = &updated
    a.refreshFailedToken = ""
    a.refreshErr = nil
    if a.saveSession != nil && a.settings.Credential.Key != "" {
        saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
        _ = a.saveSession(saveCtx, a.settings, fresh)
        cancel()
    }
    return a.token, nil
}

// Standard uses a web-session token, with ordinary console inventory.
type Standard struct {
    *api
    regionMu      sync.Mutex
    publicRegions []string
}

// Pro uses a developer token. The public Pro API has no read-only stock/quote
// endpoint; it deliberately does not implement cloud.Inventory.
type Pro struct{ *api }

type object map[string]json.RawMessage

func text(o object, key string) string {
    var value string
    _ = json.Unmarshal(o[key], &value)
    return value
}

func integer64(o object, key string) *int64 {
    raw := o[key]
    if len(raw) == 0 || string(raw) == "null" {
        return nil
    }
    var number json.Number
    if json.Unmarshal(raw, &number) != nil {
        return nil
    }
    n, err := strconv.ParseInt(number.String(), 10, 64)
    if err != nil || n < 0 {
        return nil
    }
    return &n
}

func integer(o object, key string) *int {
    n := integer64(o, key)
    if n == nil || *n > math.MaxInt {
        return nil
    }
    value := int(*n)
    return &value
}

func (a *api) ref(id string) cloud.Ref {
    return cloud.Ref{Provider: "autodl", Product: a.product, Account: a.account, ID: id}
}

func (a *api) check(ref cloud.Ref) error {
    if ref != a.ref(ref.ID) || !validID.MatchString(ref.ID) {
        return &cloud.APIError{Code: "INVALID_INSTANCE"}
    }
    return nil
}

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// request preserves ambiguity on every mutating transport or server failure.
// Only recognized codes affect policy. The local caller also gets the original error.
// When a saved session with a stored SHA-1 digest encounters 401/TokenExpired,
// it refreshes once transparently and retries the rejected request once.
func (a *api) request(ctx context.Context, method, path string, body any, mutation bool) (json.RawMessage, error) {
    usedToken := a.currentToken()
    raw, authExpired, err := a.requestOnce(ctx, method, path, body, mutation, usedToken)
    if err != nil && authExpired && a.canRefresh() {
        newToken, refreshErr := a.refreshSession(ctx, usedToken)
        if refreshErr != nil {
            return nil, refreshErr
        }
        if newToken != "" {
            raw, _, err = a.requestOnce(ctx, method, path, body, mutation, newToken)
        }
    }
    return raw, err
}

func (a *api) requestOnce(ctx context.Context, method, path string, body any, mutation bool, token string) (json.RawMessage, bool, error) {
    data, err := json.Marshal(body)
    if err != nil {
        return nil, false, err
    }
    address := a.host + a.endpoint(path)
    var input io.Reader = bytes.NewReader(data)
    if method == http.MethodGet {
        values := url.Values{}
        for key, value := range body.(map[string]string) {
            values.Set(key, value)
        }
        address += "?" + values.Encode()
        input = nil
    }
    request, err := http.NewRequestWithContext(ctx, method, address, input)
    if err != nil {
        return nil, false, &cloud.APIError{Code: "BAD_REQUEST"}
    }
    request.Header.Set("Authorization", token)
    request.Header.Set("Content-Type", "application/json")
    request.Header.Set("Accept", "application/json")
    request.Header.Set("User-Agent", "loaf")
    if a.settings.Credential.Mode == "session" && a.settings.AppVersion != "" {
        request.Header.Set("appversion", a.settings.AppVersion)
    }
    response, err := a.http.Do(request)
    if err != nil {
        return nil, false, &cloud.APIError{Code: "TRANSPORT", Transient: true, Unconfirmed: mutation}
    }
    defer response.Body.Close()
    failure := &cloud.APIError{Code: "INVALID_RESPONSE", HTTPStatus: response.StatusCode, Unconfirmed: mutation}
    failure.Transient = response.StatusCode == 429 || response.StatusCode == 408 || response.StatusCode >= 500
    failure.RetryAfter = retryAfter(response.Header.Get("Retry-After"))
    raw, err := io.ReadAll(io.LimitReader(response.Body, 4*1024*1024+1))
    if err != nil || len(raw) > 4*1024*1024 {
        return nil, false, failure
    }
    var envelope struct {
        Code    json.RawMessage `json:"code"`
        Msg     json.RawMessage `json:"msg"`
        Message json.RawMessage `json:"message"`
        Data    json.RawMessage `json:"data"`
    }
    var code string
    valid := json.Unmarshal(raw, &envelope) == nil
    if valid && len(envelope.Code) > 0 && json.Unmarshal(envelope.Code, &code) != nil {
        // Preserve numeric codes exactly, but only string codes can classify
        // a response as success or a confirmed rejection.
        var number json.Number
        _ = json.Unmarshal(envelope.Code, &number)
        code = number.String()
        valid = false
    }
    if code != "Success" {
        failure.RawCode = code
        _ = json.Unmarshal(envelope.Msg, &failure.RawMessage)
        if failure.RawMessage == "" {
            _ = json.Unmarshal(envelope.Message, &failure.RawMessage)
        }
    }
    if !valid {
        if response.StatusCode == 401 {
            failure.Code = "AUTH_REQUIRED"
            failure.Unconfirmed = false
            return nil, true, failure
        }
        return nil, false, failure
    }
    if response.StatusCode < 200 || response.StatusCode >= 300 {
        if response.StatusCode == 401 || response.StatusCode == 403 {
            failure.Code = "AUTH_REQUIRED"
            failure.Unconfirmed = false
            return nil, response.StatusCode == 401, failure
        }
        return nil, false, failure
    }
    if code != "Success" {
        // Deliberately narrow: no message matching or retrying arbitrary API
        // errors. Unknown failure codes require human inspection, not a charge.
        authExpired := false
        switch code {
        case "NoStock", "GPUStockNotEnough", "MachineGpuNumUpdateFailed":
            failure.Code = "NO_STOCK"
            failure.NoStock = true
            failure.Unconfirmed = false
        case "TokenExpired", "InvalidToken", "AuthenticationFailed", "AuthorizeFailed":
            failure.Code = "AUTH_REQUIRED"
            failure.Unconfirmed = false
            authExpired = true
        case "NeedCaptcha", "CaptchaRequired", "NeedSMS", "SMSRequired", "VerifyCodeRequired", "NeedVerifyCode":
            failure.Code = "AUTH_CHALLENGE_REQUIRED"
            failure.Unconfirmed = false
        case "InstanceNotFound", "InstanceNotExist", "NotFound", "RecordNotFound":
            failure.Code = "INSTANCE_NOT_FOUND"
            failure.Unconfirmed = false
        case "RequestParameterIsWrong", "InvalidParameter", "InsufficientBalance", "PermissionDenied":
            failure.Code = code
            failure.Unconfirmed = false
        default:
            failure.Code = "PROVIDER_REJECTED"
        }
        return nil, authExpired, failure
    }
    if envelope.Data == nil {
        return nil, false, failure
    }
    return envelope.Data, false, nil
}

// endpoint follows the web console's explicit subaccount namespace. The three
// shared Pro catalogs are intentionally not rewritten; this is not a generic
// URL transformer and never applies to developer-token requests.
func (a *api) endpoint(path string) string {
    if a.settings.Credential.Mode != "session" || a.settings.Credential.Identity.Kind != "sub" {
        return path
    }
    switch path {
    case "/api/v1/machine_pro/gpu_type", "/api/v1/machine_pro/gpu_spec_config", "/api/v1/machine_pro/get/gpu_spec_config":
        return path
    }
    if path == "/api/v1" {
        return "/api/v1/sub_user"
    }
    return strings.Replace(path, "/api/v1/", "/api/v1/sub_user/", 1)
}

func retryAfter(value string) time.Duration {
    if n, err := strconv.Atoi(value); err == nil && n >= 0 {
        return time.Duration(min(n, 86400)) * time.Second
    }
    if at, err := http.ParseTime(value); err == nil {
        return max(0, min(time.Until(at), 24*time.Hour))
    }
    return 0
}

type listResponse struct {
    List    []object `json:"list"`
    Total   *int     `json:"result_total"`
    MaxPage *int     `json:"max_page"`
}

func (a *api) list(ctx context.Context, limit int) ([]object, bool, error) {
    result := []object{}
    size := min(100, limit)
    for page := 1; len(result) < limit; page++ {
        body := map[string]any{"page_index": page, "page_size": size}
        endpoint := a.prefix + "/list"
        if a.settings.Credential.Mode == "session" {
            endpoint = a.prefix
            body["date_from"], body["date_to"], body["status"], body["charge_type"] = "", "", []string{}, []string{}
        }
        raw, err := a.request(ctx, "POST", endpoint, body, false)
        if err != nil {
            return result, false, err
        }
        var data listResponse
        if json.Unmarshal(raw, &data) != nil || data.List == nil || len(data.List) > size {
            return result, false, &cloud.APIError{Code: "INVALID_RESPONSE"}
        }
        take := min(len(data.List), limit-len(result))
        result = append(result, data.List[:take]...)
        if take < len(data.List) {
            return result, false, nil
        }
        if len(data.List) < size || data.Total != nil && *data.Total <= len(result) || data.MaxPage != nil && page >= *data.MaxPage {
            return result, true, nil
        }
    }
    return result, false, nil
}

func (a *api) instance(o object) (cloud.Instance, error) {
    id := text(o, "uuid")
    if !validID.MatchString(id) {
        return cloud.Instance{}, &cloud.APIError{Code: "INVALID_RESPONSE"}
    }
    native := text(o, "status")
    status := "unknown"
    switch native {
    case "running", "released", "restarting":
        status = native
    case "shutdown", "stopped":
        status = "stopped"
    case "starting", "powering_on", "created", "creating", "pulling_in_creating", "pulled_in_creating":
        status = "starting"
    case "stopping", "powering_off", "shutting_down":
        status = "stopping"
    }
    result := cloud.Instance{
        Ref: a.ref(id), Name: cmp.Or(text(o, "name"), text(o, "machine_alias")),
        Status: status, NativeStatus: native, Region: text(o, "region_sign"),
        GPUModel: cmp.Or(text(o, "snapshot_gpu_alias_name"), text(o, "gpu_name")),
        PayMode:  text(o, "charge_type"), NoGPU: text(o, "start_mode") == "non_gpu",
        CloneDataStatus: cloneDataStatus(o), ObservedAt: time.Now().UTC(),
    }
    if mode := text(o, "start_mode"); mode == "gpu" || mode == "non_gpu" {
        result.StartMode = mode
    }
    if a.product == "standard" {
        standardFields(o, &result)
        result.ReleaseSoon = result.ReleaseAt != nil && result.ReleaseAt.Sub(result.ObservedAt) <= 72*time.Hour
        result.RetiringSoon = result.RentDeadline != nil && result.RentDeadline.Sub(result.ObservedAt) <= 7*24*time.Hour
    }
    if count := integer(o, "req_gpu_amount"); count != nil {
        result.GPUCount = *count
    }
    // Unlike the machine inventory hint, the instance's payg_price is already
    // the whole-instance hourly rate in milli-CNY (the console divides by 1000).
    if price := integer64(o, "payg_price"); price != nil && *price > 0 {
        result.HourlyPrice, _ = cloud.MilliCNY(*price, 1)
    }
    result.EstimateUntilShutdown()
    return result, nil
}

func (a *api) List(ctx context.Context, limit int) (cloud.Page, error) {
    result := cloud.Page{Instances: []cloud.Instance{}}
    if limit < 1 || limit > 1000 {
        return result, &cloud.APIError{Code: "BAD_REQUEST"}
    }
    items, complete, err := a.list(ctx, limit)
    result.Complete, result.Examined = complete, len(items)
    for _, item := range items {
        v, e := a.instance(item)
        if e != nil {
            return result, e
        }
        result.Instances = append(result.Instances, v)
    }
    if err == nil && a.product == "standard" {
        a.storagePrices(ctx, items, result.Instances)
        err = ctx.Err()
    }
    return result, err
}

func (a *api) listedInstance(ctx context.Context, ref cloud.Ref) (object, error) {
    if err := a.check(ref); err != nil {
        return nil, err
    }
    items, complete, err := a.list(ctx, 1000)
    if err != nil {
        return nil, err
    }
    for _, o := range items {
        if text(o, "uuid") == ref.ID {
            return o, nil
        }
    }
    code := "INSTANCE_NOT_FOUND"
    if !complete {
        code = "INCOMPLETE_LIST"
    }
    return nil, &cloud.APIError{Code: code}
}

func mapInstanceNotFound(err error) error {
    var api *cloud.APIError
    if errors.As(err, &api) && (api.HTTPStatus == http.StatusNotFound || api.Code == "INSTANCE_NOT_FOUND") {
        return &cloud.APIError{Code: "INSTANCE_NOT_FOUND", HTTPStatus: api.HTTPStatus, RawCode: api.RawCode, RawMessage: api.RawMessage}
    }
    return err
}

func (a *api) snapshot(ctx context.Context, ref cloud.Ref) (object, error) {
    if a.product == "standard" {
        return a.listedInstance(ctx, ref)
    }
    if err := a.check(ref); err != nil {
        return nil, err
    }
    raw, err := a.request(ctx, "GET", a.prefix+"/snapshot", map[string]string{"instance_uuid": ref.ID}, false)
    if err != nil {
        return nil, mapInstanceNotFound(err)
    }
    var o object
    if json.Unmarshal(raw, &o) != nil || o == nil {
        return nil, &cloud.APIError{Code: "INVALID_RESPONSE"}
    }
    o["uuid"], _ = json.Marshal(ref.ID)
    return o, nil
}

func (a *api) Get(ctx context.Context, ref cloud.Ref) (cloud.Instance, error) {
    o, err := a.snapshot(ctx, ref)
    if err != nil {
        return cloud.Instance{}, mapInstanceNotFound(err)
    }
    if a.product == "pro" && a.settings.Credential.Mode == "developer" {
        raw, err := a.request(ctx, "GET", a.prefix+"/status", map[string]string{"instance_uuid": ref.ID}, false)
        if err != nil {
            return cloud.Instance{}, mapInstanceNotFound(err)
        }
        o["status"] = raw
    }
    if a.product == "pro" && a.settings.Credential.Mode == "session" && text(o, "status") == "" {
        row, err := a.listedInstance(ctx, ref)
        if err != nil {
            return cloud.Instance{}, mapInstanceNotFound(err)
        }
        // The web snapshot can omit status but provide price and hardware.
        // Preserve its detail while taking status and missing fields from the list.
        for key, value := range row {
            if _, ok := o[key]; !ok || key == "status" {
                o[key] = value
            }
        }
    }
    return a.instance(o)
}

func (a *api) Connection(ctx context.Context, ref cloud.Ref) (cloud.Connection, error) {
    var o object
    var err error
    if a.settings.Credential.Mode == "session" {
        // Both web products return SSH credentials in list rows. Pro's
        // hardware/image snapshot deliberately contains no connection fields.
        o, err = a.listedInstance(ctx, ref)
    } else {
        o, err = a.snapshot(ctx, ref)
    }
    if err != nil {
        return cloud.Connection{}, err
    }
    // Some ordinary responses put connection values inside info.
    if raw := o["info"]; len(raw) > 0 {
        var info object
        if json.Unmarshal(raw, &info) == nil {
            for key, value := range info {
                if _, ok := o[key]; !ok {
                    o[key] = value
                }
            }
        }
    }
    c := cloud.Connection{Host: text(o, "proxy_host"), User: "root", Password: text(o, "root_password")}
    if port := integer(o, "ssh_port"); port != nil {
        c.Port = *port
    }
    if c.Host == "" || c.Port == 0 {
        // Parse only the platform's conventional host/port command, not arbitrary
        // SSH options supplied by a server response.
        fields := strings.Fields(text(o, "ssh_command"))
        if len(fields) == 4 && fields[0] == "ssh" && fields[1] == "-p" {
            c.Port, _ = strconv.Atoi(fields[2])
            user, host, ok := strings.Cut(fields[3], "@")
            if ok {
                c.User, c.Host = user, host
            }
        }
    }
    if !hostName.MatchString(c.Host) || !userName.MatchString(c.User) || c.Port < 1 || c.Port > 65535 || strings.ContainsAny(c.Password, "\x00\r\n") {
        return cloud.Connection{}, &cloud.APIError{Code: "INVALID_CONNECTION"}
    }
    return c, nil
}

var hostName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
var userName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

func (a *api) power(ctx context.Context, ref cloud.Ref, on, noGPU bool) error {
    if err := a.check(ref); err != nil {
        return err
    }
    body := map[string]string{"instance_uuid": ref.ID}
    op := "/power_off"
    if on {
        op = "/power_on"
        if noGPU {
            // AutoDL's Pro developer API only accepts payload:"gpu"; web
            // console session endpoints accept payload:"non_gpu".
            if a.settings.Credential.Mode == "developer" {
                return &cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"}
            }
            body["payload"] = "non_gpu"
        } else {
            body["payload"] = "gpu"
        }
    }
    _, err := a.request(ctx, "POST", a.prefix+op, body, true)
    return err
}

func (a *api) Start(ctx context.Context, ref cloud.Ref) error { return a.power(ctx, ref, true, false) }
func (a *api) StartWithOptions(ctx context.Context, ref cloud.Ref, opts cloud.StartOptions) error {
    return a.power(ctx, ref, true, opts.NoGPU)
}
func (a *api) Stop(ctx context.Context, ref cloud.Ref) error { return a.power(ctx, ref, false, false) }

// Release permanently deletes an AutoDL instance via the product's release endpoint.
func (a *api) Release(ctx context.Context, ref cloud.Ref) error {
    if err := a.check(ref); err != nil {
        return err
    }
    _, err := a.request(ctx, "POST", a.prefix+"/release", map[string]string{"instance_uuid": ref.ID}, true)
    return err
}

func created(a *api, raw json.RawMessage, err error) (cloud.Ref, error) {
    if err != nil {
        return cloud.Ref{}, err
    }
    var id string
    if json.Unmarshal(raw, &id) != nil {
        var o object
        _ = json.Unmarshal(raw, &o)
        id = text(o, "instance_uuid")
        if id == "" {
            id = text(o, "uuid")
        }
    }
    if !validID.MatchString(id) {
        return cloud.Ref{}, &cloud.APIError{Code: "INVALID_RESPONSE", Unconfirmed: true}
    }
    return a.ref(id), nil
}

func (p *Pro) Create(ctx context.Context, plan cloud.Plan, _ *cloud.Offer) (cloud.Ref, error) {
    image := plan.AutoDL
    if image.GPUSpecUUID == "" || !validID.MatchString(image.GPUSpecUUID) || image.Image == "" || !validID.MatchString(image.Image) || image.PrivateImageUUID != "" || image.GPUSpecID != 0 || image.CUDAFrom <= 0 || plan.Requirements.GPUCount < 1 || plan.Requirements.GPUCount > 4 || image.ExpandDataDiskGB != 0 || image.ExpandSystemDiskGB < 0 || image.ExpandSystemDiskGB > 500 {
        return cloud.Ref{}, &cloud.APIError{Code: "BAD_REQUEST"}
    }
    body := map[string]any{"req_gpu_amount": plan.Requirements.GPUCount, "expand_system_disk_by_gb": image.ExpandSystemDiskGB, "gpu_spec_uuid": image.GPUSpecUUID, "image_uuid": image.Image, "cuda_v_from": image.CUDAFrom}
    if len(plan.Requirements.Regions) > 0 {
        body["data_center_list"] = plan.Requirements.Regions
    }
    raw, err := p.request(ctx, "POST", p.prefix+"/create", body, true)
    return created(p.api, raw, err)
}

func (s *Standard) Create(ctx context.Context, plan cloud.Plan, offer *cloud.Offer) (cloud.Ref, error) {
    if !resolveDisk(&plan, offer) {
        return cloud.Ref{}, &cloud.APIError{Code: "DISK_SIZE_UNAVAILABLE", BeforeMutation: true}
    }
    if offer == nil || !validID.MatchString(offer.ID) || plan.Requirements.GPUCount < 1 || plan.Requirements.GPUCount > 64 || plan.AutoDL.ExpandDataDiskGB < 0 || int64(plan.AutoDL.ExpandDataDiskGB) > math.MaxInt64>>30 || (plan.AutoDL.Image == "") == (plan.AutoDL.PrivateImageUUID == "") || plan.AutoDL.Image != "" && !validID.MatchString(plan.AutoDL.Image) || plan.AutoDL.PrivateImageUUID != "" && !validID.MatchString(plan.AutoDL.PrivateImageUUID) || plan.AutoDL.ExpandSystemDiskGB != 0 {
        return cloud.Ref{}, &cloud.APIError{Code: "BAD_REQUEST"}
    }
    compute, storage, err := s.quote(ctx, plan, offer.ID)
    if err != nil {
        return cloud.Ref{}, creationReadFailure(err)
    }
    if err := cloud.CheckOfferPrice(offer.Model, compute, plan); err != nil {
        return cloud.Ref{}, err
    }
    if err := checkStorage(storage, plan.Requirements); err != nil {
        return cloud.Ref{}, err
    }
    // Current ordinary-console request shape, independently checked against
    // https://www.autodl.com/assets/index.9040cb9d.js (2026-10-21): base/private
    // image UUIDs, and data-disk bytes. Pro's developer API instead accepts GB.
    body := map[string]any{
        "instance_info": map[string]any{"charge_type": "payg", "expand_data_disk": int64(plan.AutoDL.ExpandDataDiskGB) << 30, "base_image_uuid": plan.AutoDL.Image, "machine_id": offer.ID, "req_gpu_amount": plan.Requirements.GPUCount, "private_image_uuid": plan.AutoDL.PrivateImageUUID, "instance_name": ""},
        "price_info":    map[string]any{"charge_type": "payg", "expand_data_disk": int64(plan.AutoDL.ExpandDataDiskGB) << 30, "machine_id": offer.ID, "num": plan.Requirements.GPUCount},
    }
    raw, err := s.request(ctx, "POST", "/api/v1/order/instance/create/payg", body, true)
    return created(s.api, raw, err)
}

func stripPriceRequirements(r cloud.Requirements) cloud.Requirements {
    eligible := r
    eligible.MaxComputeHourlyPrice = nil
    eligible.MaxStorageDailyPrice = nil
    if len(r.Pool) > 0 {
        stripped := make([]cloud.PoolTier, len(r.Pool))
        for i, tier := range r.Pool {
            stripped[i] = cloud.PoolTier{GPUModel: tier.GPUModel}
        }
        eligible.Pool = stripped
    }
    return eligible
}

type standardCandidate struct {
    index     int
    tier      int
    paygHint  int64
    hasHint   bool
    pinned    bool
    withinCap bool
}

// Search normalizes only fields whose units the adapter knows. Unrecognized
// hardware fields remain unknown rather than guessing a model's specifications.
func (s *Standard) Search(ctx context.Context, plan cloud.Plan, limit, offset int) (cloud.InventoryPage, error) {
    result := cloud.InventoryPage{Offers: []cloud.Offer{}, ObservedAt: time.Now().UTC(), ScanOffset: offset}
    if limit < 1 || limit > 1000 || offset < 0 || offset > 1000000 {
        return result, &cloud.APIError{Code: "BAD_REQUEST"}
    }
    models := plan.QueryGPUModels()
    if models == nil {
        models = []string{}
    }
    regions := plan.Requirements.Regions
    if len(regions) == 0 {
        var err error
        regions, err = s.defaultRegions(ctx)
        if err != nil {
            return result, err
        }
    }
    eligibleReq := stripPriceRequirements(plan.Requirements)
    candidates := []standardCandidate{}
    size := min(100, limit)
    skip := offset % size
    finished := false
    for page := offset/size + 1; result.Examined < limit; page++ {
        body := map[string]any{"charge_type": "payg", "default_order": true, "gpu_idle_num": plan.Requirements.GPUCount, "gpu_type_name": models, "region_sign_list": regions, "page_index": page, "page_size": size}
        if plan.Clone != nil {
            body["cpu_arch"] = []string{plan.Clone.Architecture}
            body["chip_corp"] = []string{plan.Clone.Vendor}
        }
        raw, err := s.request(ctx, "POST", "/api/v1/user/machine/list", body, false)
        if err != nil {
            return result, err
        }
        var data listResponse
        if json.Unmarshal(raw, &data) != nil || data.List == nil || len(data.List) > size {
            return result, &cloud.APIError{Code: "INVALID_RESPONSE"}
        }
        rows := data.List[min(skip, len(data.List)):]
        take := min(len(rows), limit-result.Examined)
        result.Examined += take
        for _, o := range rows[:take] {
            id := text(o, "machine_id")
            if !validID.MatchString(id) {
                return result, &cloud.APIError{Code: "INVALID_RESPONSE"}
            }
            offer := cloud.Offer{ID: id, Model: text(o, "gpu_name"), Vendor: text(o, "chip_corp"), GPUCount: plan.Requirements.GPUCount, Region: text(o, "region_sign"), Source: "autodl:standard:machine/list", ObservedAt: result.ObservedAt}
            // Explicit filters are checked by cloud.Match. Enforce the implicit
            // public scope here even if the server returns an unrelated row.
            if len(plan.Requirements.Regions) == 0 && !slices.Contains(regions, offer.Region) {
                continue
            }
            offer.Architecture, offer.Driver, offer.HighestCUDA = text(o, "cpu_arch"), text(o, "driver_version"), text(o, "highest_cuda_version")
            if image := plan.AutoDL.Compatibility; image != nil {
                compatible := (image.Vendor == "" || strings.EqualFold(image.Vendor, offer.Vendor)) && (image.Architecture == "" || image.Architecture == offer.Architecture) && (image.CUDA == "" || cudaCompatible(offer.HighestCUDA, image.CUDA))
                offer.ImageAvailable = &compatible
            }
            if source := plan.Clone; source != nil {
                compatible := strings.EqualFold(offer.Vendor, source.Vendor) && text(o, "cpu_arch") == source.Architecture && cudaCompatible(text(o, "highest_cuda_version"), source.CUDA)
                offer.ImageAvailable = &compatible
            }
            if idle := integer(o, "gpu_idle_num"); idle != nil {
                available := *idle >= offer.GPUCount
                offer.Available = &available
            }
            if online := integer(o, "on_line"); online != nil && *online >= 3 && *online <= 6 {
                no := false
                offer.Available = &no
            }
            maxInstances, bound := integer(o, "max_instance_num"), integer(o, "binding_instance_num")
            if maxInstances != nil && bound != nil && *maxInstances <= *bound {
                no := false
                offer.Available = &no
            }
            // The public rental form displays gpu_memory and mem_per_gpu in
            // bytes, and cpu_per_gpu per card. Never confuse host totals with
            // this request's allocation. Missing fields remain unknown.
            offer.GPUMemoryGiB = allocated(o, "gpu_memory", 1, 1<<30)
            offer.CPUs = allocated(o, "cpu_per_gpu", offer.GPUCount, 1)
            offer.MemoryGiB = allocated(o, "mem_per_gpu", offer.GPUCount, 1<<30)
            offer.DiskGiB = allocated(o, "max_instance_disk_size", 1, 1<<30)
            candidate := plan
            if plan.DataDiskGB > 0 {
                offer.FreeDataDiskGB = diskGB(o, "max_instance_disk_size")
                if !resolveDisk(&candidate, &offer) {
                    offer.Available = new(false)
                }
            }
            if extra := candidate.AutoDL.ExpandDataDiskGB; extra > 0 {
                capacity := allocated(o, "max_data_disk_expand_size", 1, 1<<30)
                if capacity == nil || *capacity < extra {
                    offer.Available = new(false)
                } else if offer.DiskGiB != nil {
                    *offer.DiskGiB += extra
                }
            }
            idx := len(result.Offers)
            result.Offers = append(result.Offers, offer)
            if len(cloud.Match(offer, eligibleReq)) == 0 {
                c := standardCandidate{
                    index:     idx,
                    tier:      cloud.PoolModelTier(offer.Model, plan.Requirements),
                    pinned:    plan.OfferID != "" && offer.ID == plan.OfferID,
                    withinCap: true, // Deprioritize only known above-cap hints.
                }
                if hint := integer64(o, "payg_price"); hint != nil && *hint > 0 {
                    c.paygHint = *hint
                    c.hasHint = true
                }
                if !c.pinned && c.hasHint {
                    if hintPrice, err := cloud.MilliCNY(c.paygHint, offer.GPUCount); err == nil {
                        // List prices omit member/student discounts. Allow up to
                        // 15% off for shortlisting, preserving sub-milli precision.
                        scaled := c.paygHint * int64(offer.GPUCount) * discountedHintPercentage
                        discounted := cloud.Money{Amount: fmt.Sprintf("%d.%05d", scaled/100000, scaled%100000), Currency: hintPrice.Currency}
                        if len(plan.Requirements.Pool) > 0 {
                            hintOffer := offer
                            hintOffer.ComputeHourlyPrice = hintPrice
                            hintTier := cloud.PoolTierIndex(hintOffer, plan.Requirements)
                            hintOffer.ComputeHourlyPrice = &discounted
                            c.tier = cloud.PoolTierIndex(hintOffer, plan.Requirements)
                            if c.tier < 0 {
                                continue
                            }
                            c.withinCap = hintTier == c.tier
                        } else if cap := plan.Requirements.MaxComputeHourlyPrice; cap != nil {
                            if hintPrice.Currency != cap.Currency || cloud.Less(*cap, discounted) {
                                continue
                            }
                            c.withinCap = !cloud.Less(*cap, *hintPrice)
                        }
                    }
                }
                candidates = append(candidates, c)
            }
        }
        if take < len(rows) {
            result.HasMore, result.NextOffset = true, offset+result.Examined
            finished = true
            break
        }
        if len(data.List) < size || data.Total != nil && *data.Total <= offset+result.Examined || data.MaxPage != nil && page >= *data.MaxPage {
            result.Complete = offset == 0
            finished = true
            break
        }
        skip = 0
    }
    if !finished {
        result.HasMore, result.NextOffset = true, offset+result.Examined
    }
    sort.SliceStable(candidates, func(i, j int) bool {
        a, b := candidates[i], candidates[j]
        if a.pinned != b.pinned {
            return a.pinned
        }
        // A plausible discount in a preferred tier outranks a list-price
        // fit in a fallback tier. Within a tier, try list-price fits first.
        if a.tier != b.tier {
            return a.tier < b.tier
        }
        if a.withinCap != b.withinCap {
            return a.withinCap
        }
        if a.hasHint != b.hasHint {
            return a.hasHint
        }
        if a.hasHint && a.paygHint != b.paygHint {
            return a.paygHint < b.paygHint
        }
        return a.index < b.index
    })
    var err error
    result.Offers, err = s.quoteCandidates(ctx, plan, result.Offers, candidates)
    return result, err
}

// Explicit searches fill their quote budget. Default foreground polling takes
// the first batch that can match, spending its remaining budget only on a miss.
func (s *Standard) quoteCandidates(ctx context.Context, plan cloud.Plan, offers []cloud.Offer, candidates []standardCandidate) ([]cloud.Offer, error) {
    if len(candidates) == 0 {
        return offers, nil
    }
    budget := plan.QuoteLimit
    if budget <= 0 {
        budget = defaultQuoteBudget
    }
    candidates = candidates[:min(budget, len(candidates))]
    quoteCtx, cancel := context.WithCancelCause(ctx)
    defer cancel(nil)
    type quoteResult struct {
        compute, storage *cloud.Money
        err              error
    }
    skipped := make([]bool, len(offers))
    quotedAny := false
    var rejection, noStock error
    var transientErr *cloud.APIError
    for start := 0; start < len(candidates); start += maxParallelQuotes {
        if err := context.Cause(quoteCtx); err != nil {
            return offers, err
        }
        batch := candidates[start:min(len(candidates), start+maxParallelQuotes)]
        var quoted [maxParallelQuotes]quoteResult
        var wg sync.WaitGroup
        for i, cand := range batch {
            wg.Go(func() {
                if quoteCtx.Err() != nil {
                    return
                }
                candidate := plan
                if !resolveDisk(&candidate, &offers[cand.index]) {
                    quoted[i].err = &cloud.APIError{Code: "DISK_SIZE_UNAVAILABLE"}
                    return
                }
                compute, storage, err := s.quote(quoteCtx, candidate, offers[cand.index].ID)
                quoted[i] = quoteResult{compute, storage, err}
                if quoteAuthFailure(err) {
                    cancel(err)
                }
            })
        }
        wg.Wait()
        if err := context.Cause(quoteCtx); err != nil {
            return offers, err
        }
        matched := false
        for i, cand := range batch {
            q := quoted[i]
            if q.err != nil {
                if cand.pinned {
                    return nil, q.err
                }
                skipped[cand.index] = true
                api, _ := errors.AsType[*cloud.APIError](q.err)
                switch {
                case api != nil && api.Transient:
                    if transientErr == nil || api.RetryAfter > transientErr.RetryAfter {
                        transientErr = api
                    }
                case api != nil && api.NoStock:
                    noStock = cmp.Or(noStock, q.err)
                default:
                    rejection = cmp.Or(rejection, q.err)
                }
                continue
            }
            quotedAny = true
            offer := &offers[cand.index]
            offer.ComputeHourlyPrice, offer.StorageDailyPrice = q.compute, q.storage
            matched = matched || len(cloud.Match(*offer, plan.Requirements)) == 0
        }
        if plan.QuoteLimit <= 0 && (matched || plan.OfferID != "") {
            break
        }
    }
    // A failed price lookup is not evidence of an empty market. Prefer a
    // business rejection in candidate order, then the longest retry delay.
    if !quotedAny {
        if rejection != nil {
            return nil, rejection
        }
        if transientErr != nil {
            return nil, transientErr
        }
        return nil, noStock
    }
    // A failed quote cannot be a match even when no price ceiling is set.
    kept := offers[:0]
    for i, offer := range offers {
        if !skipped[i] {
            kept = append(kept, offer)
        }
    }
    return kept, nil
}

func quoteAuthFailure(err error) bool {
    var api *cloud.APIError
    if !errors.As(err, &api) {
        return false
    }
    switch api.Code {
    case "AUTH_REQUIRED", "AUTH_FAILED", "AUTH_INVALID_CREDENTIALS", "AUTH_CHALLENGE_REQUIRED", "IDENTITY_MISMATCH", "PermissionDenied":
        return true
    }
    return false
}

func allocated(o object, key string, count, divisor int) *int {
    raw := integer64(o, key)
    if raw == nil || count <= 0 || divisor <= 0 || *raw > math.MaxInt64/int64(count) {
        return nil
    }
    scaled := (*raw * int64(count)) / int64(divisor)
    if scaled > math.MaxInt {
        return nil
    }
    n := int(scaled)
    return &n
}

var _ cloud.Provider = (*Standard)(nil)
var _ cloud.Provider = (*Pro)(nil)
var _ cloud.Inventory = (*Standard)(nil)
var _ cloud.OptionStarter = (*Standard)(nil)
var _ cloud.OptionStarter = (*WebPro)(nil)
var _ cloud.OptionStarter = (*Pro)(nil)
var _ cloud.Releaser = (*Standard)(nil)
var _ cloud.Releaser = (*WebPro)(nil)
var _ cloud.Releaser = (*Pro)(nil)
