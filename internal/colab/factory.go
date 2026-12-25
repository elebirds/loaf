// Package colab adapts Google Colab's dual control planes: the official REST API
// (colaboratory.googleapis.com/v1beta, product "api") and the zero-GCP tunnel
// control plane (colab.research.google.com/tun/m + colab.pa.googleapis.com, product "tun").
package colab

import (
    "bytes"
    "context"
    "errors"
    "io"
    "net/http"
    "os"
    "strings"
    "sync"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

const (
    defaultV1BetaBase   = "https://colaboratory.googleapis.com"
    defaultTunBase      = "https://colab.research.google.com"
    defaultUserInfoBase = "https://colab.pa.googleapis.com"
    defaultOAuthAuthURL = "https://accounts.google.com/o/oauth2/v2/auth"
    defaultOAuthTokURL  = "https://oauth2.googleapis.com/token"
    defaultOIDCUserURL  = "https://openidconnect.googleapis.com/v1/userinfo"

    defaultHTTPTimeout = 30 * time.Second
    assignHTTPTimeout  = 90 * time.Second
    maxResponseBytes   = 4 << 20

    colabMinPollInterval     = 30 * time.Second
    colabDefaultPollInterval = 60 * time.Second
    colabMaxPollBackoff      = 10 * time.Minute
)

// Factory composes Google Colab product adapters and OAuth2 login flows.
type Factory struct {
    HTTP         *http.Client
    LookupEnv    func(string) (string, bool)
    UserHome     func() (string, error)
    ReadOAuth    func(context.Context, cloud.CredentialRef) (cloud.OAuthToken, error)
    SaveOAuth    func(context.Context, cloud.Account, cloud.OAuthToken) error
    ReadColabCLI func(context.Context) (string, error)
    Now          func() time.Time

    v1betaBase   string
    tunBase      string
    userInfoBase string
    oauthAuthURL string
    oauthTokURL  string
    oidcUserURL  string
}

func (f Factory) now() time.Time {
    if f.Now != nil {
        return f.Now()
    }
    return time.Now().UTC()
}

func (f Factory) lookupEnv(key string) (string, bool) {
    if f.LookupEnv != nil {
        return f.LookupEnv(key)
    }
    return os.LookupEnv(key)
}

func (f Factory) userHome() (string, error) {
    if f.UserHome != nil {
        return f.UserHome()
    }
    return os.UserHomeDir()
}

func (f Factory) endpoints() (v1beta, tun, userInfo, authURL, tokURL, oidcURL string) {
    v1beta = nonEmpty(f.v1betaBase, defaultV1BetaBase)
    tun = nonEmpty(f.tunBase, defaultTunBase)
    userInfo = nonEmpty(f.userInfoBase, defaultUserInfoBase)
    authURL = nonEmpty(f.oauthAuthURL, defaultOAuthAuthURL)
    tokURL = nonEmpty(f.oauthTokURL, defaultOAuthTokURL)
    oidcURL = nonEmpty(f.oidcUserURL, defaultOIDCUserURL)
    return
}

func nonEmpty(v, fallback string) string {
    if v != "" {
        return strings.TrimRight(v, "/")
    }
    return fallback
}

func (f Factory) httpClient(timeout time.Duration) *http.Client {
    client := http.Client{Timeout: timeout}
    if f.HTTP != nil {
        client = *f.HTTP
        if client.Timeout == 0 {
            client.Timeout = timeout
        }
    }
    // Never follow redirects automatically with Bearer or XSRF tokens.
    client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
    return &client
}

// Open resolves credentials and returns the concrete product adapter ("api" or "tun").
// It never falls back silently between backends.
func (f Factory) Open(ctx context.Context, name string, a cloud.Account, product string) (cloud.Provider, error) {
    if err := a.Validate(); err != nil {
        return nil, err
    }
    if a.Provider != "colab" || !cloud.ValidProductFor("colab", product) {
        return nil, &cloud.APIError{Code: "BAD_REQUEST"}
    }
    if err := ctx.Err(); err != nil {
        return nil, err
    }
    var tok cloud.OAuthToken
    quotaProject := a.QuotaProject
    switch a.Credential.Mode {
    case "oauth2":
        if f.ReadOAuth == nil {
            return nil, &cloud.APIError{Code: "CREDENTIAL_STORE_UNAVAILABLE"}
        }
        var err error
        tok, err = f.ReadOAuth(ctx, a.Credential)
        if err != nil {
            var api *cloud.APIError
            if errors.As(err, &api) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
                return nil, err
            }
            return nil, &cloud.APIError{Code: "CREDENTIAL_STORE_UNAVAILABLE"}
        }
    case "adc":
        adcTok, adcProject, err := f.loadADC()
        if err != nil {
            return nil, err
        }
        tok = adcTok
        if quotaProject == "" {
            quotaProject = adcProject
        }
    default:
        return nil, &cloud.APIError{Code: "UNSUPPORTED_AUTH_PRODUCT"}
    }

    v1beta, tun, userInfo, _, tokURL, _ := f.endpoints()
    sess := &session{
        accountName:    name,
        settings:       a,
        product:        product,
        quotaProject:   quotaProject,
        token:          tok,
        http:           f.httpClient(defaultHTTPTimeout),
        assignHTTP:     f.httpClient(assignHTTPTimeout),
        saveOAuth:      f.SaveOAuth,
        now:            f.now,
        v1betaBase:     v1beta,
        tunBase:        tun,
        userInfoBase:   userInfo,
        oauthTokURL:    tokURL,
        allowHTTPProxy: strings.HasPrefix(v1beta, "http://") || strings.HasPrefix(tun, "http://"),
        opPollInterval: 2 * time.Second,
    }
    if product == "api" {
        if quotaProject == "" {
            return nil, &cloud.APIError{Code: "QUOTA_PROJECT_DENIED", BeforeMutation: true}
        }
        return &V1Beta{s: sess}, nil
    }
    return &Tun{s: sess}, nil
}

type session struct {
    accountName    string
    settings       cloud.Account
    product        string
    quotaProject   string
    http           *http.Client
    assignHTTP     *http.Client
    saveOAuth      func(context.Context, cloud.Account, cloud.OAuthToken) error
    now            func() time.Time
    v1betaBase     string
    tunBase        string
    userInfoBase   string
    oauthTokURL    string
    allowHTTPProxy bool
    opPollInterval time.Duration

    mu    sync.Mutex
    token cloud.OAuthToken
}

func (s *session) bearer(ctx context.Context, forceRefresh bool) (string, bool, error) {
    s.mu.Lock()
    defer s.mu.Unlock()
    now := s.now()
    needsRefresh := forceRefresh || s.token.AccessToken == "" || (!s.token.ExpiresAt.IsZero() && now.Add(5*time.Minute).After(s.token.ExpiresAt))
    if !needsRefresh {
        return s.token.AccessToken, false, nil
    }
    if s.token.RefreshToken == "" || s.token.ClientID == "" {
        return "", false, &cloud.APIError{Code: "AUTH_REQUIRED", BeforeMutation: true}
    }
    refreshed, expiresIn, err := refreshOAuthToken(ctx, s.http, s.oauthTokURL, s.token.ClientID, s.token.ClientSecret, s.token.RefreshToken)
    if err != nil {
        return "", false, err
    }
    s.token.AccessToken = refreshed
    if expiresIn > 0 {
        s.token.ExpiresAt = now.Add(time.Duration(expiresIn) * time.Second).UTC()
    } else {
        s.token.ExpiresAt = now.Add(55 * time.Minute).UTC()
    }
    if s.settings.Credential.Mode == "oauth2" && s.saveOAuth != nil {
        _ = s.saveOAuth(ctx, s.settings, s.token)
    }
    return s.token.AccessToken, true, nil
}

type requestOptions struct {
    method       string
    url          string
    body         []byte
    contentType  string
    headers      map[string]string
    client       *http.Client
    quotaProject bool
}

func (s *session) do(ctx context.Context, opts requestOptions) (int, http.Header, []byte, error) {
    client := opts.client
    if client == nil {
        client = s.http
    }
    token, refreshed, err := s.bearer(ctx, false)
    if err != nil {
        return 0, nil, nil, err
    }
    status, hdr, data, err := s.doOnce(ctx, client, opts, token)
    if err == nil && status == http.StatusUnauthorized && !refreshed {
        token, _, refreshErr := s.bearer(ctx, true)
        if refreshErr == nil {
            return s.doOnce(ctx, client, opts, token)
        }
    }
    return status, hdr, data, err
}

func (s *session) doOnce(ctx context.Context, client *http.Client, opts requestOptions, token string) (int, http.Header, []byte, error) {
    var body io.Reader
    if len(opts.body) > 0 {
        body = bytes.NewReader(opts.body)
    }
    req, err := http.NewRequestWithContext(ctx, opts.method, opts.url, body)
    if err != nil {
        return 0, nil, nil, err
    }
    req.Header.Set("Authorization", "Bearer "+token)
    req.Header.Set("Accept", "application/json")
    if opts.contentType != "" {
        req.Header.Set("Content-Type", opts.contentType)
    }
    if opts.quotaProject && s.quotaProject != "" {
        req.Header.Set("X-Goog-User-Project", s.quotaProject)
    }
    for k, v := range opts.headers {
        req.Header.Set(k, v)
    }
    resp, err := client.Do(req)
    if err != nil {
        return 0, nil, nil, err
    }
    defer resp.Body.Close()
    data, readErr := readBounded(resp.Body, maxResponseBytes)
    if readErr != nil {
        return resp.StatusCode, resp.Header, nil, readErr
    }
    return resp.StatusCode, resp.Header, data, nil
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
    data, err := io.ReadAll(io.LimitReader(r, limit+1))
    if err != nil {
        return nil, err
    }
    if int64(len(data)) > limit {
        return nil, errors.New("response too large")
    }
    return data, nil
}
