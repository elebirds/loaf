package cloud

import (
    "context"
    "errors"
    "io/fs"
    "path/filepath"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

type fakeColabProvider struct {
    createFn    func(context.Context, Plan, string, func(string) error) (Ref, error)
    checkOpFn   func(context.Context, string) (OperationStatus, error)
    infoFn      func(context.Context) (AccountInfo, error)
    keepAliveFn func(context.Context, Ref) (KeepAliveResult, error)
    releaseFn   func(context.Context, Ref) error
    getFn       func(context.Context, Ref) (Instance, error)
}

func (f *fakeColabProvider) List(context.Context, int) (Page, error) { return Page{}, nil }
func (f *fakeColabProvider) Get(ctx context.Context, ref Ref) (Instance, error) {
    if f.getFn != nil {
        return f.getFn(ctx, ref)
    }
    return Instance{Ref: ref, Status: "running", NativeStatus: "RUNNING"}, nil
}
func (f *fakeColabProvider) Connection(context.Context, Ref) (Connection, error) {
    return Connection{}, &APIError{Code: "UNSUPPORTED_CAPABILITY"}
}
func (f *fakeColabProvider) Create(context.Context, Plan, *Offer) (Ref, error) {
    return Ref{}, &APIError{Code: "UNSUPPORTED_CAPABILITY"}
}
func (f *fakeColabProvider) Start(context.Context, Ref) error {
    return &APIError{Code: "UNSUPPORTED_CAPABILITY"}
}
func (f *fakeColabProvider) Stop(context.Context, Ref) error {
    return &APIError{Code: "UNSUPPORTED_CAPABILITY"}
}
func (f *fakeColabProvider) MinPollInterval() time.Duration     { return 30 * time.Second }
func (f *fakeColabProvider) DefaultPollInterval() time.Duration { return 60 * time.Second }
func (f *fakeColabProvider) MaxPollBackoff() time.Duration      { return 10 * time.Minute }
func (f *fakeColabProvider) CreateDirect(ctx context.Context, plan Plan, reqID string, onOp func(string) error) (Ref, error) {
    return f.createFn(ctx, plan, reqID, onOp)
}
func (f *fakeColabProvider) CheckOperation(ctx context.Context, op string) (OperationStatus, error) {
    return f.checkOpFn(ctx, op)
}
func (f *fakeColabProvider) AccountInfo(ctx context.Context) (AccountInfo, error) {
    return f.infoFn(ctx)
}
func (f *fakeColabProvider) KeepAlive(ctx context.Context, ref Ref) (KeepAliveResult, error) {
    return f.keepAliveFn(ctx, ref)
}
func (f *fakeColabProvider) Release(ctx context.Context, ref Ref) error {
    if f.releaseFn != nil {
        return f.releaseFn(ctx, ref)
    }
    return nil
}

type memSecretStore struct{ data map[string]string }

func (m *memSecretStore) Get(_ context.Context, k string) (string, error) {
    v, ok := m.data[k]
    if !ok {
        return "", fs.ErrNotExist
    }
    return v, nil
}
func (m *memSecretStore) Set(_ context.Context, k, v string) error {
    if m.data == nil {
        m.data = map[string]string{}
    }
    m.data[k] = v
    return nil
}
func (m *memSecretStore) Delete(_ context.Context, k string) error {
    delete(m.data, k)
    return nil
}

func TestColabAccountAndSettingsValidation(t *testing.T) {
    oauthAcc := Account{
        Provider:       "colab",
        DefaultProduct: "tun",
        Credential: CredentialRef{
            Mode:     "oauth2",
            Key:      "s_0123456789abcdef01234567",
            Store:    "file",
            Identity: Identity{Kind: "google", ID: "10987654321", Username: "ultra@example.com"},
        },
    }
    if err := oauthAcc.Validate(); err != nil {
        t.Fatalf("valid colab oauth2 account rejected: %v", err)
    }
    adcAcc := Account{
        Provider:       "colab",
        DefaultProduct: "api",
        QuotaProject:   "my-colab-proj-1",
        Credential:     CredentialRef{Mode: "adc"},
    }
    if err := adcAcc.Validate(); err != nil {
        t.Fatalf("valid colab adc account rejected: %v", err)
    }
    badProduct := adcAcc
    badProduct.DefaultProduct = "standard"
    if badProduct.Validate() == nil {
        t.Fatalf("expected cross-provider product to fail validation")
    }
    badMode := adcAcc
    badMode.Credential = CredentialRef{Mode: "session", Env: "TOK"}
    if badMode.Validate() == nil {
        t.Fatalf("expected autodl session mode on colab account to fail")
    }

    // AutoDL CNY safety ceiling must not poison Colab plans, while safety min_ccu_balance enforces a floor.
    minSafety := 50.0
    lowUser := 10.0
    prod := "tun"
    plan, err := Resolve(
        Ceiling{MaxComputeHourlyPrice: "3.00", Currency: "CNY", MinCCUBalance: &minSafety},
        Profile{Product: &prod, Pool: []string{"H100", "G4", "A100"}, Colab: ColabProfile{MinCCUBalance: &lowUser}},
    )
    if err != nil {
        t.Fatalf("Resolve colab plan failed: %v", err)
    }
    if plan.PollInterval != "60s" {
        t.Fatalf("PollInterval = %q, want 60s", plan.PollInterval)
    }
    if plan.Requirements.MaxComputeHourlyPrice != nil {
        t.Fatalf("AutoDL CNY safety ceiling leaked into Colab plan")
    }
    if plan.Colab.MinCCUBalance == nil || *plan.Colab.MinCCUBalance != 50.0 {
        t.Fatalf("safety min_ccu_balance floor not enforced: %+v", plan.Colab.MinCCUBalance)
    }
    if err := ValidateAcquisition(plan, "oauth2"); err != nil {
        t.Fatalf("ValidateAcquisition colab failed: %v", err)
    }

    fastPoll := "5s"
    if _, err := Resolve(Ceiling{}, Profile{Product: &prod, GPUModels: []string{"A100"}, PollInterval: &fastPoll}); err == nil {
        t.Fatalf("expected sub-30s colab poll interval to be rejected")
    }
}

func TestColabOAuthCredentialRoundTrip(t *testing.T) {
    store := &memSecretStore{}
    auth := &Authentication{
        Files: store,
        AuthenticateOAuth: func(context.Context, OAuthLoginInput) (OAuthToken, error) {
            return OAuthToken{
                Provider:     "colab",
                Identity:     Identity{Kind: "google", ID: "123456", Username: "u@example.com"},
                ClientID:     "client-id.apps.googleusercontent.com",
                ClientSecret: "secret-val",
                AccessToken:  "ya29.initial",
                RefreshToken: "1//refresh",
                ExpiresAt:    time.Now().Add(time.Hour).UTC().Truncate(time.Second),
                Scopes:       []string{"openid", "https://www.googleapis.com/auth/colaboratory"},
            }, nil
        },
    }
    var persisted Account
    acc, tok, err := auth.SignInOAuth(context.Background(), OAuthLoginInput{
        Provider:     "colab",
        QuotaProject: "my-proj-1",
    }, nil, LoginOptions{Store: "file"}, func(a Account) error {
        persisted = a
        return nil
    })
    if err != nil {
        t.Fatalf("SignInOAuth failed: %v", err)
    }
    if acc.DefaultProduct != "api" || persisted.DefaultProduct != "api" {
        t.Fatalf("DefaultProduct = %q, want api when quota_project set", acc.DefaultProduct)
    }
    loaded, err := auth.ReadOAuth(context.Background(), acc.Credential)
    if err != nil {
        t.Fatalf("ReadOAuth failed: %v", err)
    }
    if loaded.AccessToken != tok.AccessToken || loaded.RefreshToken != tok.RefreshToken {
        t.Fatalf("loaded token mismatch")
    }
    loaded.AccessToken = "ya29.refreshed"
    if err := auth.UpdateOAuth(context.Background(), acc, loaded); err != nil {
        t.Fatalf("UpdateOAuth failed: %v", err)
    }
    again, err := auth.ReadOAuth(context.Background(), acc.Credential)
    if err != nil || again.AccessToken != "ya29.refreshed" {
        t.Fatalf("refreshed token not persisted: err=%v tok=%q", err, again.AccessToken)
    }
}

func TestColabDirectAcquirePoolFallbackAndCircuitBreakers(t *testing.T) {
    var tried []string
    var waits []time.Duration
    fp := &fakeColabProvider{
        createFn: func(_ context.Context, p Plan, reqID string, _ func(string) error) (Ref, error) {
            if reqID == "" {
                t.Fatalf("missing request ID")
            }
            model := p.Requirements.GPUModels[0]
            tried = append(tried, model)
            if model == "H100" {
                return Ref{}, &APIError{Code: "NO_STOCK", HTTPStatus: 503, NoStock: true}
            }
            return Ref{Provider: "colab", Product: "tun", Account: "ultra", ID: "m-s-abc123"}, nil
        },
    }
    svc := &Service{
        Open:     func(context.Context, string, Account, string) (Provider, error) { return fp, nil },
        Receipts: Receipts{Dir: filepath.Join(t.TempDir(), "cloud")},
        Wait: func(_ context.Context, d time.Duration) error {
            waits = append(waits, d)
            return nil
        },
    }
    acc := Account{Provider: "colab", DefaultProduct: "tun", Credential: CredentialRef{Mode: "adc"}}
    prod := "tun"
    plan, err := Resolve(Ceiling{}, Profile{Product: &prod, Pool: []string{"H100", "G4"}})
    if err != nil {
        t.Fatalf("Resolve failed: %v", err)
    }
    receipt, err := svc.Acquire(context.Background(), AcquireInput{
        Account: "ultra", Settings: acc, Target: "gpu", RemoteBase: "/content/loaf/projects", Plan: plan, Limit: 100,
    }, nil)
    if err != nil {
        t.Fatalf("Acquire failed: %v", err)
    }
    if len(tried) != 2 || tried[0] != "H100" || tried[1] != "G4" {
        t.Fatalf("tried = %v, want [H100 G4]", tried)
    }
    if receipt.Instance == nil || receipt.Instance.ID != "m-s-abc123" {
        t.Fatalf("unexpected instance: %+v", receipt.Instance)
    }
    if len(waits) != 1 || waits[0] != 3*time.Second {
        t.Fatalf("expected 3s inter-tier pause, got %v", waits)
    }

    // Fatal ACCOUNT_RESTRICTED (outcome=5) must stop immediately without retrying remaining pool tiers.
    tried = nil
    fp.createFn = func(_ context.Context, p Plan, _ string, _ func(string) error) (Ref, error) {
        tried = append(tried, p.Requirements.GPUModels[0])
        return Ref{}, &APIError{Code: "ACCOUNT_RESTRICTED", HTTPStatus: 503}
    }
    waitDur := "10m"
    plan2, _ := Resolve(Ceiling{}, Profile{Product: &prod, Pool: []string{"H100", "G4"}, WaitTimeout: &waitDur})
    _, err = svc.Acquire(context.Background(), AcquireInput{
        Account: "ultra", Settings: acc, Target: "gpu2", RemoteBase: "/content/loaf/projects", Plan: plan2, Limit: 100,
    }, nil)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "CLOUD_ACCOUNT_RESTRICTED" {
        t.Fatalf("got err=%v, want CLOUD_ACCOUNT_RESTRICTED", err)
    }
    if len(tried) != 1 {
        t.Fatalf("ACCOUNT_RESTRICTED must not retry other models, tried=%v", tried)
    }
}

func TestColabMinCCUBalanceGuardAndLROReconcile(t *testing.T) {
    balance := 12.5
    minCCU := 50.0
    calledCreate := false
    fp := &fakeColabProvider{
        infoFn: func(context.Context) (AccountInfo, error) {
            return AccountInfo{Provider: "colab", ComputeUnitsBalance: &balance}, nil
        },
        createFn: func(context.Context, Plan, string, func(string) error) (Ref, error) {
            calledCreate = true
            return Ref{}, nil
        },
    }
    svc := &Service{
        Open:     func(context.Context, string, Account, string) (Provider, error) { return fp, nil },
        Receipts: Receipts{Dir: filepath.Join(t.TempDir(), "cloud")},
    }
    acc := Account{Provider: "colab", DefaultProduct: "api", QuotaProject: "my-proj-1", Credential: CredentialRef{Mode: "adc"}}
    prod := "api"
    plan, _ := Resolve(Ceiling{}, Profile{Product: &prod, GPUModels: []string{"A100"}, Colab: ColabProfile{MinCCUBalance: &minCCU}})
    _, err := svc.Acquire(context.Background(), AcquireInput{
        Account: "ultra", Settings: acc, Target: "gpu", RemoteBase: "/content/loaf/projects", Plan: plan, Limit: 100,
    }, nil)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "CLOUD_QUOTA_EXCEEDED" || calledCreate {
        t.Fatalf("expected pre-mutation CLOUD_QUOTA_EXCEEDED without CreateDirect, err=%v called=%v", err, calledCreate)
    }

    // LRO operation persistence + deterministic Reconcile via OperationReconciler.
    balance = 500.0
    fp.createFn = func(_ context.Context, _ Plan, _ string, onOp func(string) error) (Ref, error) {
        if err := onOp("operations/op-xyz-99"); err != nil {
            return Ref{}, err
        }
        return Ref{}, &APIError{Code: "UNCONFIRMED", Unconfirmed: true}
    }
    rec, err := svc.Acquire(context.Background(), AcquireInput{
        Account: "ultra", Settings: acc, Target: "gpu", RemoteBase: "/content/loaf/projects", Plan: plan, Limit: 100,
    }, nil)
    if !errors.As(err, &f) || f.Code != "CLOUD_UNCONFIRMED" {
        t.Fatalf("expected CLOUD_UNCONFIRMED, got %v", err)
    }
    if rec.OperationID != "operations/op-xyz-99" {
        t.Fatalf("OperationID = %q, want operations/op-xyz-99", rec.OperationID)
    }
    fp.checkOpFn = func(_ context.Context, op string) (OperationStatus, error) {
        if op != "operations/op-xyz-99" {
            t.Fatalf("unexpected op %q", op)
        }
        ref := Ref{Provider: "colab", Product: "api", Account: "ultra", ID: "rt-777"}
        return OperationStatus{Done: true, Instance: &ref}, nil
    }
    reconciled, err := svc.Reconcile(context.Background(), rec.ID, "", false)
    if err != nil {
        t.Fatalf("Reconcile via LRO failed: %v", err)
    }
    if reconciled.Status != "created" || reconciled.Instance == nil || reconciled.Instance.ID != "rt-777" {
        t.Fatalf("unexpected reconciled receipt: %+v", reconciled)
    }
}

func TestColabKeepAliveAndReleaseOnExit(t *testing.T) {
    pings := 0
    released := false
    fp := &fakeColabProvider{
        keepAliveFn: func(context.Context, Ref) (KeepAliveResult, error) {
            pings++
            return KeepAliveResult{TunnelPinged: true, ObservedAt: time.Now().UTC()}, nil
        },
        releaseFn: func(context.Context, Ref) error {
            released = true
            return nil
        },
    }
    ctx, cancel := context.WithCancel(context.Background())
    svc := &Service{
        Open:     func(context.Context, string, Account, string) (Provider, error) { return fp, nil },
        Receipts: Receipts{Dir: filepath.Join(t.TempDir(), "cloud")},
        Wait: func(_ context.Context, _ time.Duration) error {
            if pings >= 2 {
                cancel()
                return context.Canceled
            }
            return nil
        },
    }
    b := Binding{
        Ref:      Ref{Provider: "colab", Product: "tun", Account: "ultra", ID: "m-s-live1"},
        Settings: Account{Provider: "colab", DefaultProduct: "tun", Credential: CredentialRef{Mode: "adc"}},
    }
    summary, err := svc.KeepAlive(ctx, KeepAliveInput{
        Binding: b, Duration: 30 * time.Minute, Interval: 4 * time.Minute, ReleaseOnExit: true,
    })
    if !errors.Is(err, context.Canceled) {
        t.Fatalf("expected context.Canceled, got %v", err)
    }
    if summary.Pings != 2 || summary.Reason != "canceled" || !released || summary.ReleaseReceipt == nil {
        t.Fatalf("unexpected summary: %+v released=%v", summary, released)
    }
}
