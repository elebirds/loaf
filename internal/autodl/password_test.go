package autodl

import (
    "context"
    "crypto/sha1"
    "encoding/hex"
    "encoding/json"
    "errors"
    "fmt"
    "net/http"
    "strings"
    "sync/atomic"
    "testing"

    "github.com/elebirds/loaf/internal/cloud"
)

func passwordFactory(handle func(*http.Request) *http.Response) Factory {
    return Factory{HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) { return handle(r), nil })}}
}
func TestPasswordLoginMainAndSubaccountTicketExchange(t *testing.T) {
    for _, kind := range []string{"main", "sub"} {
        t.Run(kind, func(t *testing.T) {
            username, prefix, userField, wantID := "13800000000", "/api/v1", "username", "user-fixture"
            if kind == "sub" {
                username, prefix, userField, wantID = "student@master", "/api/v1/sub_user", "sub_name", "123"
            }
            calls := []string{}
            password := []byte("password with 空格 !")
            sum := sha1.Sum(password)
            digest := hex.EncodeToString(sum[:])
            f := passwordFactory(func(r *http.Request) *http.Response {
                if r.URL.Host != "www.autodl.com" {
                    t.Fatal(r.URL)
                }
                calls = append(calls, r.Method+" "+r.URL.Path)
                var body object
                if r.Method == "POST" && json.NewDecoder(r.Body).Decode(&body) != nil {
                    t.Fatal("body")
                }
                switch r.URL.Path {
                case "/api/v1/login_failed/count":
                    if text(body, "phone") != username || text(body, "device_fingerprint") != "device-fixture" {
                        t.Fatal("preflight")
                    }
                    return response(200, `{"code":"Success","data":{"sms_2fa":false,"pv":0}}`)
                case prefix + "/login", prefix + "/new_login":
                    field := "phone"
                    if kind == "sub" {
                        field = "sub_name"
                    }
                    if text(body, field) != username || text(body, "password") != digest || r.Header.Get("Authorization") != "" {
                        t.Fatal("login request")
                    }
                    principal := map[string]any{"uuid": "user-fixture", userField: username}
                    if kind == "sub" {
                        principal["uuid"], principal["id"] = "", 123
                    }
                    data, _ := json.Marshal(map[string]any{"code": "Success", "data": map[string]any{"ticket": "ticket-private", "user": principal}})
                    return response(200, string(data))
                case prefix + "/passport":
                    if text(body, "ticket") != "ticket-private" {
                        t.Fatal("ticket")
                    }
                    return response(200, `{"code":"Success","data":{"token":"login-session-secret"}}`)
                case "/api/v1/user/detail", "/api/v1/sub_user":
                    if r.Header.Get("Authorization") != "login-session-secret" {
                        t.Fatal("missing session")
                    }
                    uuid := "user-fixture"
                    if kind == "sub" {
                        uuid = "parent-fixture"
                    }
                    data, _ := json.Marshal(map[string]any{"code": "Success", "data": map[string]any{"id": 123, "uuid": uuid, userField: username, "roles": map[string]string{"instance": "read_write", "instance_pro": "no_permission"}}})
                    return response(200, string(data))
                }
                t.Fatal(r.URL)
                return nil
            })
            session, err := f.Login(context.Background(), cloud.LoginInput{Username: username, Password: password, DeviceID: "device-fixture"})
            want := 4
            if kind == "sub" {
                want = 3
            }
            if err != nil || len(calls) != want || session.Digest != digest || session.Identity.Kind != kind || session.Identity.ID != wantID {
                t.Fatal("login", calls, err)
            }
            if kind == "sub" && (session.Pro == nil || *session.Pro) || kind == "main" && session.Pro != nil {
                t.Fatal("fabricated privilege")
            }
            data, _ := json.Marshal(session)
            if strings.Contains(string(data), "login-session-secret") || strings.Contains(string(data), digest) {
                t.Fatal("public secret")
            }
        })
    }
}
func TestPasswordChallengeAndRejectionAreNeverReplayed(t *testing.T) {
    for _, challenge := range []string{`{"sms_2fa":true,"pv":0}`, `{"sms_2fa":false,"pv":3}`} {
        calls := 0
        f := passwordFactory(func(r *http.Request) *http.Response {
            calls++
            return response(200, `{"code":"Success","data":`+challenge+`}`)
        })
        _, err := f.Login(context.Background(), cloud.LoginInput{Username: "13800000000", Password: []byte("password")})
        var api *cloud.APIError
        if !errors.As(err, &api) || api.Code != "AUTH_CHALLENGE_REQUIRED" || calls != 1 {
            t.Fatal(err, calls)
        }
    }
    calls := 0
    f := passwordFactory(func(r *http.Request) *http.Response {
        calls++
        return response(200, `{"code":"AccountPasswordIsWrong","msg":"password-secret"}`)
    })
    _, err := f.Login(context.Background(), cloud.LoginInput{Username: "student@master", Digest: strings.Repeat("a", 40)})
    var api *cloud.APIError
    if !errors.As(err, &api) || api.Code != "AUTH_FAILED" || calls != 1 || strings.Contains(err.Error(), "password-secret") ||
        api.RawCode != "AccountPasswordIsWrong" || api.RawMessage != "password-secret" {
        t.Fatal(err, calls)
    }
}
func TestPasswordLoginRejectsIdentityMismatch(t *testing.T) {
    f := passwordFactory(func(r *http.Request) *http.Response {
        if strings.HasSuffix(r.URL.Path, "/login") {
            return response(200, `{"code":"Success","data":{"ticket":"ticket","user":{"uuid":"","id":123,"sub_name":"student@master"}}}`)
        }
        if strings.HasSuffix(r.URL.Path, "/passport") {
            return response(200, `{"code":"Success","data":{"token":"session"}}`)
        }
        return response(200, `{"code":"Success","data":{"uuid":"same-parent","id":124,"sub_name":"student@master","roles":{"instance":true,"instance_pro":true}}}`)
    })
    _, err := f.Login(context.Background(), cloud.LoginInput{Username: "student@master", Digest: strings.Repeat("a", 40)})
    var api *cloud.APIError
    if !errors.As(err, &api) || api.Code != "IDENTITY_MISMATCH" {
        t.Fatal(err)
    }
}

func TestMainLoginWithSuppliedVerificationCodeDoesNotRepeatPreflight(t *testing.T) {
    calls := []string{}
    f := passwordFactory(func(r *http.Request) *http.Response {
        calls = append(calls, r.URL.Path)
        switch r.URL.Path {
        case "/api/v1/new_login":
            var body object
            if json.NewDecoder(r.Body).Decode(&body) != nil || text(body, "v_code") != "123456" || text(body, "phone_area") != "+86" {
                t.Fatal("verification input was not preserved")
            }
            return response(200, `{"code":"Success","data":{"ticket":"ticket-private","user":{"uuid":"main-id","username":"13800000000"}}}`)
        case "/api/v1/passport":
            return response(200, `{"code":"Success","data":{"token":"token-private"}}`)
        case "/api/v1/user/detail":
            return response(200, `{"code":"Success","data":{"uuid":"main-id","username":"13800000000"}}`)
        default:
            t.Fatal("unexpected replay or preflight", r.URL.Path)
            return nil
        }
    })
    session, err := f.Login(context.Background(), cloud.LoginInput{Username: "13800000000", Password: []byte("fixture-password"), Code: "123456"})
    if err != nil || len(calls) != 3 || session.Identity.Kind != "main" {
        t.Fatal(err, calls)
    }
}

func TestSubaccountIdentityRequiresItsOwnPositiveIntegerID(t *testing.T) {
    for _, id := range []string{`null`, `0`, `-1`, `1.5`, `"123"`, `18446744073709551616`} {
        var data object
        json.Unmarshal([]byte(`{"uuid":"shared-parent","id":`+id+`,"sub_name":"student@master"}`), &data)
        _, err := principalIdentity(data, "sub")
        var api *cloud.APIError
        if !errors.As(err, &api) || api.Code != "MISSING_PRINCIPAL_ID" {
            t.Fatal("accepted invalid subaccount ID", id, err)
        }
    }
    var data object
    json.Unmarshal([]byte(`{"uuid":"","id":9007199254740993,"sub_name":"student@master"}`), &data)
    identity, err := principalIdentity(data, "sub")
    if err != nil || identity.ID != "9007199254740993" {
        t.Fatal("lost integer precision", identity.ID, err)
    }
}

func TestPasswordLoginRejectsAnotherSubaccountBeforeTicketExchange(t *testing.T) {
    calls := 0
    f := passwordFactory(func(r *http.Request) *http.Response {
        calls++
        return response(200, `{"code":"Success","data":{"ticket":"private-ticket","user":{"uuid":"","id":123,"sub_name":"other@master"}}}`)
    })
    _, err := f.Login(context.Background(), cloud.LoginInput{Username: "student@master", Digest: strings.Repeat("a", 40)})
    var api *cloud.APIError
    if !errors.As(err, &api) || api.Code != "IDENTITY_MISMATCH" || calls != 1 {
        t.Fatal(err, calls)
    }
}

func TestLoginFailuresIdentifyStageWithoutReplayingSecrets(t *testing.T) {
    for _, stage := range []string{"password", "login_response", "passport", "passport_response", "identity"} {
        t.Run(stage, func(t *testing.T) {
            calls := 0
            f := passwordFactory(func(r *http.Request) *http.Response {
                calls++
                if strings.HasSuffix(r.URL.Path, "/login") {
                    if stage == "password" {
                        return response(503, `{"code":"InternalError","msg":"never-print-password"}`)
                    }
                    if stage == "login_response" {
                        return response(200, `{"code":"Success","data":{}}`)
                    }
                    return response(200, `{"code":"Success","data":{"ticket":"private-ticket","user":{"uuid":"","id":123,"sub_name":"student@master"}}}`)
                }
                if strings.HasSuffix(r.URL.Path, "/passport") {
                    if stage == "passport" {
                        return response(200, `{"code":"RequestParameterIsWrong","msg":"private-ticket"}`)
                    }
                    if stage == "passport_response" {
                        return response(200, `{"code":"Success","data":{}}`)
                    }
                    return response(200, `{"code":"Success","data":{"token":"private-token"}}`)
                }
                return response(200, `{"code":"Success","data":{"uuid":"","id":123,"sub_name":"student@master","roles":"unexpected"}}`)
            })
            _, err := f.Login(context.Background(), cloud.LoginInput{Username: "student@master", Digest: strings.Repeat("a", 40)})
            var api *cloud.APIError
            if !errors.As(err, &api) || api.AuthStage != stage || strings.Contains(err.Error(), "private-") {
                t.Fatal(stage, err)
            }
            want := 1
            if strings.HasPrefix(stage, "passport") {
                want = 2
            }
            if stage == "identity" {
                want = 3
            }
            if calls != want {
                t.Fatal("replayed login", calls)
            }
        })
    }
}

func TestSilentSessionRefreshOn401AndTokenExpired(t *testing.T) {
    for _, mode := range []string{"http401", "token_expired"} {
        t.Run(mode, func(t *testing.T) {
            digest := strings.Repeat("a", 40)
            savedTokens := []string{}
            var loginCalls atomic.Int32
            var quoteCalls atomic.Int32

            f := Factory{
                HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
                    switch r.URL.Path {
                    case "/api/v1/user/detail":
                        tok := r.Header.Get("Authorization")
                        if tok != "old-token" && tok != "fresh-token" {
                            return response(401, `{"code":"InvalidToken","data":null}`), nil
                        }
                        return response(200, `{"code":"Success","data":{"uuid":"u-1","username":"13800000000"}}`), nil
                    case "/api/v1/login_failed/count":
                        return response(200, `{"code":"Success","data":{"sms_2fa":false,"pv":0}}`), nil
                    case "/api/v1/new_login":
                        loginCalls.Add(1)
                        return response(200, `{"code":"Success","data":{"ticket":"t-1","user":{"uuid":"u-1","username":"13800000000"}}}`), nil
                    case "/api/v1/passport":
                        return response(200, `{"code":"Success","data":{"token":"fresh-token"}}`), nil
                    case "/api/v1/user/machine/list":
                        rows := []string{}
                        for i := 0; i < 5; i++ {
                            rows = append(rows, fmt.Sprintf(`{"machine_id":"m-%d","gpu_name":"RTX 4090","chip_corp":"nvidia","gpu_idle_num":1,"region_sign":"west"}`, i))
                        }
                        return response(200, `{"code":"Success","data":{"list":[`+strings.Join(rows, ",")+`],"result_total":5}}`), nil
                    case "/api/v1/order/price/preview":
                        quoteCalls.Add(1)
                        if r.Header.Get("Authorization") == "old-token" {
                            if mode == "http401" {
                                return response(401, `{"code":"TokenExpired","data":null}`), nil
                            }
                            return response(200, `{"code":"TokenExpired","data":null}`), nil
                        }
                        if r.Header.Get("Authorization") != "fresh-token" {
                            return response(401, `{"code":"InvalidToken","data":null}`), nil
                        }
                        return response(200, `{"code":"Success","data":{"discount_list":[{"product_type":"instance","origin_price":2100,"total_reduction":0}]}}`), nil
                    default:
                        return response(404, `{"code":"NotFound"}`), nil
                    }
                })},
                ReadSession: func(context.Context, cloud.CredentialRef) (cloud.Session, error) {
                    return cloud.Session{
                        Identity:  cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
                        Username:  "13800000000",
                        PhoneArea: "+86",
                        DeviceID:  "dev-1",
                        Token:     "old-token",
                        Digest:    digest,
                        Standard:  true,
                    }, nil
                },
                SaveSession: func(_ context.Context, _ cloud.Account, s cloud.Session) error {
                    savedTokens = append(savedTokens, s.Token)
                    return nil
                },
            }
            a := cloud.Account{
                Provider:       "autodl",
                DefaultProduct: "standard",
                Credential: cloud.CredentialRef{
                    Mode:     "session",
                    Key:      "s_1234567890abcdef",
                    Store:    "keyring",
                    Identity: cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
                },
            }
            p, err := f.Open(context.Background(), "demo", a, "standard")
            if err != nil {
                t.Fatal(err)
            }
            req := cloud.Plan{Product: "standard", Requirements: cloud.Requirements{GPUCount: 1, Regions: []string{"west"}}, WaitTimeout: "0s", PollInterval: "2s"}
            page, err := p.(cloud.Inventory).Search(context.Background(), req, 100, 0)
            if err != nil {
                t.Fatalf("expected seamless refresh, got %v", err)
            }
            if loginCalls.Load() != 1 {
                t.Fatalf("expected exactly 1 deduplicated login refresh across 5 parallel quotes, got %d", loginCalls.Load())
            }
            if len(savedTokens) != 1 || savedTokens[0] != "fresh-token" {
                t.Fatalf("expected refreshed token persisted once, got %v", savedTokens)
            }
            for _, o := range page.Offers {
                if o.ComputeHourlyPrice == nil || o.ComputeHourlyPrice.Amount != "2.100" {
                    t.Fatalf("missing quote after refresh: %+v", o)
                }
            }
        })
    }
}

func TestSessionRefreshStopsOnChallengeWithoutLooping(t *testing.T) {
    for _, tc := range []struct {
        name      string
        preflight string
        loginResp string
        wantCode  string
        wantLog   int32
    }{
        {"sms_2fa", `{"code":"Success","data":{"sms_2fa":true,"pv":0}}`, "", "AUTH_CHALLENGE_REQUIRED", 0},
        {"captcha_pv", `{"code":"Success","data":{"sms_2fa":false,"pv":3}}`, "", "AUTH_CHALLENGE_REQUIRED", 0},
        {"login_captcha_code", `{"code":"Success","data":{"sms_2fa":false,"pv":0}}`, `{"code":"NeedCaptcha","data":null}`, "AUTH_CHALLENGE_REQUIRED", 1},
    } {
        t.Run(tc.name, func(t *testing.T) {
            var preflightCalls, loginCalls, listCalls atomic.Int32
            f := Factory{
                HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
                    switch r.URL.Path {
                    case "/api/v1/user/detail":
                        return response(200, `{"code":"Success","data":{"uuid":"u-1","username":"13800000000"}}`), nil
                    case "/api/v1/login_failed/count":
                        preflightCalls.Add(1)
                        return response(200, tc.preflight), nil
                    case "/api/v1/new_login":
                        loginCalls.Add(1)
                        return response(200, tc.loginResp), nil
                    case "/api/v1/instance":
                        listCalls.Add(1)
                        return response(401, `{"code":"TokenExpired","data":null}`), nil
                    default:
                        return response(404, `{}`), nil
                    }
                })},
                ReadSession: func(context.Context, cloud.CredentialRef) (cloud.Session, error) {
                    return cloud.Session{
                        Identity:  cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
                        Username:  "13800000000",
                        PhoneArea: "+86",
                        DeviceID:  "dev-1",
                        Token:     "expired-token",
                        Digest:    strings.Repeat("b", 40),
                        Standard:  true,
                    }, nil
                },
            }
            a := cloud.Account{
                Provider:       "autodl",
                DefaultProduct: "standard",
                Credential: cloud.CredentialRef{
                    Mode:     "session",
                    Key:      "s_1234567890abcdef",
                    Store:    "file",
                    Identity: cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
                },
            }
            p, err := f.Open(context.Background(), "demo", a, "standard")
            if err != nil {
                t.Fatal(err)
            }
            _, err = p.List(context.Background(), 10)
            var api *cloud.APIError
            if !errors.As(err, &api) || api.Code != tc.wantCode || preflightCalls.Load() != 1 || loginCalls.Load() != tc.wantLog || listCalls.Load() != 1 {
                t.Fatalf("got err=%v preflight=%d login=%d list=%d", err, preflightCalls.Load(), loginCalls.Load(), listCalls.Load())
            }
        })
    }
}

func TestSessionRefreshTransientAndCancelDoNotPoisonLaterRefresh(t *testing.T) {
    digest := strings.Repeat("c", 40)
    var refreshAttempts atomic.Int32
    var savedCtxErr error
    saved := 0
    var activeCancel context.CancelFunc

    f := Factory{
        HTTP: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
            if err := r.Context().Err(); err != nil {
                return nil, err
            }
            switch r.URL.Path {
            case "/api/v1/user/detail":
                return response(200, `{"code":"Success","data":{"uuid":"u-1","username":"13800000000"}}`), nil
            case "/api/v1/login_failed/count":
                attempt := refreshAttempts.Add(1)
                if attempt == 1 {
                    return nil, errors.New("transient network blip")
                }
                if attempt == 2 {
                    if activeCancel != nil {
                        activeCancel()
                    }
                    return nil, context.Canceled
                }
                return response(200, `{"code":"Success","data":{"sms_2fa":false,"pv":0}}`), nil
            case "/api/v1/new_login":
                return response(200, `{"code":"Success","data":{"ticket":"t-1","user":{"uuid":"u-1","username":"13800000000"}}}`), nil
            case "/api/v1/passport":
                return response(200, `{"code":"Success","data":{"token":"fresh-token"}}`), nil
            case "/api/v1/instance":
                if r.Header.Get("Authorization") != "fresh-token" {
                    return response(401, `{"code":"TokenExpired","data":null}`), nil
                }
                return response(200, `{"code":"Success","data":{"list":[],"result_total":0}}`), nil
            default:
                return response(404, `{}`), nil
            }
        })},
        ReadSession: func(context.Context, cloud.CredentialRef) (cloud.Session, error) {
            return cloud.Session{
                Identity:  cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
                Username:  "13800000000",
                PhoneArea: "+86",
                DeviceID:  "dev-1",
                Token:     "expired-token",
                Digest:    digest,
                Standard:  true,
            }, nil
        },
        SaveSession: func(ctx context.Context, _ cloud.Account, s cloud.Session) error {
            saved++
            savedCtxErr = ctx.Err()
            return nil
        },
    }
    a := cloud.Account{
        Provider:       "autodl",
        DefaultProduct: "standard",
        Credential: cloud.CredentialRef{
            Mode:     "session",
            Key:      "s_1234567890abcdef",
            Store:    "file",
            Identity: cloud.Identity{Kind: "main", ID: "u-1", Username: "13800000000"},
        },
    }
    p, err := f.Open(context.Background(), "demo", a, "standard")
    if err != nil {
        t.Fatal(err)
    }
    // 1. Transient transport error during refresh must NOT poison refreshFailedToken.
    if _, err := p.List(context.Background(), 10); err == nil {
        t.Fatal("expected first call to fail on transient refresh error")
    }
    // 2. Context cancellation during refresh must NOT poison refreshFailedToken.
    reqCtx, cancel := context.WithCancel(context.Background())
    activeCancel = cancel
    if _, err := p.List(reqCtx, 10); err == nil {
        t.Fatal("expected canceled refresh call to fail")
    }
    activeCancel = nil
    // 3. Subsequent call succeeds and persists refreshed token.
    if _, err := p.List(context.Background(), 10); err != nil {
        t.Fatalf("refresh was poisoned by transient/canceled failure: %v", err)
    }
    if refreshAttempts.Load() != 3 || saved != 1 || savedCtxErr != nil {
        t.Fatalf("expected 3 refresh attempts and 1 live saveSession, got attempts=%d saved=%d err=%v", refreshAttempts.Load(), saved, savedCtxErr)
    }
}
