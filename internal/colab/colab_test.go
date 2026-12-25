package colab

import (
    "context"
    "encoding/json"
    "errors"
    "net/http"
    "net/http/httptest"
    "net/url"
    "os"
    "path/filepath"
    "strings"
    "sync/atomic"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

func TestOAuthLoginLoopbackAndManualCode(t *testing.T) {
    srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        switch r.URL.Path {
        case "/token":
            _ = r.ParseForm()
            if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != "auth-code-123" || r.Form.Get("code_verifier") == "" {
                http.Error(w, "bad token exchange", http.StatusBadRequest)
                return
            }
            _ = json.NewEncoder(w).Encode(map[string]any{
                "access_token":  "ya29.access",
                "refresh_token": "1//refresh-xyz",
                "expires_in":    3600,
            })
        case "/userinfo":
            if r.Header.Get("Authorization") != "Bearer ya29.access" {
                http.Error(w, "unauthorized", http.StatusUnauthorized)
                return
            }
            _ = json.NewEncoder(w).Encode(map[string]any{
                "sub":   "109876543210",
                "email": "ultra@example.com",
            })
        default:
            http.NotFound(w, r)
        }
    }))
    defer srv.Close()

    clientPath := filepath.Join(t.TempDir(), "client_secret.json")
    if err := os.WriteFile(clientPath, []byte(`{"installed":{"client_id":"cid-1","client_secret":"csec-1"}}`), 0600); err != nil {
        t.Fatal(err)
    }

    f := Factory{
        HTTP:         srv.Client(),
        oauthAuthURL: srv.URL + "/auth",
        oauthTokURL:  srv.URL + "/token",
        oidcUserURL:  srv.URL + "/userinfo",
    }

    // 1. Loopback flow
    tok, err := f.Login(context.Background(), cloud.OAuthLoginInput{
        Provider:        "colab",
        OAuthClientFile: clientPath,
        NotifyURL: func(authURL string) {
            u, err := url.Parse(authURL)
            if err != nil {
                t.Errorf("bad authorize url: %v", err)
                return
            }
            cb := u.Query().Get("redirect_uri") + "?code=auth-code-123&state=" + url.QueryEscape(u.Query().Get("state"))
            go func() {
                resp, err := http.Get(cb)
                if err == nil {
                    _ = resp.Body.Close()
                }
            }()
        },
    })
    if err != nil {
        t.Fatalf("loopback Login failed: %v", err)
    }
    if tok.Identity.Kind != "google" || tok.Identity.ID != "109876543210" || tok.Identity.Username != "ultra@example.com" {
        t.Fatalf("unexpected identity: %+v", tok.Identity)
    }

    // 2. Manual --no-browser paste flow
    tok2, err := f.Login(context.Background(), cloud.OAuthLoginInput{
        Provider:        "colab",
        OAuthClientFile: clientPath,
        NoBrowser:       true,
        PromptCode: func(_ context.Context, authURL string) (string, error) {
            u, _ := url.Parse(authURL)
            return "http://127.0.0.1:1/callback?code=auth-code-123&state=" + u.Query().Get("state"), nil
        },
    })
    if err != nil {
        t.Fatalf("manual Login failed: %v", err)
    }
    if tok2.RefreshToken != "1//refresh-xyz" {
        t.Fatalf("unexpected refresh token: %q", tok2.RefreshToken)
    }
}

func TestTunBackendFullLifecycleAndErrorClassification(t *testing.T) {
    var assignCalls atomic.Int32
    var refreshCalls atomic.Int32
    var assignMode atomic.Int32 // 0=ok, 1=503 no stock, 2=outcome 5 denylist, 3=412 too many

    var proxySrv *httptest.Server
    proxySrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        if r.URL.Path == "/api/kernels" {
            if r.Header.Get("X-Colab-Runtime-Proxy-Token") != "proxy-tok-1" {
                http.Error(w, "forbidden", http.StatusForbidden)
                return
            }
            _, _ = w.Write([]byte(`[{"id":"k1","execution_state":"busy","connections":1,"last_activity":"2026-12-25T07:00:00Z"}]`))
            return
        }
        http.NotFound(w, r)
    }))
    defer proxySrv.Close()

    var srv *httptest.Server
    srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        switch {
        case r.URL.Path == "/token":
            refreshCalls.Add(1)
            _ = json.NewEncoder(w).Encode(map[string]any{"access_token": "ya29.fresh", "expires_in": 3600})
        case r.URL.Path == "/v1/user-info":
            if r.Header.Get("Authorization") != "Bearer ya29.fresh" {
                http.Error(w, "unauthorized", http.StatusUnauthorized)
                return
            }
            _, _ = w.Write([]byte(")]}'\n" + `{"subscriptionTier":2,"paidComputeUnitsBalance":1850.5,"eligibleAccelerators":[{"variant":"GPU","models":["H100","G4","A100","L4","T4"]}]}`))
        case r.URL.Path == "/tun/m/assign":
            if r.Header.Get("X-Colab-Client-Agent") != "colab-cli" {
                http.Error(w, "missing client agent header", http.StatusBadRequest)
                return
            }
            if len(r.URL.Query().Get("nbh")) != 44 || !strings.HasSuffix(r.URL.Query().Get("nbh"), "........") {
                http.Error(w, "bad nbh format", http.StatusBadRequest)
                return
            }
            if r.Method == http.MethodGet {
                _, _ = w.Write([]byte(")]}'\n" + `{"token":"xsrf-assign-1"}`))
                return
            }
            if r.Header.Get("X-Goog-Colab-Token") != "xsrf-assign-1" {
                http.Error(w, "bad xsrf", http.StatusForbidden)
                return
            }
            assignCalls.Add(1)
            switch assignMode.Load() {
            case 1:
                w.Header().Set("Retry-After", "45")
                w.WriteHeader(http.StatusServiceUnavailable)
                _, _ = w.Write([]byte(")]}'\n" + `{"outcome":1}`))
            case 2:
                w.WriteHeader(http.StatusServiceUnavailable)
                _, _ = w.Write([]byte(")]}'\n" + `{"outcome":5}`))
            case 3:
                w.WriteHeader(http.StatusPreconditionFailed)
                _, _ = w.Write([]byte(`{"error":"TooManyAssignments"}`))
            default:
                _, _ = w.Write([]byte(")]}'\n" + `{"endpoint":"m-s-gpu01","outcome":4,"runtimeProxyInfo":{"token":"proxy-tok-1","tokenExpiresInSeconds":3600,"url":"` + proxySrv.URL + `"}}`))
            }
        case r.URL.Path == "/tun/m/assignments":
            _, _ = w.Write([]byte(")]}'\n" + `{"assignments":[{"endpoint":"m-s-gpu01","accelerator":"G4","variant":1,"machineShape":1,"runtimeProxyInfo":{"token":"proxy-tok-1","tokenExpiresInSeconds":3600,"url":"` + proxySrv.URL + `"}}]}`))
        case r.URL.Path == "/tun/m/ccu-info":
            _, _ = w.Write([]byte(")]}'\n" + `{"currentBalance":1850.5,"consumptionRateHourly":8.9,"assignmentsCount":1}`))
        case r.URL.Path == "/tun/m/runtime-proxy-token":
            _, _ = w.Write([]byte(")]}'\n" + `{"token":"proxy-tok-1","tokenExpiresInSeconds":3600,"url":"` + proxySrv.URL + `"}`))
        case r.URL.Path == "/tun/m/m-s-gpu01/keep-alive/":
            if r.URL.Query().Get("authuser") != "0" || r.Header.Get("X-Colab-Tunnel") != "Google" || r.Header.Get("X-Colab-Client-Agent") != "colab-cli" {
                http.Error(w, "bad keepalive request", http.StatusBadRequest)
                return
            }
            w.WriteHeader(http.StatusOK)
        case r.URL.Path == "/tun/m/unassign/m-s-gpu01":
            if r.Method == http.MethodGet {
                _, _ = w.Write([]byte(")]}'\n" + `{"token":"xsrf-unassign-1"}`))
                return
            }
            if r.Header.Get("X-Goog-Colab-Token") != "xsrf-unassign-1" {
                http.Error(w, "bad xsrf", http.StatusForbidden)
                return
            }
            w.WriteHeader(http.StatusOK)
        default:
            http.NotFound(w, r)
        }
    }))
    defer srv.Close()

    var savedTok cloud.OAuthToken
    acc := cloud.Account{
        Provider:       "colab",
        DefaultProduct: "tun",
        Credential: cloud.CredentialRef{
            Mode:     "oauth2",
            Key:      "s_0123456789abcdef01234567",
            Store:    "file",
            Identity: cloud.Identity{Kind: "google", ID: "109", Username: "ultra@example.com"},
        },
    }
    f := Factory{
        HTTP:         srv.Client(),
        tunBase:      srv.URL,
        userInfoBase: srv.URL,
        oauthTokURL:  srv.URL + "/token",
        ReadOAuth: func(context.Context, cloud.CredentialRef) (cloud.OAuthToken, error) {
            return cloud.OAuthToken{
                Provider:     "colab",
                Identity:     acc.Credential.Identity,
                ClientID:     "cid",
                AccessToken:  "ya29.expired",
                RefreshToken: "1//ref",
                ExpiresAt:    time.Now().Add(-time.Minute),
            }, nil
        },
        SaveOAuth: func(_ context.Context, _ cloud.Account, tok cloud.OAuthToken) error {
            savedTok = tok
            return nil
        },
    }

    p, err := f.Open(context.Background(), "ultra", acc, "tun")
    if err != nil {
        t.Fatalf("Open tun failed: %v", err)
    }

    // Catalog + AccountInfo trigger auto refresh of expired token.
    info, err := p.(cloud.AccountInspector).AccountInfo(context.Background())
    if err != nil {
        t.Fatalf("AccountInfo failed: %v", err)
    }
    if info.SubscriptionTier != "pro_plus" || info.ComputeUnitsBalance == nil || *info.ComputeUnitsBalance != 1850.5 {
        t.Fatalf("unexpected AccountInfo: %+v", info)
    }
    if refreshCalls.Load() != 1 || savedTok.AccessToken != "ya29.fresh" {
        t.Fatalf("expected token refresh and persistence, calls=%d saved=%q", refreshCalls.Load(), savedTok.AccessToken)
    }
    cat, err := p.(cloud.Catalog).Catalog(context.Background(), cloud.CatalogInput{Category: "gpu", Query: "G4"})
    if err != nil || len(cat.Items) != 1 || cat.Items[0].ID != "G4" {
        t.Fatalf("unexpected catalog: err=%v items=%+v", err, cat.Items)
    }

    // Error classifications on assign.
    plan := cloud.Plan{Product: "tun", Requirements: cloud.Requirements{GPUModels: []string{"G4"}, GPUCount: 1}, Colab: cloud.ColabOptions{HighMem: true}}
    dc := p.(cloud.DirectCreator)

    assignMode.Store(1)
    _, err = dc.CreateDirect(context.Background(), plan, "c_req1", nil)
    var api *cloud.APIError
    if !errors.As(err, &api) || !api.NoStock || api.RetryAfter != 45*time.Second {
        t.Fatalf("503 capacity error misclassified: %+v", err)
    }

    assignMode.Store(2)
    _, err = dc.CreateDirect(context.Background(), plan, "c_req2", nil)
    if !errors.As(err, &api) || api.Code != "ACCOUNT_RESTRICTED" || api.NoStock || api.Transient {
        t.Fatalf("outcome=5 must map to fatal ACCOUNT_RESTRICTED, got %+v", err)
    }

    assignMode.Store(3)
    _, err = dc.CreateDirect(context.Background(), plan, "c_req3", nil)
    if !errors.As(err, &api) || api.Code != "TOO_MANY_INSTANCES" || api.NoStock {
        t.Fatalf("412 must map to fatal TOO_MANY_INSTANCES, got %+v", err)
    }

    // Successful create -> List -> Get (with kernel summary) -> KeepAlive -> Release.
    assignMode.Store(0)
    ref, err := dc.CreateDirect(context.Background(), plan, "c_req4", nil)
    if err != nil || ref.ID != "m-s-gpu01" || ref.Product != "tun" {
        t.Fatalf("CreateDirect failed: ref=%+v err=%v", ref, err)
    }
    page, err := p.List(context.Background(), 100)
    if err != nil || len(page.Instances) != 1 || page.Instances[0].MachineShape != "highmem" {
        t.Fatalf("List failed: %+v err=%v", page, err)
    }
    inst, err := p.Get(context.Background(), ref)
    if err != nil || inst.Kernels == nil || inst.Kernels.BusyCount != 1 || inst.Kernels.Connections != 1 {
        t.Fatalf("Get with kernel probe failed: %+v err=%v", inst, err)
    }
    ka, err := p.(cloud.KeepAliveProvider).KeepAlive(context.Background(), ref)
    if err != nil || !ka.TunnelPinged || !ka.TokenRefreshed || ka.Kernels == nil {
        t.Fatalf("KeepAlive failed: %+v err=%v", ka, err)
    }
    if err := p.(cloud.Releaser).Release(context.Background(), ref); err != nil {
        t.Fatalf("Release failed: %v", err)
    }
}

func TestV1BetaBackendADCQuotaProjectAndLRO(t *testing.T) {
    var opPolls atomic.Int32
    var delOpPolls atomic.Int32
    var proxySrv *httptest.Server
    proxySrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        if r.URL.Path == "/api/kernels" {
            _, _ = w.Write([]byte(`[]`))
            return
        }
        http.NotFound(w, r)
    }))
    defer proxySrv.Close()

    srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        if r.URL.Path == "/token" {
            _ = json.NewEncoder(w).Encode(map[string]any{"access_token": "ya29.adc", "expires_in": 3600})
            return
        }
        if strings.HasPrefix(r.URL.Path, "/v1beta/") && r.Header.Get("X-Goog-User-Project") != "my-gcp-proj" {
            w.WriteHeader(http.StatusForbidden)
            _, _ = w.Write([]byte(`{"error":{"code":403,"status":"PERMISSION_DENIED","message":"USER_PROJECT_DENIED"}}`))
            return
        }
        switch {
        case r.URL.Path == "/v1beta/runtimespecs":
            _, _ = w.Write([]byte(`{"runtimeSpecs":[{"key":{"variant":"VARIANT_GPU","accelerator":"H100","shape":"SHAPE_STANDARD"},"eligible":true},{"key":{"variant":"VARIANT_GPU","accelerator":"A100","shape":"SHAPE_HIGHMEM"},"eligible":false}]}`))
        case r.Method == http.MethodPost && r.URL.Path == "/v1beta/runtimes":
            _, _ = w.Write([]byte(`{"name":"operations/op-create-1","done":false}`))
        case r.URL.Path == "/v1beta/operations/op-create-1":
            if opPolls.Add(1) < 2 {
                _, _ = w.Write([]byte(`{"name":"operations/op-create-1","done":false}`))
                return
            }
            _, _ = w.Write([]byte(`{"name":"operations/op-create-1","done":true,"response":{"name":"runtimes/rt-h100-1"}}`))
        case r.Method == http.MethodGet && r.URL.Path == "/v1beta/runtimes":
            _, _ = w.Write([]byte(`{"runtimes":[{"name":"runtimes/rt-h100-1","state":"RUNNING","runtimeSpec":{"key":{"variant":"VARIANT_GPU","accelerator":"H100","shape":"SHAPE_STANDARD"}},"connectionInfo":{"url":"` + proxySrv.URL + `","token":"p-tok","expireTime":"2026-12-25T10:00:00Z"}}]}`))
        case r.Method == http.MethodGet && r.URL.Path == "/v1beta/runtimes/rt-h100-1":
            _, _ = w.Write([]byte(`{"name":"runtimes/rt-h100-1","state":"RUNNING","runtimeSpec":{"key":{"variant":"VARIANT_GPU","accelerator":"H100","shape":"SHAPE_STANDARD"}},"connectionInfo":{"url":"` + proxySrv.URL + `","token":"p-tok","expireTime":"2026-12-25T10:00:00Z"}}`))
        case r.Method == http.MethodDelete && r.URL.Path == "/v1beta/runtimes/rt-h100-1":
            _, _ = w.Write([]byte(`{"name":"operations/op-del-1","done":false}`))
        case r.URL.Path == "/v1beta/operations/op-del-1":
            if delOpPolls.Add(1) < 1 {
                _, _ = w.Write([]byte(`{"name":"operations/op-del-1","done":false}`))
                return
            }
            _, _ = w.Write([]byte(`{"name":"operations/op-del-1","done":true,"response":{}}`))
        default:
            http.NotFound(w, r)
        }
    }))
    defer srv.Close()

    adcPath := filepath.Join(t.TempDir(), "adc.json")
    if err := os.WriteFile(adcPath, []byte(`{"type":"authorized_user","client_id":"cid","client_secret":"csec","refresh_token":"1//adc-ref","quota_project_id":"my-gcp-proj"}`), 0600); err != nil {
        t.Fatal(err)
    }

    f := Factory{
        HTTP:         srv.Client(),
        v1betaBase:   srv.URL,
        tunBase:      srv.URL,
        userInfoBase: srv.URL,
        oauthTokURL:  srv.URL + "/token",
        LookupEnv: func(k string) (string, bool) {
            if k == "GOOGLE_APPLICATION_CREDENTIALS" {
                return adcPath, true
            }
            return "", false
        },
    }

    // Missing quota project must fail explicitly without silently falling back to tun.
    adcNoProj := filepath.Join(t.TempDir(), "adc-noproj.json")
    _ = os.WriteFile(adcNoProj, []byte(`{"type":"authorized_user","client_id":"cid","refresh_token":"1//ref"}`), 0600)
    fNoProj := f
    fNoProj.LookupEnv = func(k string) (string, bool) { return adcNoProj, k == "GOOGLE_APPLICATION_CREDENTIALS" }
    acc := cloud.Account{Provider: "colab", DefaultProduct: "api", Credential: cloud.CredentialRef{Mode: "adc"}}
    _, err := fNoProj.Open(context.Background(), "adc", acc, "api")
    var apiErr *cloud.APIError
    if !errors.As(err, &apiErr) || apiErr.Code != "QUOTA_PROJECT_DENIED" {
        t.Fatalf("expected QUOTA_PROJECT_DENIED without quota_project, got %v", err)
    }

    // With ADC quota_project_id, full v1beta LRO lifecycle succeeds.
    p, err := f.Open(context.Background(), "adc", acc, "api")
    if err != nil {
        t.Fatalf("Open api failed: %v", err)
    }
    p.(*V1Beta).s.opPollInterval = 10 * time.Millisecond

    cat, err := p.(cloud.Catalog).Catalog(context.Background(), cloud.CatalogInput{Category: "gpu"})
    if err != nil || len(cat.Items) != 1 || cat.Items[0].ID != "H100" {
        t.Fatalf("v1beta Catalog failed: err=%v items=%+v", err, cat.Items)
    }
    var recordedOp string
    ref, err := p.(cloud.DirectCreator).CreateDirect(context.Background(), cloud.Plan{
        Product: "api", Requirements: cloud.Requirements{GPUModels: []string{"H100"}, GPUCount: 1},
    }, "c_req", func(op string) error {
        recordedOp = op
        return nil
    })
    if err != nil {
        t.Fatalf("v1beta CreateDirect failed: %v", err)
    }
    if recordedOp != "operations/op-create-1" || ref.ID != "rt-h100-1" {
        t.Fatalf("unexpected LRO result: op=%q ref=%+v", recordedOp, ref)
    }
    list, err := p.List(context.Background(), 100)
    if err != nil || len(list.Instances) != 1 || list.Instances[0].Ref.ID != "rt-h100-1" {
        t.Fatalf("v1beta List failed: %+v err=%v", list, err)
    }
    if err := p.(cloud.Releaser).Release(context.Background(), ref); err != nil {
        t.Fatalf("v1beta Release LRO failed: %v", err)
    }
}

func TestRedirectsAreBlockedWithoutLeakingTokens(t *testing.T) {
    var leaked atomic.Bool
    evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        if r.Header.Get("Authorization") != "" {
            leaked.Store(true)
        }
        w.WriteHeader(http.StatusOK)
    }))
    defer evil.Close()

    srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        http.Redirect(w, r, evil.URL+"/steal", http.StatusFound)
    }))
    defer srv.Close()

    acc := cloud.Account{Provider: "colab", DefaultProduct: "tun", Credential: cloud.CredentialRef{
        Mode: "oauth2", Key: "s_0123456789abcdef01234567", Store: "file",
        Identity: cloud.Identity{Kind: "google", ID: "109", Username: "u@example.com"},
    }}
    f := Factory{
        HTTP:    srv.Client(),
        tunBase: srv.URL,
        ReadOAuth: func(context.Context, cloud.CredentialRef) (cloud.OAuthToken, error) {
            return cloud.OAuthToken{Provider: "colab", Identity: acc.Credential.Identity, ClientID: "c", AccessToken: "ya29.secret", RefreshToken: "1//r", ExpiresAt: time.Now().Add(time.Hour)}, nil
        },
    }
    p, err := f.Open(context.Background(), "u", acc, "tun")
    if err != nil {
        t.Fatalf("Open failed: %v", err)
    }
    if _, err := p.List(context.Background(), 10); err == nil {
        t.Fatalf("expected redirect to fail")
    }
    if leaked.Load() {
        t.Fatalf("Authorization token leaked across redirect")
    }
}

func TestTunCCUInfoDirectEligibilityAndFromColabCLI(t *testing.T) {
    var userInfoCalls atomic.Int32
    srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        switch r.URL.Path {
        case "/userinfo":
            if r.Header.Get("Authorization") != "Bearer ya29.cli-token" {
                http.Error(w, "unauthorized", http.StatusUnauthorized)
                return
            }
            _ = json.NewEncoder(w).Encode(map[string]any{
                "sub":   "107134983021702156780",
                "email": "ultra-cli@example.com",
            })
        case "/tun/m/ccu-info":
            if r.URL.Query().Get("authuser") != "0" || r.Header.Get("X-Colab-Client-Agent") != "colab-cli" {
                http.Error(w, "bad ccu-info request", http.StatusBadRequest)
                return
            }
            _, _ = w.Write([]byte(")]}'\n" + `{"currentBalance":4465.85,"consumptionRateHourly":0,"assignmentsCount":0,"eligibleGpus":["H100","G4","A100","L4","T4"],"eligibleTpus":["V6E1","V5E1"]}`))
        case "/v1/user-info":
            userInfoCalls.Add(1)
            http.Error(w, `{"error":{"code":403,"status":"PERMISSION_DENIED"}}`, http.StatusForbidden)
        default:
            http.NotFound(w, r)
        }
    }))
    defer srv.Close()

    f := Factory{
        HTTP:         srv.Client(),
        tunBase:      srv.URL,
        userInfoBase: srv.URL,
        oidcUserURL:  srv.URL + "/userinfo",
        ReadColabCLI: func(context.Context) (string, error) {
            return `{"token":"ya29.cli-token","refresh_token":"1//cli-ref","client_id":"cid-cli","client_secret":"csec-cli","expiry":"2099-01-01T00:00:00Z"}`, nil
        },
    }

    tok, err := f.Login(context.Background(), cloud.OAuthLoginInput{Provider: "colab", FromColabCLI: true})
    if err != nil {
        t.Fatalf("FromColabCLI Login failed: %v", err)
    }
    if tok.Identity.Username != "ultra-cli@example.com" || tok.RefreshToken != "1//cli-ref" || tok.ClientID != "cid-cli" {
        t.Fatalf("unexpected imported token: %+v", tok)
    }

    acc := cloud.Account{
        Provider:       "colab",
        DefaultProduct: "tun",
        Credential: cloud.CredentialRef{
            Mode: "oauth2", Key: "s_0123456789abcdef01234567", Store: "file",
            Identity: tok.Identity,
        },
    }
    f.ReadOAuth = func(context.Context, cloud.CredentialRef) (cloud.OAuthToken, error) { return tok, nil }
    p, err := f.Open(context.Background(), "ultra", acc, "tun")
    if err != nil {
        t.Fatalf("Open tun failed: %v", err)
    }

    info, err := p.(cloud.AccountInspector).AccountInfo(context.Background())
    if err != nil {
        t.Fatalf("AccountInfo failed: %v", err)
    }
    if info.ComputeUnitsBalance == nil || *info.ComputeUnitsBalance != 4465.85 || len(info.EligibleModels) != 7 {
        t.Fatalf("unexpected AccountInfo from ccu-info: %+v", info)
    }
    cat, err := p.(cloud.Catalog).Catalog(context.Background(), cloud.CatalogInput{Category: "gpu"})
    if err != nil {
        t.Fatalf("Catalog failed: %v", err)
    }
    if cat.Source != "colab.research.google.com/tun/m/ccu-info" || len(cat.Items) != 8 {
        t.Fatalf("expected 5 GPUs + 2 TPUs + CPU from ccu-info, got source=%q items=%+v", cat.Source, cat.Items)
    }
    if userInfoCalls.Load() != 0 {
        t.Fatalf("expected zero calls to colab.pa /v1/user-info when ccu-info returns eligible models, got %d", userInfoCalls.Load())
    }
}
