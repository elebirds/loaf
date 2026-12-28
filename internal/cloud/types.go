// Package cloud coordinates explicit compute acquisition, independently of SSH
// experiment execution and of any particular platform's HTTP API.
package cloud

import (
    "context"
    "errors"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

// Identity is the authenticated platform principal, independently of the compute
// product. An empty identity is allowed for explicitly supplied environment
// credentials whose principal has not yet been verified by a login operation.
type Identity struct {
    Kind     string `toml:"kind,omitempty" json:"kind,omitempty"`
    ID       string `toml:"id,omitempty" json:"id,omitempty"`
    Username string `toml:"username,omitempty" json:"username,omitempty"`
}

// CredentialRef names a session or developer credential, never its secret value.
// Exactly one of Env and Key is set. Store selects the key's storage location;
// those credentials must carry the verified identity obtained during login.
type CredentialRef struct {
    Mode     string   `toml:"mode" json:"mode"`
    Env      string   `toml:"env,omitempty" json:"env,omitempty"`
    Key      string   `toml:"key,omitempty" json:"key,omitempty"`
    Store    string   `toml:"store,omitempty" json:"store,omitempty"`
    Identity Identity `toml:"identity,omitempty" json:"identity,omitempty"`
}

// Account is a user-owned connection preference. DefaultProduct is only a
// default: each resource reference freezes its own selected product.
type Account struct {
    Provider       string        `toml:"provider" json:"provider"`
    DefaultProduct string        `toml:"default_product" json:"default_product"`
    Credential     CredentialRef `toml:"credential" json:"credential"`
    AppVersion     string        `toml:"app_version,omitempty" json:"app_version,omitempty"`
    QuotaProject   string        `toml:"quota_project,omitempty" json:"quota_project,omitempty"`
}

// OpenProvider composes a product adapter using the saved account's credential.
// Context also bounds credential-store access; it does not permit API fallback.
type OpenProvider func(context.Context, string, Account, string) (Provider, error)

// Ref identifies one immutable resource, not a movable target alias.
type Ref struct {
    Provider string `json:"provider" toml:"provider"`
    Product  string `json:"product" toml:"product"`
    Account  string `json:"account" toml:"account"`
    ID       string `json:"id" toml:"id"`
}

// Binding freezes the instance and credential reference in target/run locators.
// Updating or removing an alias cannot redirect previously submitted runs.
type Binding struct {
    Ref      Ref     `json:"instance" toml:"instance"`
    Settings Account `json:"account_settings" toml:"account_settings"`
}

// Instance is a public, deliberately allowlisted observation.
type Instance struct {
    Aliases                  []string       `json:"aliases,omitempty"`
    Ref                      Ref            `json:"instance"`
    Name                     string         `json:"name,omitempty"`
    Status                   string         `json:"status"`
    NativeStatus             string         `json:"native_status"`
    Region                   string         `json:"region,omitempty"`
    GPUModel                 string         `json:"gpu_model,omitempty"`
    GPUCount                 int            `json:"gpu_count,omitempty"`
    HourlyPrice              *Money         `json:"hourly_price,omitempty"`
    PayMode                  string         `json:"pay_mode,omitempty"`
    IdleGPUs                 *int           `json:"idle_gpus,omitempty"`
    TotalGPUs                *int           `json:"total_gpus,omitempty"`
    StartMode                string         `json:"start_mode,omitempty"`
    PaidDataDiskGB           *int           `json:"paid_data_disk_gb,omitempty"`
    DataDiskGB               *int           `json:"data_disk_gb,omitempty"`
    ExpandableGB             *int           `json:"expandable_data_disk_gb,omitempty"`
    StorageDailyPrice        *Money         `json:"storage_daily_price,omitempty"`
    ShutdownKnown            bool           `json:"shutdown_known,omitempty"`
    ShutdownAt               *time.Time     `json:"shutdown_at,omitempty"`
    ShutdownRemainingSeconds *int64         `json:"shutdown_remaining_seconds,omitempty"`
    EstimatedComputeCost     *Money         `json:"estimated_compute_cost,omitempty"`
    StartedAt                *time.Time     `json:"started_at,omitempty"`
    ReleaseAt                *time.Time     `json:"release_at,omitempty"`
    ReleaseSoon              bool           `json:"release_soon,omitempty"`
    RetiringSoon             bool           `json:"retiring_soon,omitempty"`
    ReleaseEstimated         bool           `json:"release_estimated,omitempty"`
    RentDeadline             *time.Time     `json:"rent_deadline,omitempty"`
    NoGPU                    bool           `json:"no_gpu,omitempty"`
    CloneDataStatus          string         `json:"clone_data_status,omitempty"`
    AcceleratorVariant       string         `json:"accelerator_variant,omitempty"`
    MachineShape             string         `json:"machine_shape,omitempty"`
    ProxyURL                 string         `json:"proxy_url,omitempty"`
    ProxyExpiresAt           *time.Time     `json:"proxy_expires_at,omitempty"`
    Kernels                  *KernelSummary `json:"kernels,omitempty"`
    ObservedAt               time.Time      `json:"observed_at"`
}

// ProxyConnection holds transient HTTPS proxy material for non-SSH runtimes.
// JSON serialization redacts the token; only explicit credentials reveal may show it.
type ProxyConnection struct {
    URL       string     `json:"url"`
    Token     string     `json:"-"`
    ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// KernelSummary reports read-only Jupyter kernel activity on a managed runtime.
type KernelSummary struct {
    Count        int        `json:"count"`
    BusyCount    int        `json:"busy_count"`
    Connections  int        `json:"connections"`
    LastActivity *time.Time `json:"last_activity,omitempty"`
}

// KeepAliveResult summarizes one explicit foreground keep-alive cycle.
type KeepAliveResult struct {
    TokenRefreshed bool           `json:"token_refreshed,omitempty"`
    TunnelPinged   bool           `json:"tunnel_pinged,omitempty"`
    Kernels        *KernelSummary `json:"kernels,omitempty"`
    ObservedAt     time.Time      `json:"observed_at"`
}

// AccountInfo summarizes read-only subscription and balance metadata.
type AccountInfo struct {
    Provider              string   `json:"provider"`
    SubscriptionTier      string   `json:"subscription_tier,omitempty"`
    ComputeUnitsBalance   *float64 `json:"compute_units_balance,omitempty"`
    ConsumptionRateHourly *float64 `json:"consumption_rate_hourly,omitempty"`
    ActiveAssignments     *int     `json:"active_assignments,omitempty"`
    EligibleModels        []string `json:"eligible_models,omitempty"`
    IneligibleModels      []string `json:"ineligible_models,omitempty"`
}

// OperationStatus reports the state of a provider long-running operation.
type OperationStatus struct {
    Done     bool
    Instance *Ref
    Err      error
}

// Connection holds transient authentication material. JSON serialization always
// redacts the password; only the explicit credentials command may reveal it.
type Connection struct {
    Host     string `json:"host"`
    Port     int    `json:"port"`
    User     string `json:"user"`
    Password string `json:"-"`
}

// Page reports coverage rather than presenting a truncated list as complete.
type Page struct {
    Account   string     `json:"account,omitempty"`
    Product   string     `json:"product,omitempty"`
    Instances []Instance `json:"instances"`
    Examined  int        `json:"examined"`
    Complete  bool       `json:"complete"`
}

// Provider is the lifecycle boundary needed by the resource use cases.
// Inventory is separate: a platform without a trustworthy catalog is not stock.
type Provider interface {
    List(context.Context, int) (Page, error)
    Get(context.Context, Ref) (Instance, error)
    Connection(context.Context, Ref) (Connection, error)
    Create(context.Context, Plan, *Offer) (Ref, error)
    Start(context.Context, Ref) error
    Stop(context.Context, Ref) error
}

// Inventory is an optional read-only offer capability.
type Inventory interface {
    Search(context.Context, Plan, int, int) (InventoryPage, error)
}

// StartOptions configures optional power-on modes when supported by a provider.
type StartOptions struct {
    NoGPU bool
}

// OptionStarter is optional: starting an instance with explicit boot options
// such as no-GPU maintenance mode.
type OptionStarter interface {
    StartWithOptions(context.Context, Ref, StartOptions) error
}

// Releaser is optional: permanently deleting a cloud instance.
type Releaser interface {
    Release(context.Context, Ref) error
}

// Cloner is optional: copying an existing instance is not ordinary creation.
type Cloner interface {
    CloneSource(context.Context, Ref) (CloneSource, error)
    Clone(context.Context, Plan, *Offer) (Ref, error)
}

// RuntimeProxy is optional for non-SSH runtimes accessed via an HTTPS proxy.
type RuntimeProxy interface {
    Proxy(context.Context, Ref) (ProxyConnection, error)
}

// KeepAliveProvider is optional for runtimes supporting explicit foreground keep-alive.
type KeepAliveProvider interface {
    KeepAlive(context.Context, Ref) (KeepAliveResult, error)
}

// AccountInspector is optional for read-only subscription and balance queries.
type AccountInspector interface {
    AccountInfo(context.Context) (AccountInfo, error)
}

// PollingPolicy lets a provider enforce safe minimum/default polling intervals
// and backoff ceilings for mutation-based allocation.
type PollingPolicy interface {
    MinPollInterval() time.Duration
    DefaultPollInterval() time.Duration
    MaxPollBackoff() time.Duration
}

// DirectCreator is optional for providers without a live Inventory catalog that
// allocate directly from Plan requirements and may report an async operation ID.
type DirectCreator interface {
    CreateDirect(ctx context.Context, plan Plan, requestID string, onOperation func(string) error) (Ref, error)
}

// OperationReconciler is optional for providers with asynchronous creation
// operations so interrupted requests can reconcile deterministically.
type OperationReconciler interface {
    CheckOperation(context.Context, string) (OperationStatus, error)
}

// CloneSource freezes public source identity and image constraints, not private
// platform records, credentials or a snapshot of the source filesystem.
type CloneSource struct {
    Instance         Ref    `json:"instance"`
    Region           string `json:"region"`
    Image            string `json:"image"`
    Vendor           string `json:"gpu_vendor"`
    Architecture     string `json:"architecture"`
    CUDA             string `json:"cuda,omitempty"`
    GPUModel         string `json:"gpu_model,omitempty"`
    GPUCount         int    `json:"gpu_count,omitempty"`
    DataDiskGB       int    `json:"data_disk_gb,omitempty"`
    ExpandDataDiskGB int    `json:"expand_data_disk_gb"`
}

// Offer retains unknown quantities as nil. GPU memory is per card, while Price
// is the whole requested instance's compute fee per hour, excluding storage.
type Offer struct {
    Architecture       string    `json:"architecture,omitempty"`
    Driver             string    `json:"driver,omitempty"`
    HighestCUDA        string    `json:"highest_cuda,omitempty"`
    ID                 string    `json:"id"`
    Vendor             string    `json:"gpu_vendor,omitempty"`
    Model              string    `json:"gpu_model,omitempty"`
    GPUCount           int       `json:"gpu_count"`
    GPUMemoryGiB       *int      `json:"gpu_memory_gib,omitempty"`
    CPUs               *int      `json:"cpus,omitempty"`
    MemoryGiB          *int      `json:"memory_gib,omitempty"`
    FreeDataDiskGB     *int      `json:"free_data_disk_gb,omitempty"`
    DiskGiB            *int      `json:"disk_gib,omitempty"`
    Region             string    `json:"region,omitempty"`
    Available          *bool     `json:"available,omitempty"`
    ImageAvailable     *bool     `json:"image_available,omitempty"`
    ComputeHourlyPrice *Money    `json:"compute_hourly_price,omitempty"`
    StorageDailyPrice  *Money    `json:"storage_daily_price,omitempty"`
    Source             string    `json:"source"`
    ObservedAt         time.Time `json:"observed_at"`
}

// InventoryPage is one bounded catalog observation, not a reservation.
type InventoryPage struct {
    ScanOffset int       `json:"scan_offset,omitempty"`
    NextOffset int       `json:"next_offset,omitempty"`
    HasMore    bool      `json:"has_more,omitempty"`
    Offers     []Offer   `json:"offers"`
    Examined   int       `json:"examined"`
    Complete   bool      `json:"complete"`
    ObservedAt time.Time `json:"observed_at"`
}

// ProviderDiagnostic is the provider's explanation for the local caller.
// Keep it separate from the codes used for retry and billing decisions.
type ProviderDiagnostic struct {
    ProviderCode    string `json:"provider_code,omitempty"`
    ProviderMessage string `json:"provider_message,omitempty"`
    HTTPStatus      int    `json:"http_status,omitempty"`
}

func Diagnostic(err error) ProviderDiagnostic {
    var api *APIError
    if !errors.As(err, &api) {
        return ProviderDiagnostic{}
    }
    return ProviderDiagnostic{api.RawCode, api.RawMessage, api.HTTPStatus}
}

// APIError carries selected error fields, never the response body.
// Only a confirmed mapped NoStock permits retrying an allocation. A proven
// pre-mutation read failure can instead resume monitoring without replaying one.
type APIError struct {
    BeforeMutation bool
    Code           string
    RawCode        string
    RawMessage     string
    AuthStage      string
    HTTPStatus     int
    RetryAfter     time.Duration
    Transient      bool
    Unconfirmed    bool
    NoStock        bool
}

func (e *APIError) Error() string { return "cloud API: " + e.Code }

// Failure converts internal API outcomes into the stable CLI contract.
func Failure(err error) error {
    if err == nil {
        return nil
    }
    var f *fault.Error
    existing := errors.As(err, &f)
    code := "CLOUD_FAILED"
    message := "cloud_failed"
    var api *APIError
    hasAPI := errors.As(err, &api)
    if hasAPI {
        if api.Unconfirmed {
            code, message = "CLOUD_UNCONFIRMED", "cloud_unconfirmed"
        }
        if api.Code == "AUTH_REQUIRED" {
            code, message = "CLOUD_AUTH_REQUIRED", "cloud_auth_required"
        }
        if api.Code == "UNSUPPORTED_CAPABILITY" {
            code, message = "UNSUPPORTED_CAPABILITY", "cloud_unsupported"
        }
        if api.Code == "UNSUPPORTED_AUTH_PRODUCT" {
            code, message = "UNSUPPORTED_CAPABILITY", "cloud_auth_product_unsupported"
        }
        if api.Code == "CREDENTIAL_STORE_UNAVAILABLE" {
            code, message = "CREDENTIAL_STORE_UNAVAILABLE", "cloud_credential_store_unavailable"
        }
        switch api.Code {
        case "NO_STOCK":
            if !api.Unconfirmed {
                code, message = "NO_STOCK", "cloud_no_stock"
            }
        case "NO_PUBLIC_REGIONS":
            message = "cloud_no_public_regions"
        case "INSTANCE_NOT_FOUND":
            code, message = api.Code, "cloud_instance_not_found"
        case "DISK_SIZE_UNAVAILABLE":
            code, message = api.Code, "cloud_disk_range"
        case "PRICE_UNVERIFIABLE":
            code, message = "PRICE_UNVERIFIABLE", "cloud_price_unverifiable"
        case "OFFER_CHANGED":
            code, message = "NO_MATCH", "cloud_no_match"
        case "AUTH_CHALLENGE_REQUIRED":
            code, message = "AUTH_CHALLENGE_REQUIRED", "cloud_auth_challenge"
        case "AUTH_FAILED":
            code, message = "CLOUD_AUTH_FAILED", "cloud_auth_failed"
        case "IDENTITY_MISMATCH":
            code, message = "IDENTITY_MISMATCH", "cloud_identity_mismatch"
        case "INVALID_CREDENTIAL_RECORD":
            code, message = "INVALID_CREDENTIAL_RECORD", "cloud_credential_invalid"
        case "CLONE_SOURCE_NOT_STOPPED":
            code, message = api.Code, "cloud_clone_source_stopped"
        case "CLONE_SOURCE_CHANGED":
            code, message = api.Code, "cloud_clone_source_changed"
        case "CLONE_SOURCE_INVALID":
            code, message = api.Code, "cloud_clone_source_invalid"
        case "ACCOUNT_RESTRICTED":
            code, message = "CLOUD_ACCOUNT_RESTRICTED", "cloud_account_restricted"
        case "QUOTA_EXCEEDED":
            code, message = "CLOUD_QUOTA_EXCEEDED", "cloud_quota_exceeded"
        case "TOO_MANY_INSTANCES":
            code, message = "CLOUD_TOO_MANY_INSTANCES", "cloud_too_many_instances"
        case "PRECONDITION_FAILED":
            code, message = "CLOUD_PRECONDITION_FAILED", "cloud_precondition_failed"
        case "QUOTA_PROJECT_DENIED":
            code, message = "CLOUD_QUOTA_PROJECT_DENIED", "cloud_quota_project_denied"
        }
    }
    if hasAPI && api.AuthStage != "" && code == "CLOUD_FAILED" {
        code, message = "CLOUD_LOGIN_FAILED", "cloud_login_failed"
    }
    if !existing {
        f = fault.Wrap(code, message, err)
    }
    if hasAPI {
        if f.Params == nil {
            f.Params = map[string]any{}
        }
        f.Params["ProviderCode"] = api.Code
        f.Params["HTTPStatus"] = api.HTTPStatus
        if api.AuthStage != "" {
            f.Params["AuthStage"] = api.AuthStage
            f.Hint = "cloud_login_diagnostic"
        }
    }
    if f.Code == "CLOUD_UNCONFIRMED" {
        if hasAPI && api.Unconfirmed && api.Code == "PROVIDER_REJECTED" {
            f.Message = "cloud_unrecognized_response"
        }
        f.Hint = "cloud_reconcile_hint"
    }
    return f
}
