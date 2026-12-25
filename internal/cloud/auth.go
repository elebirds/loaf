package cloud

import (
    "bytes"
    "context"
    "crypto/rand"
    "encoding/hex"
    "encoding/json"
    "errors"
    "io"
    "io/fs"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

// SecretStore is the side-effect boundary consumed by authentication.
// The selected implementation must not silently change storage or leak secrets.
type SecretStore interface {
    Get(context.Context, string) (string, error)
    Set(context.Context, string, string) error
    Delete(context.Context, string) error
}

// LoginInput contains transient credentials. Digest is AutoDL's replayable SHA-1
// password equivalent, not a salted local password verifier.
type LoginInput struct {
    Username  string `json:"username"`
    PhoneArea string `json:"phone_area"`
    Password  []byte `json:"-"`
    Digest    string `json:"-"`
    Code      string `json:"-"`
    DeviceID  string `json:"-"`
}

// Session is never directly serialized to the vault; public JSON omits secrets.
type Session struct {
    Identity  Identity `json:"identity"`
    Username  string   `json:"username"`
    PhoneArea string   `json:"phone_area"`
    DeviceID  string   `json:"-"`
    Token     string   `json:"-"`
    Digest    string   `json:"-"`
    Standard  bool     `json:"standard"`
    Pro       *bool    `json:"pro,omitempty"`
}

// OAuthToken holds transient OAuth2 credentials for providers such as Colab.
// It is never serialized to TOML or public JSON output.
type OAuthToken struct {
    Provider     string    `json:"provider"`
    Identity     Identity  `json:"identity"`
    ClientID     string    `json:"-"`
    ClientSecret string    `json:"-"`
    AccessToken  string    `json:"-"`
    RefreshToken string    `json:"-"`
    ExpiresAt    time.Time `json:"expires_at,omitempty"`
    Scopes       []string  `json:"scopes,omitempty"`
}

// OAuthLoginInput carries explicit non-secret options for an OAuth2 login.
type OAuthLoginInput struct {
    Provider        string
    Product         string
    QuotaProject    string
    OAuthClientFile string
    FromColabCLI    bool
    NoBrowser       bool
    PromptCode      func(context.Context, string) (string, error)
    NotifyURL       func(string)
}

// Authentication composes provider authenticators and two explicit secret stores.
// Account persistence remains the caller's concrete config store, not a Repository.
type Authentication struct {
    Authenticate      func(context.Context, LoginInput) (Session, error)
    AuthenticateOAuth func(context.Context, OAuthLoginInput) (OAuthToken, error)
    Keyring           SecretStore
    Files             SecretStore
}

// LoginOptions selects persistence without changing the authentication protocol.
type LoginOptions struct {
    Store    string
    Replace  bool
    Remember bool
}

func (a *Authentication) store(name string) (SecretStore, error) {
    var s SecretStore
    switch name {
    case "keyring":
        s = a.Keyring
    case "file":
        s = a.Files
    }
    if s == nil {
        return nil, &APIError{Code: "CREDENTIAL_STORE_UNAVAILABLE"}
    }
    return s, nil
}

func credentialError(err error) error {
    if err == nil {
        return nil
    }
    if errors.Is(err, fs.ErrNotExist) {
        return &APIError{Code: "AUTH_REQUIRED"}
    }
    if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
        return err
    }
    return &APIError{Code: "CREDENTIAL_STORE_UNAVAILABLE"}
}

// loginFailure adds only fixed diagnostic labels, never a storage/provider
// diagnostic string. Existing configuration error codes keep their exit policy.
func loginFailure(err error, stage, code string) error {
    var api *APIError
    if errors.As(err, &api) {
        copy := *api
        if copy.AuthStage == "" {
            copy.AuthStage = stage
        }
        return &copy
    }
    var f *fault.Error
    if errors.As(err, &f) {
        copy := *f
        copy.Params = map[string]any{}
        for key, value := range f.Params {
            copy.Params[key] = value
        }
        copy.Params["AuthStage"], copy.Params["ProviderCode"], copy.Params["HTTPStatus"] = stage, code, 0
        copy.Hint = "cloud_login_diagnostic"
        return &copy
    }
    if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
        return err
    }
    return &APIError{Code: code, AuthStage: stage}
}

type sessionRecord struct {
    Version   int      `json:"format_version"`
    Identity  Identity `json:"identity"`
    Username  string   `json:"username"`
    PhoneArea string   `json:"phone_area"`
    DeviceID  string   `json:"device_id"`
    Token     string   `json:"token"`
    Digest    string   `json:"password_sha1,omitempty"`
    Standard  bool     `json:"standard"`
    Pro       *bool    `json:"pro,omitempty"`
}

type oauthRecord struct {
    Version      int       `json:"format_version"`
    Provider     string    `json:"provider"`
    Identity     Identity  `json:"identity"`
    ClientID     string    `json:"client_id"`
    ClientSecret string    `json:"client_secret,omitempty"`
    AccessToken  string    `json:"access_token"`
    RefreshToken string    `json:"refresh_token"`
    ExpiresAt    time.Time `json:"expires_at,omitempty"`
    Scopes       []string  `json:"scopes,omitempty"`
}

// NewCredentialKey returns an opaque private-vault key, not an account alias.
func NewCredentialKey() (string, error) {
    var b [12]byte
    if _, err := rand.Read(b[:]); err != nil {
        return "", err
    }
    return "s_" + hex.EncodeToString(b[:]), nil
}

// Read refuses unknown records and identity changes without mutating the vault.
func (a *Authentication) Read(ctx context.Context, ref CredentialRef) (Session, error) {
    var s Session
    if ref.Validate() != nil || ref.Key == "" {
        return s, &APIError{Code: "CREDENTIAL_STORE_UNAVAILABLE"}
    }
    store, err := a.store(ref.Store)
    if err != nil {
        return s, err
    }
    data, err := store.Get(ctx, ref.Key)
    if err != nil {
        return s, credentialError(err)
    }
    var r sessionRecord
    d := json.NewDecoder(bytes.NewBufferString(data))
    d.DisallowUnknownFields()
    if len(data) > 16*1024 || d.Decode(&r) != nil || d.Decode(new(any)) != io.EOF || r.Version != 1 || r.Identity != ref.Identity || r.Token == "" || strings.ContainsAny(r.Token, "\r\n\x00") || r.Username == "" || strings.ContainsAny(r.Username, "\r\n\x00") || (r.Digest != "" && !validDigest(r.Digest)) {
        return s, &APIError{Code: "INVALID_CREDENTIAL_RECORD"}
    }
    return Session{Identity: r.Identity, Username: r.Username, PhoneArea: r.PhoneArea, DeviceID: r.DeviceID, Token: r.Token, Digest: r.Digest, Standard: r.Standard, Pro: r.Pro}, nil
}

func validDigest(s string) bool {
    b, err := hex.DecodeString(s)
    return err == nil && len(b) == 20 && s == strings.ToLower(s)
}

// UpdateSession persists a refreshed session token for an existing saved record
// without changing its key, store, principal identity, or digest preference.
func (a *Authentication) UpdateSession(ctx context.Context, account Account, s Session) error {
    if account.Credential.Mode != "session" || account.Credential.Key == "" || account.Credential.Identity != s.Identity {
        return &APIError{Code: "INVALID_CREDENTIAL_RECORD"}
    }
    _, err := a.Save(ctx, s, &account, account.Credential.Store, s.Digest != "")
    return err
}

// Save stores only a verified session and optionally the protocol digest. A new
// principal always gets a new key; callers choose whether to replace an alias.
func (a *Authentication) Save(ctx context.Context, s Session, previous *Account, source string, remember bool) (Account, error) {
    out := Account{Provider: "autodl", DefaultProduct: "standard"}
    if previous != nil {
        out = *previous
    }
    store, err := a.store(source)
    if err != nil {
        return Account{}, err
    }
    key := ""
    if previous != nil && previous.Credential.Mode == "session" && previous.Credential.Identity == s.Identity && previous.Credential.Store == source {
        key = previous.Credential.Key
        if key != "" {
            if _, err := a.Read(ctx, previous.Credential); err != nil {
                var api *APIError
                if !errors.As(err, &api) || api.Code != "AUTH_REQUIRED" {
                    return Account{}, err
                }
            }
        }
    }
    if key == "" {
        var err error
        key, err = NewCredentialKey()
        if err != nil {
            return Account{}, err
        }
    }
    out.Credential = CredentialRef{Mode: "session", Key: key, Store: source, Identity: s.Identity}
    if out.Validate() != nil || s.Username == "" || len(s.Username) > 512 || strings.ContainsAny(s.Username+s.PhoneArea+s.DeviceID, "\r\n\x00") || s.Token == "" || strings.ContainsAny(s.Token, "\r\n\x00") {
        return Account{}, &APIError{Code: "INVALID_CREDENTIAL_RECORD"}
    }
    digest := ""
    if remember {
        digest = s.Digest
        if !validDigest(digest) {
            return Account{}, &APIError{Code: "INVALID_CREDENTIAL_RECORD"}
        }
    }
    r := sessionRecord{Version: 1, Identity: s.Identity, Username: s.Username, PhoneArea: s.PhoneArea, DeviceID: s.DeviceID, Token: s.Token, Digest: digest, Standard: s.Standard, Pro: s.Pro}
    data, err := json.Marshal(r)
    if err != nil {
        return Account{}, err
    }
    if err := store.Set(ctx, key, string(data)); err != nil {
        return Account{}, credentialError(err)
    }
    return out, nil
}

// SignIn leaves existing credentials untouched on failed authentication or an
// unauthorized principal change. The caller atomically publishes the reference.
func (a *Authentication) SignIn(ctx context.Context, in LoginInput, previous *Account, options LoginOptions, persist func(Account) error) (Account, Session, error) {
    if a.Authenticate == nil || !ValidCredentialStore(options.Store) {
        return Account{}, Session{}, &APIError{Code: "CREDENTIAL_STORE_UNAVAILABLE"}
    }
    if _, err := a.store(options.Store); err != nil {
        return Account{}, Session{}, err
    }
    session, err := a.Authenticate(ctx, in)
    if err != nil {
        return Account{}, Session{}, loginFailure(err, "password", "AUTHENTICATION_FAILED")
    }
    if previous != nil && previous.Credential.Identity != session.Identity && !options.Replace {
        return Account{}, Session{}, &APIError{Code: "IDENTITY_MISMATCH"}
    }
    account, err := a.Save(ctx, session, previous, options.Store, options.Remember)
    if err != nil {
        return Account{}, Session{}, loginFailure(err, "storage", "CREDENTIAL_STORE_UNAVAILABLE")
    }
    if err := persist(account); err != nil {
        if previous == nil || previous.Credential.Key != account.Credential.Key || previous.Credential.Store != account.Credential.Store {
            cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
            _ = a.Forget(cleanup, account.Credential)
            cancel()
        }
        return Account{}, Session{}, loginFailure(err, "settings", "ACCOUNT_SAVE_FAILED")
    }
    return account, session, nil
}

// Forget clears only this explicitly selected stored session, not other accounts
// or platform sessions. Bound runs retain references and now need re-login.
func (a *Authentication) Forget(ctx context.Context, ref CredentialRef) error {
    if ref.Key == "" || ref.Validate() != nil {
        return fault.New("BAD_CONFIG", "cloud_saved_login_required", nil)
    }
    store, err := a.store(ref.Store)
    if err != nil {
        return err
    }
    err = store.Delete(ctx, ref.Key)
    if errors.Is(err, fs.ErrNotExist) {
        return nil
    }
    return credentialError(err)
}

func validOAuthRecord(r oauthRecord, ref CredentialRef) bool {
    if r.Version != 2 || !ValidProvider(r.Provider) || r.Identity != ref.Identity {
        return false
    }
    if r.ClientID == "" || r.AccessToken == "" || r.RefreshToken == "" {
        return false
    }
    for _, s := range []string{r.ClientID, r.ClientSecret, r.AccessToken, r.RefreshToken} {
        if strings.ContainsAny(s, "\r\n\x00") {
            return false
        }
    }
    return true
}

// ReadOAuth loads a saved OAuth2 credential record without mutating the vault.
func (a *Authentication) ReadOAuth(ctx context.Context, ref CredentialRef) (OAuthToken, error) {
    var out OAuthToken
    if ref.Mode != "oauth2" || ref.Validate() != nil || ref.Key == "" {
        return out, &APIError{Code: "CREDENTIAL_STORE_UNAVAILABLE"}
    }
    store, err := a.store(ref.Store)
    if err != nil {
        return out, err
    }
    data, err := store.Get(ctx, ref.Key)
    if err != nil {
        return out, credentialError(err)
    }
    var r oauthRecord
    d := json.NewDecoder(bytes.NewBufferString(data))
    d.DisallowUnknownFields()
    if len(data) > 16*1024 || d.Decode(&r) != nil || d.Decode(new(any)) != io.EOF || !validOAuthRecord(r, ref) {
        return out, &APIError{Code: "INVALID_CREDENTIAL_RECORD"}
    }
    return OAuthToken{
        Provider:     r.Provider,
        Identity:     r.Identity,
        ClientID:     r.ClientID,
        ClientSecret: r.ClientSecret,
        AccessToken:  r.AccessToken,
        RefreshToken: r.RefreshToken,
        ExpiresAt:    r.ExpiresAt,
        Scopes:       append([]string{}, r.Scopes...),
    }, nil
}

// UpdateOAuth persists a refreshed OAuth2 access token for an existing saved record
// without changing its key, store, provider, or principal identity.
func (a *Authentication) UpdateOAuth(ctx context.Context, account Account, tok OAuthToken) error {
    if account.Credential.Mode != "oauth2" || account.Credential.Key == "" || account.Credential.Identity != tok.Identity || account.Provider != tok.Provider {
        return &APIError{Code: "INVALID_CREDENTIAL_RECORD"}
    }
    _, err := a.SaveOAuth(ctx, tok, &account, account.Credential.Store, account.DefaultProduct, account.QuotaProject)
    return err
}

// SaveOAuth stores a verified OAuth2 credential in the selected secret store.
func (a *Authentication) SaveOAuth(ctx context.Context, tok OAuthToken, previous *Account, source, defaultProduct, quotaProject string) (Account, error) {
    out := Account{Provider: tok.Provider, DefaultProduct: defaultProduct, QuotaProject: quotaProject}
    if previous != nil {
        out = *previous
        out.Provider = tok.Provider
        if defaultProduct != "" {
            out.DefaultProduct = defaultProduct
        }
        if quotaProject != "" {
            out.QuotaProject = quotaProject
        }
    }
    store, err := a.store(source)
    if err != nil {
        return Account{}, err
    }
    key := ""
    if previous != nil && previous.Provider == tok.Provider && previous.Credential.Mode == "oauth2" && previous.Credential.Identity == tok.Identity && previous.Credential.Store == source {
        key = previous.Credential.Key
        if key != "" {
            if _, err := a.ReadOAuth(ctx, previous.Credential); err != nil {
                var api *APIError
                if !errors.As(err, &api) || api.Code != "AUTH_REQUIRED" {
                    return Account{}, err
                }
            }
        }
    }
    if key == "" {
        var err error
        key, err = NewCredentialKey()
        if err != nil {
            return Account{}, err
        }
    }
    out.Credential = CredentialRef{Mode: "oauth2", Key: key, Store: source, Identity: tok.Identity}
    r := oauthRecord{
        Version:      2,
        Provider:     tok.Provider,
        Identity:     tok.Identity,
        ClientID:     tok.ClientID,
        ClientSecret: tok.ClientSecret,
        AccessToken:  tok.AccessToken,
        RefreshToken: tok.RefreshToken,
        ExpiresAt:    tok.ExpiresAt.UTC(),
        Scopes:       append([]string{}, tok.Scopes...),
    }
    if out.Validate() != nil || !validOAuthRecord(r, out.Credential) {
        return Account{}, &APIError{Code: "INVALID_CREDENTIAL_RECORD"}
    }
    data, err := json.Marshal(r)
    if err != nil {
        return Account{}, err
    }
    if err := store.Set(ctx, key, string(data)); err != nil {
        return Account{}, credentialError(err)
    }
    return out, nil
}

// SignInOAuth authenticates via OAuth2, persists secrets in the chosen store,
// and publishes the public account reference atomically.
func (a *Authentication) SignInOAuth(ctx context.Context, in OAuthLoginInput, previous *Account, options LoginOptions, persist func(Account) error) (Account, OAuthToken, error) {
    if a.AuthenticateOAuth == nil || !ValidCredentialStore(options.Store) {
        return Account{}, OAuthToken{}, &APIError{Code: "CREDENTIAL_STORE_UNAVAILABLE"}
    }
    if _, err := a.store(options.Store); err != nil {
        return Account{}, OAuthToken{}, err
    }
    tok, err := a.AuthenticateOAuth(ctx, in)
    if err != nil {
        return Account{}, OAuthToken{}, loginFailure(err, "oauth2", "AUTHENTICATION_FAILED")
    }
    if previous != nil && (previous.Provider != tok.Provider || previous.Credential.Identity != tok.Identity) && !options.Replace {
        return Account{}, OAuthToken{}, &APIError{Code: "IDENTITY_MISMATCH"}
    }
    defaultProduct := in.Product
    if defaultProduct == "" {
        if previous != nil && previous.Provider == tok.Provider && ValidProductFor(tok.Provider, previous.DefaultProduct) {
            defaultProduct = previous.DefaultProduct
        } else if in.QuotaProject != "" {
            defaultProduct = "api"
        } else {
            defaultProduct = "tun"
        }
    }
    account, err := a.SaveOAuth(ctx, tok, previous, options.Store, defaultProduct, in.QuotaProject)
    if err != nil {
        return Account{}, OAuthToken{}, loginFailure(err, "storage", "CREDENTIAL_STORE_UNAVAILABLE")
    }
    if err := persist(account); err != nil {
        if previous == nil || previous.Credential.Key != account.Credential.Key || previous.Credential.Store != account.Credential.Store {
            cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
            _ = a.Forget(cleanup, account.Credential)
            cancel()
        }
        return Account{}, OAuthToken{}, loginFailure(err, "settings", "ACCOUNT_SAVE_FAILED")
    }
    return account, tok, nil
}
