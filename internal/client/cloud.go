package client

import (
    "context"
    "sort"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/fault"
)

func cloudConfigError() error {
    return fault.New("BAD_CONFIG", "cloud_config", nil)
}

func (c *Resources) selectAccount(in CloudSelect) (string, cloud.Account, error) {
    name, account, err := c.localAccount(in)
    if err == nil && c.Cloud == nil {
        err = fault.New("CLOUD_FAILED", "cloud_failed", nil)
    }
    return name, account, err
}

func (c *Resources) localAccount(in CloudSelect) (string, cloud.Account, error) {
    name := c.Settings.Cloud.DefaultAccount
    if in.Account != nil {
        name = *in.Account
    }
    account, ok := c.Settings.Cloud.Accounts[name]
    if !ok {
        return name, account, fault.New("BAD_CONFIG", "cloud_account_unknown", nil)
    }
    if in.Product != nil && !cloud.ValidProductFor(account.Provider, *in.Product) {
        return name, account, cloudConfigError()
    }
    return name, account, nil
}

func selectedProduct(in CloudSelect, account cloud.Account, profile string) string {
    if in.Product != nil {
        return *in.Product
    }
    if profile != "" {
        return profile
    }
    return account.DefaultProduct
}

// CloudList observes bounded instance inventory without acquiring resources.
func (c *Resources) CloudList(ctx context.Context, in CloudSelect, limit int) (cloud.Page, error) {
    if limit < 1 || limit > 1000 {
        return cloud.Page{}, cloudConfigError()
    }
    name, a, err := c.selectAccount(in)
    if err != nil {
        return cloud.Page{}, err
    }
    p, err := c.Cloud.Open(ctx, name, a, selectedProduct(in, a, ""))
    if err != nil {
        return cloud.Page{}, cloud.Failure(err)
    }
    result, err := p.List(ctx, limit)
    result.Account, result.Product = name, selectedProduct(in, a, "")
    for i := range result.Instances {
        row := &result.Instances[i]
        for alias, t := range c.Settings.Targets {
            if t.Cloud != nil && t.Cloud.Ref == row.Ref && sameCloudPrincipal(t.Cloud.Settings, a) {
                row.Aliases = append(row.Aliases, alias)
            }
        }
        sort.Strings(row.Aliases)
    }
    return result, cloud.Failure(err)
}

// Convenience defaults and session renewal do not change a verified principal.
// Unverified environment credentials can only be associated by their exact ref.
func sameCloudPrincipal(a, b cloud.Account) bool {
    if a.Provider != b.Provider || a.Credential.Mode != b.Credential.Mode {
        return false
    }
    x, y := a.Credential.Identity, b.Credential.Identity
    if x.Kind != "" && y.Kind != "" {
        return x.Kind == y.Kind && x.ID == y.ID
    }
    return a.Credential == b.Credential
}

// CloudInfo resolves aliases using the saved instance identity.
func (c *Resources) CloudInfo(ctx context.Context, in CloudInstanceInput) (cloud.Instance, error) {
    b, err := c.binding(in.Select, in.ID)
    if err != nil {
        return cloud.Instance{}, err
    }
    return c.cloudInfo(ctx, b)
}

func (c *Resources) cloudInfo(ctx context.Context, b cloud.Binding) (cloud.Instance, error) {
    p, err := c.Cloud.Open(ctx, b.Ref.Account, b.Settings, b.Ref.Product)
    if err != nil {
        return cloud.Instance{}, cloud.Failure(err)
    }
    if details, ok := p.(interface {
        Info(context.Context, cloud.Ref) (cloud.Instance, error)
    }); ok {
        result, e := details.Info(ctx, b.Ref)
        return result, cloud.Failure(e)
    }
    result, err := p.Get(ctx, b.Ref)
    return result, cloud.Failure(err)
}

// CloudCredentials reveals password material only when explicitly requested.
func (c *Resources) CloudCredentials(ctx context.Context, in CloudInstanceInput) (CloudCredentials, error) {
    b, err := c.binding(in.Select, in.ID)
    if err != nil {
        return CloudCredentials{}, err
    }
    return c.cloudCredentials(ctx, b, in.ShowPassword)
}

func (c *Resources) cloudCredentials(ctx context.Context, b cloud.Binding, showPassword bool) (CloudCredentials, error) {
    p, err := c.Cloud.Open(ctx, b.Ref.Account, b.Settings, b.Ref.Product)
    if err != nil {
        return CloudCredentials{}, cloud.Failure(err)
    }
    if rp, ok := p.(cloud.RuntimeProxy); ok {
        proxy, err := rp.Proxy(ctx, b.Ref)
        if err != nil {
            return CloudCredentials{}, cloud.Failure(err)
        }
        result := CloudCredentials{
            Instance: b.Ref,
            Proxy:    &cloud.ProxyConnection{URL: proxy.URL, ExpiresAt: proxy.ExpiresAt},
        }
        if showPassword {
            tok := proxy.Token
            result.ProxyToken = &tok
        }
        return result, nil
    }
    conn, err := p.Connection(ctx, b.Ref)
    if err != nil {
        return CloudCredentials{}, cloud.Failure(err)
    }
    result := CloudCredentials{Instance: b.Ref, Connection: &conn}
    if showPassword {
        password := conn.Password
        result.Password = &password
    }
    result.Connection.Password = ""
    return result, nil
}

// CloudKeepAlive runs an explicit, deadline-bounded foreground keep-alive loop.
func (c *Resources) CloudKeepAlive(ctx context.Context, in CloudKeepAliveInput, approve ApproveCloud) (cloud.KeepAliveSummary, error) {
    b, err := c.binding(in.Select, in.ID)
    if err != nil {
        return cloud.KeepAliveSummary{}, err
    }
    if in.ReleaseOnExit {
        if err := approveCloud(ctx, in.Yes, approve, CloudApproval{
            Operation:         "release",
            InstanceID:        b.Ref.ID,
            Account:           b.Ref.Account,
            Product:           b.Ref.Product,
            Target:            in.ID,
            ReleaseOnExit:     true,
            KeepAliveDuration: in.Duration,
        }); err != nil {
            return cloud.KeepAliveSummary{Instance: b.Ref}, err
        }
    }
    return c.Cloud.KeepAlive(ctx, cloud.KeepAliveInput{
        Binding:       b,
        Duration:      in.Duration,
        Interval:      in.Interval,
        ReleaseOnExit: in.ReleaseOnExit,
        Progress:      in.Progress,
    })
}

func approveCloud(ctx context.Context, yes bool, approve ApproveCloud, request CloudApproval) error {
    if yes {
        return nil
    }
    if approve == nil {
        return fault.Invalid("--yes", "missing_argument", "cloud_confirm_required")
    }
    return approve(ctx, request)
}

// CloudRelease confirms and permanently deletes one cloud instance, retaining
// uncertain outcomes for reconciliation.
func (c *Resources) CloudRelease(ctx context.Context, in CloudReleaseInput, approve ApproveCloud) (PowerResult, error) {
    b, err := c.binding(in.Select, in.ID)
    result := PowerResult{Reference: b.Ref}
    if err != nil {
        return result, err
    }
    if err = approveCloud(ctx, in.Yes, approve, CloudApproval{Operation: "release", InstanceID: b.Ref.ID, Account: b.Ref.Account, Product: b.Ref.Product, Target: in.ID}); err != nil {
        return result, err
    }
    r, err := c.Cloud.Release(ctx, b)
    result.Receipt = &r
    return result, err
}

// CloudSearch computes eligible offers from a frozen requirement plan.
func (c *Resources) CloudSearch(ctx context.Context, in CloudSearchInput) (cloud.SearchResult, error) {
    p, plan, err := c.searchProvider(ctx, in)
    if err != nil {
        return cloud.SearchResult{}, err
    }
    plan.QuoteLimit = min(in.Limit, 25)
    result, err := c.Cloud.SearchWindow(ctx, p, plan, in.Limit, in.Offset)
    if !in.ShowRejected {
        result.Rejected = nil
    }
    return result, cloud.Failure(err)
}

// CloudWatch observes resource changes in the foreground, without allocation.
func (c *Resources) CloudWatch(ctx context.Context, in CloudSearchInput, emit func(cloud.Event) error) (cloud.SearchResult, error) {
    p, plan, err := c.searchProvider(ctx, in)
    if err != nil {
        return cloud.SearchResult{}, err
    }
    result, err := c.Cloud.Watch(ctx, p, plan, in.Limit, emit)
    return result, cloud.Failure(err)
}

func receiptMatches(r cloud.Receipt, in CloudSelect) bool {
    product := r.Plan.Product
    if r.Instance != nil {
        product = r.Instance.Product
    }
    return (in.Account == nil || *in.Account == r.Account) && (in.Product == nil || *in.Product == product)
}

// CloudRequests lists saved recoverable intents, optionally scoped to an account/product.
func (c *Resources) CloudRequests(ctx context.Context, in CloudSelect) (CloudReceipts, error) {
    if err := ctx.Err(); err != nil {
        return CloudReceipts{}, err
    }
    if c.Cloud == nil {
        return CloudReceipts{}, fault.New("CLOUD_FAILED", "cloud_failed", nil)
    }
    rows, err := c.Cloud.Receipts.List()
    result := CloudReceipts{Requests: []cloud.Receipt{}}
    for _, r := range rows {
        if receiptMatches(r, in) {
            result.Requests = append(result.Requests, r)
        }
    }
    return result, err
}

// CloudRequest reads one intent without consulting live cloud credentials.
func (c *Resources) CloudRequest(ctx context.Context, in CloudSelect, id string) (cloud.Receipt, error) {
    if err := ctx.Err(); err != nil {
        return cloud.Receipt{}, err
    }
    if c.Cloud == nil {
        return cloud.Receipt{}, fault.New("CLOUD_FAILED", "cloud_failed", nil)
    }
    r, err := c.Cloud.Receipts.Load(id)
    if err == nil && !receiptMatches(r, in) {
        err = cloudConfigError()
    }
    return r, err
}

// CloudReconcile observes a saved mutation; manual absence requires explicit consent.
func (c *Resources) CloudReconcile(ctx context.Context, in CloudReconcileInput, approve ApproveCloud) (cloud.Receipt, error) {
    saved, err := c.CloudRequest(ctx, in.Select, in.Request)
    if err != nil {
        return saved, err
    }
    if in.NoInstance {
        product := saved.Plan.Product
        instanceID := in.Instance
        if saved.Instance != nil {
            product = saved.Instance.Product
            if instanceID == "" {
                instanceID = saved.Instance.ID
            }
        }
        if err = approveCloud(ctx, in.Yes, approve, CloudApproval{Operation: "no-instance", InstanceID: instanceID, Account: saved.Account, Product: product, RequestID: saved.ID}); err != nil {
            return saved, err
        }
    }
    return c.Cloud.Reconcile(ctx, in.Request, in.Instance, in.NoInstance)
}

// CloudAccounts reads configured account references, not credential material.
func (c *Resources) CloudAccounts() (CloudAccounts, error) {
    cfg, err := c.Config.Load()
    return CloudAccounts{Accounts: cfg.Cloud.Accounts, Default: cfg.Cloud.DefaultAccount}, err
}

// AddCloudAccount saves an explicitly configured provider account.
func (c *Resources) AddCloudAccount(ctx context.Context, in CloudAccountInput) (CloudAccounts, error) {
    if err := c.Config.AddCloudAccount(ctx, in.Name, in.Account, in.Replace, in.Default); err != nil {
        return CloudAccounts{}, err
    }
    settings, err := c.Config.Load()
    if err != nil {
        return CloudAccounts{}, err
    }
    c.Settings = settings
    return CloudAccounts{Accounts: settings.Cloud.Accounts, Default: settings.Cloud.DefaultAccount}, nil
}

// RemoveCloudAccount removes configuration without redirecting saved bindings.
func (c *Resources) RemoveCloudAccount(ctx context.Context, name string) (CloudAccounts, error) {
    if err := c.Config.RemoveCloudAccount(ctx, name); err != nil {
        return CloudAccounts{}, err
    }
    settings, err := c.Config.Load()
    if err != nil {
        return CloudAccounts{}, err
    }
    c.Settings = settings
    return CloudAccounts{Accounts: settings.Cloud.Accounts, Default: settings.Cloud.DefaultAccount}, nil
}

type CloudResizeInput struct {
    Restart               bool
    Wait                  time.Duration
    Policy                CallPolicy
    MaxComputeHourlyPrice *string
    Select                CloudSelect
    ID                    string
    DataDiskGB            int
    MaxStorageDailyPrice  *string
    Quote, Yes            bool
}

func (c *Resources) CloudResize(ctx context.Context, in CloudResizeInput, approve ApproveCloud) (cloud.Receipt, error) {
    if in.DataDiskGB < 1 || in.ID == "" {
        return cloud.Receipt{}, fault.Invalid("--data-disk", "invalid_value", "cloud_disk_size")
    }
    b, err := c.binding(in.Select, in.ID)
    if err != nil {
        return cloud.Receipt{}, err
    }
    if b.Ref.Provider == "colab" {
        return cloud.Receipt{}, fault.New("UNSUPPORTED_CAPABILITY", "cloud_colab_operation_unsupported", nil)
    }
    var cap *cloud.Money
    if in.MaxStorageDailyPrice != nil {
        price, e := cloud.ParseMoney(*in.MaxStorageDailyPrice, "CNY")
        if e != nil {
            return cloud.Receipt{}, e
        }
        cap = &price
    }
    if !in.Quote {
        if in.Yes && cap == nil {
            return cloud.Receipt{}, fault.Invalid("--max-storage-daily-price", "missing_argument", "cloud_disk_cap")
        }
        if !in.Yes && approve == nil {
            return cloud.Receipt{}, fault.Invalid("--yes", "missing_argument", "cloud_confirm_required")
        }
    }
    if in.Wait < 0 || in.Wait > 30*time.Minute || in.Quote && in.Restart || !in.Restart && (in.Wait != 0 || in.MaxComputeHourlyPrice != nil) {
        return cloud.Receipt{}, fault.Invalid("--restart", "conflicting_arguments", "cloud_restart_options")
    }
    if in.MaxComputeHourlyPrice != nil {
        if _, err := cloud.ParseMoney(*in.MaxComputeHourlyPrice, "CNY"); err != nil {
            return cloud.Receipt{}, err
        }
    }
    var restart *cloud.RestartResult
    r, err := c.Cloud.Resize(ctx, b, in.DataDiskGB, cap, in.Quote, func(q cloud.DiskQuote) error {
        if in.Restart && q.RestartRequired {
            price, e := c.restartQuote(ctx, b, in.MaxComputeHourlyPrice)
            if e != nil {
                return e
            }
            restart = &price
        }
        return approveCloud(ctx, in.Yes, approve, CloudApproval{Operation: "resize", InstanceID: b.Ref.ID, Account: b.Ref.Account, Product: b.Ref.Product, Target: in.ID, Disk: &q, Restart: restart})
    })
    if err != nil || restart == nil {
        return r, err
    }
    if r.Status != "completed" {
        return r, fault.New("RESIZE_PENDING", "cloud_resize_pending", nil)
    }
    next, err := c.restart(ctx, b, *restart, in.Wait, in.Policy)
    r.Restart = next.Restart
    if r.Restart != nil {
        r.Restart.RequestID, r.Restart.Status = next.ID, next.Status
        if next.Status == "" {
            r.Restart.Status = "failed"
        }
    }
    return r, err
}
