package client

import (
    "context"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
)

// CloudSelect contains optional account/product constraints, never credentials.
type CloudSelect struct{ Account, Product *string }

// CloudPlanInput preserves per-field absence for layered resource planning.
type CloudPlanInput struct {
    InventoryOffset int
    ImageName       string
    Compatibility   *cloud.ImageCompatibility
    Profile         string
    Explicit        cloud.Profile
}

// CloudApproval identifies the exact lifecycle operation requiring consent.
type CloudApproval struct {
    Shutdown                            *cloud.ShutdownPlan
    Schedule                            *cloud.ShutdownResult
    Restart                             *cloud.RestartResult
    Operation, InstanceID               string
    Account, Product, Target, RequestID string
    RunID, CurrentInstanceID            string
    Disk                                *cloud.DiskQuote
    GPU                                 *cloud.Requirements
    WaitGPU                             time.Duration
    Continuous                          bool
    NoGPU, Replace, ReleaseSource       bool
    ReleaseOnExit                       bool
    KeepAliveDuration                   time.Duration
    AccountInfo                         *cloud.AccountInfo
    Plan                                *cloud.Plan
}

// ApproveCloud is supplied only by an authorized caller; it does not mutate resources.
type ApproveCloud func(context.Context, CloudApproval) error

// CloudInstanceInput addresses an alias or resource using frozen binding rules.
type CloudInstanceInput struct {
    Select       CloudSelect
    ID           string
    ShowPassword bool
}

// CloudPowerInput requests one explicitly authorized instance operation.
type CloudPowerInput struct {
    Shutdown              *cloud.ShutdownPlan
    Progress              func(cloud.Event) error
    Select                CloudSelect
    ID                    string
    RunID                 string
    Policy                CallPolicy
    WaitGPU               time.Duration
    Continuous            bool
    MaxComputeHourlyPrice *string
    Webhook               *string
    Start, NoGPU, Yes     bool
    Wait                  time.Duration
}

// CloudReleaseInput requests one explicitly authorized instance deletion.
type CloudReleaseInput struct {
    Select CloudSelect
    ID     string
    Yes    bool
}

// CloudSearchInput reads one inventory window unless Watch explicitly sets a duration.
type CloudSearchInput struct {
    Watch        time.Duration
    Select       CloudSelect
    Plan         CloudPlanInput
    Limit        int
    ShowRejected bool
}

// CloudAcquireInput requests at most one resource and subsequent explicit binding.
type CloudAcquireInput struct {
    Shutdown             *cloud.ShutdownPlan
    DataDiskGB           int
    OfferID              string
    DryRun               bool
    Select               CloudSelect
    Plan                 CloudPlanInput
    Name                 string
    Limit                int
    CloneFrom            *string
    Replace              bool
    ReleaseSource        bool
    Yes, AllowUnquoted   bool
    RemoteBase           string
    RemoteBaseExplicit   bool
    ReadyTimeout         time.Duration
    ReadyTimeoutExplicit bool
    Webhook              *string
}

// CloudBindInput binds an existing instance or saved acquisition request.
type CloudBindInput struct {
    Progress                func(cloud.Event) error
    Select                  CloudSelect
    Name, Instance, Request string
    RemoteBase              *string
    Replace                 bool
    ReadyTimeout            time.Duration
    DefaultReadyTimeout     bool
}

// CloudReconcileInput recovers one saved mutation without replaying it.
type CloudReconcileInput struct {
    Select            CloudSelect
    Request, Instance string
    NoInstance, Yes   bool
}

// CloudAccountInput describes an account configuration mutation.
type CloudAccountInput struct {
    Name             string
    Account          cloud.Account
    Replace, Default bool
}

// CloudAccounts is the public account configuration view.
type CloudAccounts struct {
    Accounts map[string]cloud.Account `json:"accounts"`
    Default  string                   `json:"default_account,omitempty"`
}

// CloudReceipts lists recoverable resource requests.
type CloudReceipts struct {
    Requests []cloud.Receipt `json:"requests"`
}

// CloudBinding reports binding and readiness independently of allocation.
type CloudBinding struct {
    Target           string              `json:"target"`
    Instance         cloud.Ref           `json:"instance"`
    Status           string              `json:"status"`
    RemoteBase       string              `json:"remote_base,omitempty"`
    CloneDataStatus  string              `json:"clone_data_status,omitempty"`
    SSHKeyAuthorized bool                `json:"ssh_key_authorized,omitempty"`
    Request          *cloud.Receipt      `json:"request,omitempty"`
    Observation      *cloud.SearchResult `json:"observation,omitempty"`
    SourceRelease    *cloud.Receipt      `json:"source_release,omitempty"`
}

// CloudAcquisition retains the durable receipt and last read-only observation.
type CloudAcquisition struct {
    cloud.Receipt
    Observation *cloud.SearchResult `json:"observation,omitempty"`
}

// CloudCredentials exposes a password or runtime proxy token only on explicit reveal.
type CloudCredentials struct {
    Instance   cloud.Ref              `json:"instance"`
    Connection *cloud.Connection      `json:"connection,omitempty"`
    Password   *string                `json:"password,omitempty"`
    Proxy      *cloud.ProxyConnection `json:"proxy,omitempty"`
    ProxyToken *string                `json:"proxy_token,omitempty"`
}

// CloudKeepAliveInput configures an explicit, time-bounded foreground keep-alive loop.
type CloudKeepAliveInput struct {
    Select        CloudSelect
    ID            string
    Duration      time.Duration
    Interval      time.Duration
    ReleaseOnExit bool
    Yes           bool
    Progress      func(cloud.Event) error
}

// AcquisitionResult preserves progress at an interrupted application boundary.
type AcquisitionResult struct {
    Preview       *CloudPreview
    Plan          *cloud.Plan
    Acquisition   *CloudAcquisition
    Binding       *CloudBinding
    SourceRelease *cloud.Receipt
}

// PowerResult preserves the selected reference before mutation and its receipt afterwards.
type PowerResult struct {
    Reference cloud.Ref
    Receipt   *cloud.Receipt
}

// LoginInput describes explicit login preferences; absence retains existing account settings.
type LoginInput struct {
    Name, Username                                            string
    Provider, QuotaProject, OAuthClientFile                   string
    FromColabCLI, NoBrowser                                   bool
    PhoneArea, CredentialStore, Product                       *string
    PasswordStdin, Prompt, Verify, Remember, Replace, Default bool
}

// LoginPrompts supply input without introducing terminal or localization dependencies.
type LoginPrompts struct {
    Username      func(context.Context) (string, error)
    Password      func(context.Context) ([]byte, error)
    Verification  func(context.Context) ([]byte, error)
    StdinPassword func(context.Context) ([]byte, error)
    OAuthCode     func(context.Context, string) (string, error)
    NotifyURL     func(string)
}

// LoginResult describes the stored authentication identity without secret material.
type LoginResult struct {
    Account      string         `json:"account"`
    Provider     string         `json:"provider,omitempty"`
    Product      string         `json:"product,omitempty"`
    QuotaProject string         `json:"quota_project,omitempty"`
    Identity     cloud.Identity `json:"identity"`
    Store        string         `json:"credential_store"`
    Remembered   bool           `json:"password_remembered"`
    Standard     bool           `json:"standard"`
    Pro          *bool          `json:"pro,omitempty"`
}

// LogoutResult confirms erasure of the selected credential entry.
type LogoutResult struct {
    Account string `json:"account"`
    Status  string `json:"status"`
}
