package colab

import (
    "bytes"
    "context"
    "crypto/rand"
    "crypto/sha256"
    "encoding/base64"
    "encoding/json"
    "errors"
    "fmt"
    "net"
    "net/http"
    "net/url"
    "os"
    "path/filepath"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

// OAuthClientEnv is the environment variable naming a Google Desktop OAuth client JSON file.
const OAuthClientEnv = "LOAF_COLAB_OAUTH_CLIENT_FILE"

var defaultOAuthScopes = []string{
    "openid",
    "https://www.googleapis.com/auth/userinfo.email",
    "https://www.googleapis.com/auth/userinfo.profile",
    "https://www.googleapis.com/auth/colaboratory",
}

type oauthClientConfig struct {
    ClientID     string `json:"client_id"`
    ClientSecret string `json:"client_secret"`
}

func loadOAuthClientConfig(path string) (oauthClientConfig, error) {
    if path == "" {
        return oauthClientConfig{}, &cloud.APIError{Code: "OAUTH_CLIENT_REQUIRED", AuthStage: "oauth_client"}
    }
    data, err := os.ReadFile(path)
    if err != nil || len(data) > 64*1024 {
        return oauthClientConfig{}, &cloud.APIError{Code: "OAUTH_CLIENT_INVALID", AuthStage: "oauth_client"}
    }
    var wrapped struct {
        Installed    *oauthClientConfig `json:"installed"`
        Web          *oauthClientConfig `json:"web"`
        ClientID     string             `json:"client_id"`
        ClientSecret string             `json:"client_secret"`
    }
    if err := json.Unmarshal(data, &wrapped); err != nil {
        return oauthClientConfig{}, &cloud.APIError{Code: "OAUTH_CLIENT_INVALID", AuthStage: "oauth_client"}
    }
    var cfg oauthClientConfig
    switch {
    case wrapped.Installed != nil:
        cfg = *wrapped.Installed
    case wrapped.Web != nil:
        cfg = *wrapped.Web
    default:
        cfg = oauthClientConfig{ClientID: wrapped.ClientID, ClientSecret: wrapped.ClientSecret}
    }
    if cfg.ClientID == "" || strings.ContainsAny(cfg.ClientID+cfg.ClientSecret, "\r\n\x00") {
        return oauthClientConfig{}, &cloud.APIError{Code: "OAUTH_CLIENT_INVALID", AuthStage: "oauth_client"}
    }
    return cfg, nil
}

type adcFile struct {
    Type           string `json:"type"`
    ClientID       string `json:"client_id"`
    ClientSecret   string `json:"client_secret"`
    RefreshToken   string `json:"refresh_token"`
    QuotaProjectID string `json:"quota_project_id"`
}

func (f Factory) loadADC() (cloud.OAuthToken, string, error) {
    path, ok := f.lookupEnv("GOOGLE_APPLICATION_CREDENTIALS")
    if !ok || strings.TrimSpace(path) == "" {
        home, err := f.userHome()
        if err != nil || home == "" {
            return cloud.OAuthToken{}, "", &cloud.APIError{Code: "AUTH_REQUIRED", BeforeMutation: true}
        }
        path = filepath.Join(home, ".config", "gcloud", "application_default_credentials.json")
    }
    data, err := os.ReadFile(path)
    if err != nil || len(data) > 64*1024 {
        return cloud.OAuthToken{}, "", &cloud.APIError{Code: "AUTH_REQUIRED", BeforeMutation: true}
    }
    var adc adcFile
    if err := json.Unmarshal(data, &adc); err != nil {
        return cloud.OAuthToken{}, "", &cloud.APIError{Code: "INVALID_CREDENTIAL_RECORD", BeforeMutation: true}
    }
    if adc.Type != "authorized_user" || adc.ClientID == "" || adc.RefreshToken == "" {
        return cloud.OAuthToken{}, "", &cloud.APIError{Code: "INVALID_CREDENTIAL_RECORD", BeforeMutation: true}
    }
    tok := cloud.OAuthToken{
        Provider:     "colab",
        ClientID:     adc.ClientID,
        ClientSecret: adc.ClientSecret,
        RefreshToken: adc.RefreshToken,
    }
    return tok, strings.TrimSpace(adc.QuotaProjectID), nil
}

// Login runs an OAuth2 PKCE Desktop flow (loopback listener or manual code paste),
// or imports an existing google-colab-cli session when FromColabCLI is set,
// and verifies the Google principal via OIDC userinfo.
func (f Factory) Login(ctx context.Context, in cloud.OAuthLoginInput) (cloud.OAuthToken, error) {
    if in.FromColabCLI {
        return f.importFromColabCLI(ctx)
    }
    clientFile := strings.TrimSpace(in.OAuthClientFile)
    if clientFile == "" {
        if v, ok := f.lookupEnv(OAuthClientEnv); ok {
            clientFile = strings.TrimSpace(v)
        }
    }
    cfg, err := loadOAuthClientConfig(clientFile)
    if err != nil {
        return cloud.OAuthToken{}, err
    }
    verifier, err := randomURLToken(32)
    if err != nil {
        return cloud.OAuthToken{}, err
    }
    state, err := randomURLToken(16)
    if err != nil {
        return cloud.OAuthToken{}, err
    }
    sum := sha256.Sum256([]byte(verifier))
    challenge := base64.RawURLEncoding.EncodeToString(sum[:])
    _, _, _, authURLBase, tokURL, oidcURL := f.endpoints()

    var redirectURI string
    var code string
    if in.NoBrowser {
        redirectURI = "http://127.0.0.1:1/callback"
        if in.PromptCode == nil {
            return cloud.OAuthToken{}, &cloud.APIError{Code: "AUTH_FAILED", AuthStage: "oauth_prompt"}
        }
        authorizeURL := buildAuthorizeURL(authURLBase, cfg.ClientID, redirectURI, state, challenge)
        raw, err := in.PromptCode(ctx, authorizeURL)
        if err != nil {
            return cloud.OAuthToken{}, err
        }
        code, err = extractAuthCode(raw, state)
        if err != nil {
            return cloud.OAuthToken{}, &cloud.APIError{Code: "AUTH_FAILED", AuthStage: "oauth_callback"}
        }
    } else {
        ln, err := net.Listen("tcp", "127.0.0.1:0")
        if err != nil {
            return cloud.OAuthToken{}, &cloud.APIError{Code: "AUTH_FAILED", AuthStage: "oauth_listener"}
        }
        defer ln.Close()
        redirectURI = fmt.Sprintf("http://%s/callback", ln.Addr().String())
        authorizeURL := buildAuthorizeURL(authURLBase, cfg.ClientID, redirectURI, state, challenge)
        if in.NotifyURL != nil {
            in.NotifyURL(authorizeURL)
        }
        code, err = waitLoopbackCode(ctx, ln, state)
        if err != nil {
            return cloud.OAuthToken{}, err
        }
    }

    httpClient := f.httpClient(defaultHTTPTimeout)
    accessToken, refreshToken, expiresIn, err := exchangeAuthCode(ctx, httpClient, tokURL, cfg, redirectURI, verifier, code)
    if err != nil {
        return cloud.OAuthToken{}, err
    }
    identity, err := fetchOIDCIdentity(ctx, httpClient, oidcURL, accessToken)
    if err != nil {
        return cloud.OAuthToken{}, err
    }
    expiresAt := f.now().Add(55 * time.Minute)
    if expiresIn > 0 {
        expiresAt = f.now().Add(time.Duration(expiresIn) * time.Second).UTC()
    }
    return cloud.OAuthToken{
        Provider:     "colab",
        Identity:     identity,
        ClientID:     cfg.ClientID,
        ClientSecret: cfg.ClientSecret,
        AccessToken:  accessToken,
        RefreshToken: refreshToken,
        ExpiresAt:    expiresAt,
        Scopes:       append([]string{}, defaultOAuthScopes...),
    }, nil
}

func buildAuthorizeURL(base, clientID, redirectURI, state, challenge string) string {
    q := url.Values{}
    q.Set("client_id", clientID)
    q.Set("redirect_uri", redirectURI)
    q.Set("response_type", "code")
    q.Set("scope", strings.Join(defaultOAuthScopes, " "))
    q.Set("access_type", "offline")
    q.Set("prompt", "consent")
    q.Set("state", state)
    q.Set("code_challenge", challenge)
    q.Set("code_challenge_method", "S256")
    return base + "?" + q.Encode()
}

func extractAuthCode(raw, expectedState string) (string, error) {
    trimmed := strings.TrimSpace(raw)
    if trimmed == "" {
        return "", errors.New("empty code")
    }
    if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
        u, err := url.Parse(trimmed)
        if err != nil {
            return "", err
        }
        if gotState := u.Query().Get("state"); gotState != "" && gotState != expectedState {
            return "", errors.New("state mismatch")
        }
        if errParam := u.Query().Get("error"); errParam != "" {
            return "", errors.New(errParam)
        }
        code := strings.TrimSpace(u.Query().Get("code"))
        if code == "" {
            return "", errors.New("missing code")
        }
        return code, nil
    }
    if strings.ContainsAny(trimmed, " \t\r\n\x00") {
        return "", errors.New("invalid code")
    }
    return trimmed, nil
}

func waitLoopbackCode(ctx context.Context, ln net.Listener, expectedState string) (string, error) {
    type result struct {
        code string
        err  error
    }
    ch := make(chan result, 1)
    mux := http.NewServeMux()
    mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
        q := r.URL.Query()
        if q.Get("state") != expectedState {
            http.Error(w, "Invalid OAuth state.", http.StatusBadRequest)
            select {
            case ch <- result{err: &cloud.APIError{Code: "AUTH_FAILED", AuthStage: "oauth_callback"}}:
            default:
            }
            return
        }
        if q.Get("error") != "" || q.Get("code") == "" {
            http.Error(w, "Authorization failed.", http.StatusBadRequest)
            select {
            case ch <- result{err: &cloud.APIError{Code: "AUTH_FAILED", AuthStage: "oauth_callback"}}:
            default:
            }
            return
        }
        w.Header().Set("Content-Type", "text/plain; charset=utf-8")
        _, _ = w.Write([]byte("Loaf authorization complete. You may close this tab.\n"))
        select {
        case ch <- result{code: q.Get("code")}:
        default:
        }
    })
    srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
    go func() { _ = srv.Serve(ln) }()
    defer func() {
        shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
        _ = srv.Shutdown(shutCtx)
        cancel()
    }()
    timer := time.NewTimer(5 * time.Minute)
    defer timer.Stop()
    select {
    case res := <-ch:
        return res.code, res.err
    case <-ctx.Done():
        return "", ctx.Err()
    case <-timer.C:
        return "", &cloud.APIError{Code: "AUTH_FAILED", AuthStage: "oauth_timeout"}
    }
}

func exchangeAuthCode(ctx context.Context, client *http.Client, tokURL string, cfg oauthClientConfig, redirectURI, verifier, code string) (string, string, int, error) {
    form := url.Values{}
    form.Set("grant_type", "authorization_code")
    form.Set("client_id", cfg.ClientID)
    if cfg.ClientSecret != "" {
        form.Set("client_secret", cfg.ClientSecret)
    }
    form.Set("redirect_uri", redirectURI)
    form.Set("code_verifier", verifier)
    form.Set("code", code)
    req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokURL, strings.NewReader(form.Encode()))
    if err != nil {
        return "", "", 0, err
    }
    req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
    resp, err := client.Do(req)
    if err != nil {
        return "", "", 0, &cloud.APIError{Code: "AUTH_FAILED", AuthStage: "oauth_exchange"}
    }
    defer resp.Body.Close()
    data, err := readBounded(resp.Body, 64*1024)
    if err != nil || resp.StatusCode != http.StatusOK {
        return "", "", 0, &cloud.APIError{Code: "AUTH_FAILED", AuthStage: "oauth_exchange", HTTPStatus: resp.StatusCode}
    }
    var out struct {
        AccessToken  string `json:"access_token"`
        RefreshToken string `json:"refresh_token"`
        ExpiresIn    int    `json:"expires_in"`
    }
    if err := json.Unmarshal(data, &out); err != nil || out.AccessToken == "" || out.RefreshToken == "" {
        return "", "", 0, &cloud.APIError{Code: "AUTH_FAILED", AuthStage: "oauth_exchange", HTTPStatus: resp.StatusCode}
    }
    return out.AccessToken, out.RefreshToken, out.ExpiresIn, nil
}

func refreshOAuthToken(ctx context.Context, client *http.Client, tokURL, clientID, clientSecret, refreshToken string) (string, int, error) {
    form := url.Values{}
    form.Set("grant_type", "refresh_token")
    form.Set("client_id", clientID)
    if clientSecret != "" {
        form.Set("client_secret", clientSecret)
    }
    form.Set("refresh_token", refreshToken)
    req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokURL, strings.NewReader(form.Encode()))
    if err != nil {
        return "", 0, err
    }
    req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
    resp, err := client.Do(req)
    if err != nil {
        return "", 0, &cloud.APIError{Code: "AUTH_REQUIRED", BeforeMutation: true, Transient: true}
    }
    defer resp.Body.Close()
    data, err := readBounded(resp.Body, 64*1024)
    if err != nil || resp.StatusCode != http.StatusOK {
        if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
            return "", 0, &cloud.APIError{Code: "AUTH_REQUIRED", HTTPStatus: resp.StatusCode, BeforeMutation: true}
        }
        return "", 0, &cloud.APIError{Code: "AUTH_FAILED", HTTPStatus: resp.StatusCode, BeforeMutation: true, Transient: resp.StatusCode >= 500}
    }
    var out struct {
        AccessToken string `json:"access_token"`
        ExpiresIn   int    `json:"expires_in"`
    }
    if err := json.Unmarshal(data, &out); err != nil || out.AccessToken == "" {
        return "", 0, &cloud.APIError{Code: "AUTH_REQUIRED", HTTPStatus: resp.StatusCode, BeforeMutation: true}
    }
    return out.AccessToken, out.ExpiresIn, nil
}

func fetchOIDCIdentity(ctx context.Context, client *http.Client, oidcURL, accessToken string) (cloud.Identity, error) {
    req, err := http.NewRequestWithContext(ctx, http.MethodGet, oidcURL, nil)
    if err != nil {
        return cloud.Identity{}, err
    }
    req.Header.Set("Authorization", "Bearer "+accessToken)
    resp, err := client.Do(req)
    if err != nil {
        return cloud.Identity{}, &cloud.APIError{Code: "AUTH_FAILED", AuthStage: "oauth_userinfo"}
    }
    defer resp.Body.Close()
    data, err := readBounded(resp.Body, 64*1024)
    if err != nil || resp.StatusCode != http.StatusOK {
        return cloud.Identity{}, &cloud.APIError{Code: "AUTH_FAILED", AuthStage: "oauth_userinfo", HTTPStatus: resp.StatusCode}
    }
    var info struct {
        Sub   string `json:"sub"`
        Email string `json:"email"`
    }
    if err := json.Unmarshal(bytes.TrimSpace(data), &info); err != nil || info.Sub == "" || info.Email == "" {
        return cloud.Identity{}, &cloud.APIError{Code: "AUTH_FAILED", AuthStage: "oauth_userinfo", HTTPStatus: resp.StatusCode}
    }
    return cloud.Identity{Kind: "google", ID: info.Sub, Username: info.Email}, nil
}

func randomURLToken(n int) (string, error) {
    buf := make([]byte, n)
    if _, err := rand.Read(buf); err != nil {
        return "", err
    }
    return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (f Factory) importFromColabCLI(ctx context.Context) (cloud.OAuthToken, error) {
    var raw string
    var err error
    if f.ReadColabCLI != nil {
        raw, err = f.ReadColabCLI(ctx)
    }
    if (err != nil || strings.TrimSpace(raw) == "") && ctx.Err() == nil {
        if home, hErr := f.userHome(); hErr == nil && home != "" {
            if data, fErr := os.ReadFile(filepath.Join(home, ".config", "colab-cli", "token.json")); fErr == nil && len(data) <= 64*1024 {
                raw = string(data)
                err = nil
            }
        }
    }
    if err != nil || strings.TrimSpace(raw) == "" {
        return cloud.OAuthToken{}, &cloud.APIError{Code: "AUTH_REQUIRED", AuthStage: "colab_cli_import"}
    }
    var stored struct {
        Token        string   `json:"token"`
        RefreshToken string   `json:"refresh_token"`
        ClientID     string   `json:"client_id"`
        ClientSecret string   `json:"client_secret"`
        Scopes       []string `json:"scopes"`
        Expiry       string   `json:"expiry"`
    }
    if err := json.Unmarshal([]byte(raw), &stored); err != nil || stored.ClientID == "" || stored.RefreshToken == "" {
        return cloud.OAuthToken{}, &cloud.APIError{Code: "INVALID_CREDENTIAL_RECORD", AuthStage: "colab_cli_import"}
    }
    var expiresAt time.Time
    if stored.Expiry != "" {
        if ts, pErr := time.Parse(time.RFC3339Nano, stored.Expiry); pErr == nil {
            expiresAt = ts.UTC()
        } else if ts, pErr := time.Parse("2006-01-02T15:04:05.999999", stored.Expiry); pErr == nil {
            expiresAt = ts.UTC()
        }
    }
    _, _, _, _, tokURL, oidcURL := f.endpoints()
    httpClient := f.httpClient(defaultHTTPTimeout)
    accessToken := stored.Token
    if accessToken == "" || expiresAt.IsZero() || f.now().Add(5*time.Minute).After(expiresAt) {
        refreshed, expiresIn, rErr := refreshOAuthToken(ctx, httpClient, tokURL, stored.ClientID, stored.ClientSecret, stored.RefreshToken)
        if rErr != nil {
            return cloud.OAuthToken{}, rErr
        }
        accessToken = refreshed
        if expiresIn > 0 {
            expiresAt = f.now().Add(time.Duration(expiresIn) * time.Second).UTC()
        } else {
            expiresAt = f.now().Add(55 * time.Minute).UTC()
        }
    }
    identity, err := fetchOIDCIdentity(ctx, httpClient, oidcURL, accessToken)
    if err != nil {
        return cloud.OAuthToken{}, err
    }
    scopes := stored.Scopes
    if len(scopes) == 0 {
        scopes = append([]string{}, defaultOAuthScopes...)
    }
    return cloud.OAuthToken{
        Provider:     "colab",
        Identity:     identity,
        ClientID:     stored.ClientID,
        ClientSecret: stored.ClientSecret,
        AccessToken:  accessToken,
        RefreshToken: stored.RefreshToken,
        ExpiresAt:    expiresAt,
        Scopes:       scopes,
    }, nil
}
