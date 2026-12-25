package client

import (
    "context"
    "errors"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/webhook"
)

type resourceLayer struct {
    name    string
    profile cloud.Profile
}

func (c *Resources) resourceLayers(in CloudPlanInput, file config.ProjectFile) ([]resourceLayer, error) {
    if in.Profile != "" {
        _, global := c.Settings.Resources[in.Profile]
        _, project := file.Resources[in.Profile]
        if !global && !project {
            return nil, fault.New("BAD_CONFIG", "cloud_profile_unknown", nil)
        }
    }
    return []resourceLayer{
        {"user cloud.defaults", c.Settings.Cloud.Defaults},
        {"user resources.default", c.Settings.Resources["default"]},
        {"user resources." + in.Profile, c.Settings.Resources[in.Profile]},
        {"project resources.default", file.Resources["default"]},
        {"project resources." + in.Profile, file.Resources[in.Profile]},
        {"flags", in.Explicit},
    }, nil
}

func (c *Resources) resolveResourcePlan(in CloudPlanInput, layers []resourceLayer, defaults ...cloud.Profile) (cloud.Plan, error) {
    profiles := defaults
    for _, layer := range layers {
        profiles = append(profiles, layer.profile)
    }
    plan, err := cloud.Resolve(c.Settings.Cloud.Safety, profiles...)
    plan.InventoryOffset = in.InventoryOffset
    return plan, err
}

func (c *Resources) resourcePlan(ctx context.Context, in CloudPlanInput) (cloud.Plan, error) {
    _, file, err := config.Discover(ctx, c.CWD)
    if err != nil {
        return cloud.Plan{}, err
    }
    layers, err := c.resourceLayers(in, file)
    if err != nil {
        return cloud.Plan{}, err
    }
    return c.resolveResourcePlan(in, layers)
}

func (c *Resources) populateImageCompatibility(ctx context.Context, name string, a cloud.Account, provider cloud.Provider, plan *cloud.Plan, requireCatalog, verifyImage bool) error {
    if plan == nil || plan.Clone != nil || plan.AutoDL.Compatibility != nil {
        return nil
    }
    // Pro's developer API takes a concrete image UUID and has no image catalog.
    if plan.Product == "pro" && a.Credential.Mode == "developer" {
        return nil
    }
    kind, id := "base", plan.AutoDL.Image
    if plan.AutoDL.PrivateImageUUID != "" {
        kind, id = "private", plan.AutoDL.PrivateImageUUID
    }
    if id == "" {
        return nil
    }
    if provider == nil {
        var err error
        provider, err = c.Cloud.Open(ctx, name, a, plan.Product)
        if err != nil {
            return cloud.Failure(err)
        }
    }
    catalog, ok := provider.(cloud.Catalog)
    if !ok {
        if requireCatalog {
            return fault.New("UNSUPPORTED_CAPABILITY", "cloud_catalog_unsupported", nil)
        }
        return nil
    }
    page, err := catalog.Catalog(ctx, cloud.CatalogInput{Category: "image", Kind: kind, Query: id, Limit: 1000})
    if err != nil {
        var api *cloud.APIError
        if errors.As(err, &api) && api.Code == "UNSUPPORTED_CAPABILITY" {
            if requireCatalog {
                return fault.New("UNSUPPORTED_CAPABILITY", "cloud_catalog_unsupported", nil)
            }
            return nil
        }
        return cloud.Failure(err)
    }
    for _, item := range page.Items {
        if item.ID == id {
            plan.AutoDL.Compatibility = &cloud.ImageCompatibility{Vendor: item.Vendor, Architecture: item.Architecture, CUDA: item.CUDA}
            plan.AutoDL.Name = item.Name
            return nil
        }
    }
    if requireCatalog || verifyImage {
        return fault.Invalid("--image", "invalid_value", "cloud_image_unknown")
    }
    return nil
}

func (c *Resources) searchProvider(ctx context.Context, in CloudSearchInput) (cloud.Provider, cloud.Plan, error) {
    if in.Limit < 1 || in.Limit > 1000 {
        return nil, cloud.Plan{}, cloudConfigError()
    }
    plan, err := c.resourcePlan(ctx, in.Plan)
    if err != nil {
        return nil, plan, err
    }
    name, a, err := c.selectAccount(in.Select)
    if err != nil {
        return nil, plan, err
    }
    if a.Provider == "colab" {
        return nil, plan, fault.New("UNSUPPORTED_CAPABILITY", "cloud_colab_operation_unsupported", nil)
    }
    plan.Product = selectedProduct(in.Select, a, plan.Product)
    plan.AutoDL.Compatibility = in.Plan.Compatibility
    plan.AutoDL.Name = in.Plan.ImageName
    provider, err := c.Cloud.Open(ctx, name, a, plan.Product)
    if err != nil {
        return nil, plan, cloud.Failure(err)
    }
    explicitImage := in.Plan.Explicit.AutoDL.Image != nil || in.Plan.Explicit.AutoDL.PrivateImageUUID != nil
    if err := c.populateImageCompatibility(ctx, name, a, provider, &plan, false, explicitImage); err != nil {
        return nil, plan, err
    }
    return provider, plan, nil
}

const cloneWait = "30m"

type acquisitionPlan struct {
    plan         cloud.Plan
    layers       []resourceLayer
    name         string
    account      cloud.Account
    source       *cloud.Binding
    remoteBase   string
    readyTimeout time.Duration
}

func checkAcquisitionTarget(targets map[string]config.Target, in CloudAcquireInput) error {
    if _, exists := targets[in.Name]; exists && !in.Replace {
        return fault.New("BAD_CONFIG", "target_exists", map[string]any{"Target": in.Name})
    }
    return nil
}

// planAcquisition freezes local choices and profile layers without a provider.
func (c *Resources) planAcquisition(ctx context.Context, in CloudAcquireInput, checkTarget func() error) (acquisitionPlan, error) {
    var out acquisitionPlan
    if err := ctx.Err(); err != nil {
        return out, err
    }
    if in.ReleaseSource && in.CloneFrom == nil {
        return out, fault.Invalid("--release-source", "conflicting_arguments", "cloud_clone_options")
    }
    out.remoteBase = in.RemoteBase
    if out.remoteBase == "" {
        out.remoteBase = DefaultRemoteBase
    }
    maxReady := maxReadyTimeout
    out.readyTimeout = in.ReadyTimeout
    var defaults []cloud.Profile
    if in.CloneFrom != nil {
        maxReady = MaxCloneReadyTimeout
        if !in.ReadyTimeoutExplicit && out.readyTimeout == 0 {
            out.readyTimeout = DefaultCloneReadyTimeout
        }
        defaults = []cloud.Profile{{WaitTimeout: new(cloneWait)}}
    }
    if !config.ValidName(in.Name) || !config.ValidRemotePath(out.remoteBase) || out.readyTimeout < 0 || out.readyTimeout > maxReady || in.Limit < 1 || in.Limit > 1000 {
        return out, cloudConfigError()
    }
    if in.Plan.Explicit.Continuous != nil && *in.Plan.Explicit.Continuous && in.Plan.Explicit.WaitTimeout != nil {
        return out, fault.Invalid("--continuous", "conflicting_arguments", "cloud_continuous_wait")
    }
    if checkTarget != nil {
        if err := checkTarget(); err != nil {
            return out, err
        }
    }
    if in.CloneFrom != nil {
        if err := validateCloneOptions(in); err != nil {
            return out, err
        }
    }

    _, file, err := config.Discover(ctx, c.CWD)
    if err != nil {
        return out, err
    }
    layers, err := c.resourceLayers(in.Plan, file)
    if err != nil {
        return out, err
    }
    if in.CloneFrom == nil {
        name, account, err := c.localAccount(in.Select)
        if err != nil {
            return out, err
        }
        out.name, out.account = name, account
        if account.Provider == "colab" {
            if !in.RemoteBaseExplicit && (in.RemoteBase == "" || in.RemoteBase == DefaultRemoteBase) {
                out.remoteBase = ColabRemoteBase
            }
            if account.DefaultProduct != "" {
                p := account.DefaultProduct
                defaults = append([]cloud.Profile{{Product: &p}}, defaults...)
            }
        }
        plan, err := c.resolveResourcePlan(in.Plan, layers, defaults...)
        if err != nil {
            return out, err
        }
        plan.Product = selectedProduct(in.Select, account, plan.Product)
        if !cloud.ValidProductFor(account.Provider, plan.Product) {
            return out, cloudConfigError()
        }
        plan.AutoDL.Name, plan.AutoDL.Compatibility = in.Plan.ImageName, in.Plan.Compatibility
        if in.DataDiskGB != 0 {
            if in.Plan.Explicit.AutoDL.ExpandDataDiskGB != nil {
                return out, fault.Invalid("--data-disk", "conflicting_arguments", "cloud_disk_conflict")
            }
            plan.AutoDL.ExpandDataDiskGB = 0
        }
        plan.DataDiskGB, plan.Shutdown = in.DataDiskGB, in.Shutdown
        applyOffer(&plan, in)
        out.plan, out.layers = plan, layers
        return out, nil
    }
    plan, err := c.resolveResourcePlan(in.Plan, layers, defaults...)
    if err != nil {
        return out, err
    }
    source, err := c.cloneBinding(in, plan.Product)
    if err != nil {
        return out, err
    }
    out.name, out.account, out.source = source.Ref.Account, source.Settings, &source
    plan.Product = source.Ref.Product
    if in.DataDiskGB != 0 {
        if in.Plan.Explicit.AutoDL.ExpandDataDiskGB != nil {
            return out, fault.Invalid("--data-disk", "conflicting_arguments", "cloud_disk_conflict")
        }
        plan.AutoDL.ExpandDataDiskGB = 0
    }
    plan.DataDiskGB, plan.Shutdown = in.DataDiskGB, in.Shutdown
    applyOffer(&plan, in)
    out.plan, out.layers = plan, layers
    return out, nil
}

func (c *Resources) cloneBinding(in CloudAcquireInput, product string) (cloud.Binding, error) {
    target, exists := c.Settings.Targets[*in.CloneFrom]
    if exists && target.Cloud == nil {
        return cloud.Binding{}, fault.Invalid("--clone-from", "conflicting_arguments", "cloud_clone_options")
    }
    selection := in.Select
    if !exists && selection.Product == nil && product != "" {
        selection.Product = &product
    }
    source, err := c.localBinding(selection, *in.CloneFrom)
    if err != nil {
        return cloud.Binding{}, err
    }
    if product != "" && product != source.Ref.Product {
        return cloud.Binding{}, fault.New("BAD_CONFIG", "cloud_product_mismatch", nil)
    }
    if source.Ref.Product != "standard" || source.Settings.Credential.Mode != "session" {
        return cloud.Binding{}, fault.New("UNSUPPORTED_CAPABILITY", "cloud_clone_unsupported", nil)
    }
    return source, nil
}

func (c *Resources) resolveClone(ctx context.Context, in CloudAcquireInput, local acquisitionPlan) (cloud.Plan, error) {
    p, err := c.Cloud.Open(ctx, local.name, local.account, local.plan.Product)
    if err != nil {
        return local.plan, cloud.Failure(err)
    }
    cloner, ok := p.(cloud.Cloner)
    if !ok {
        return local.plan, fault.New("UNSUPPORTED_CAPABILITY", "cloud_clone_unsupported", nil)
    }
    source, err := cloner.CloneSource(ctx, local.source.Ref)
    if err != nil {
        return local.plan, cloud.Failure(err)
    }
    defaults := cloud.Profile{WaitTimeout: new(cloneWait), AutoDL: cloud.AutoDLProfile{ExpandDataDiskGB: &source.ExpandDataDiskGB}}
    if source.GPUModel != "" && len(in.Plan.Explicit.Pool) == 0 {
        defaults.GPUModels = []string{source.GPUModel}
    }
    if source.GPUCount > 0 {
        defaults.GPUCount = &source.GPUCount
    }
    plan, err := c.resolveResourcePlan(in.Plan, local.layers, defaults)
    if err != nil {
        return plan, err
    }
    plan.Product = local.plan.Product
    plan.DataDiskGB, plan.Shutdown = in.DataDiskGB, in.Shutdown
    plan, err = cloud.PrepareClone(plan, source)
    applyOffer(&plan, in)
    return plan, err
}

// A fixed candidate ignores inherited monitoring preferences, never explicit flags.
func applyOffer(plan *cloud.Plan, in CloudAcquireInput) {
    plan.OfferID = in.OfferID
    if in.OfferID != "" {
        if in.Plan.Explicit.WaitTimeout == nil {
            plan.WaitTimeout = "0s"
        }
        if in.Plan.Explicit.Continuous == nil {
            plan.Continuous = false
        }
    }
}

func validateCloneOptions(in CloudAcquireInput) error {
    flags := in.Plan.Explicit.AutoDL
    if *in.CloneFrom == "" || in.AllowUnquoted || flags.Image != nil || flags.PrivateImageUUID != nil || flags.GPUSpecUUID != nil || flags.GPUSpecID != nil || flags.CUDAFrom != nil || flags.ExpandSystemDiskGB != nil {
        return fault.Invalid("--clone-from", "conflicting_arguments", "cloud_clone_options")
    }
    return nil
}

// CloudClonePlan reads the stopped source and resolves its inherited conditions
// for a guided review. CloudAcquire remains the complete mutation entry point.
func (c *Resources) CloudClonePlan(ctx context.Context, in CloudAcquireInput) (string, cloud.Plan, error) {
    if in.CloneFrom == nil {
        return "", cloud.Plan{}, cloudConfigError()
    }
    local, err := c.planAcquisition(ctx, in, nil)
    if err != nil {
        return "", cloud.Plan{}, err
    }
    if c.Cloud == nil {
        return local.name, local.plan, fault.New("CLOUD_FAILED", "cloud_failed", nil)
    }
    plan, err := c.resolveClone(ctx, in, local)
    return local.name, plan, err
}

// CloudAcquire coordinates authorization, durable allocation, binding and readiness.
// A failed readiness check keeps the same resource and receipt; it never allocates a replacement.
func (c *Resources) CloudAcquire(ctx context.Context, in CloudAcquireInput, approve ApproveCloud, emit func(cloud.Event) error) (result AcquisitionResult, err error) {
    if in.DryRun {
        preview, err := c.CloudPreview(ctx, in)
        result.Preview = &preview
        return result, err
    }
    notify, err := resolveWebhook(c.Settings.Notify, config.ProjectNotifySettings{}, in.Webhook, nil)
    if err != nil {
        return result, err
    }
    checkTarget := func() error {
        current, err := c.Config.Load()
        if err != nil {
            return err
        }
        return checkAcquisitionTarget(current.Targets, in)
    }
    local, err := c.planAcquisition(ctx, in, checkTarget)
    if err != nil {
        return result, err
    }
    if c.Cloud == nil {
        return result, fault.New("CLOUD_FAILED", "cloud_failed", nil)
    }
    name, a, plan, sourceBinding := local.name, local.account, local.plan, local.source
    if sourceBinding != nil {
        plan, err = c.resolveClone(ctx, in, local)
        if err != nil {
            return result, err
        }
    }
    result.Plan = &plan
    autoDetectRemote := !in.RemoteBaseExplicit && local.remoteBase == DefaultRemoteBase
    if err = cloud.ValidateAcquisition(plan, a.Credential.Mode); err != nil {
        return result, err
    }
    if a.Provider == "autodl" && (plan.Continuous || plan.OfferID != "") && plan.Clone == nil {
        if err := c.populateImageCompatibility(ctx, name, a, nil, &plan, true, true); err != nil {
            return result, err
        }
    }
    var accountInfo *cloud.AccountInfo
    if a.Provider == "colab" {
        if p, openErr := c.Cloud.Open(ctx, name, a, plan.Product); openErr == nil {
            if insp, ok := p.(cloud.AccountInspector); ok {
                if info, infoErr := insp.AccountInfo(ctx); infoErr == nil {
                    accountInfo = &info
                }
            }
        }
    }
    if err = approveCloud(ctx, in.Yes, approve, CloudApproval{Operation: "acquire", Plan: &plan, Account: name, Product: plan.Product, Target: in.Name, Replace: in.Replace, ReleaseSource: in.ReleaseSource, AccountInfo: accountInfo}); err != nil {
        return result, err
    }
    if notify.URL != "" {
        defer func() {
            payload := webhook.Payload{Event: "cloud.acquire.ready", Target: in.Name, Status: "ready"}
            if err != nil {
                payload.Event, payload.Status = "cloud.acquire.failed", "failed"
                var f *fault.Error
                if errors.As(err, &f) {
                    payload.Reason = f.Code
                }
            }
            // The foreground command still gets one bounded delivery attempt
            // when the acquisition context was canceled.
            send, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
            defer cancel()
            _ = webhook.Send(send, nil, notify, payload)
        }()
    }
    if a.Provider == "autodl" && plan.Clone == nil {
        explicitImage := in.Plan.Explicit.AutoDL.Image != nil || in.Plan.Explicit.AutoDL.PrivateImageUUID != nil
        if err := c.populateImageCompatibility(ctx, name, a, nil, &plan, false, explicitImage); err != nil {
            return result, err
        }
    }
    if emit != nil {
        if err := emit(cloud.Event{Type: "authorized", At: time.Now().UTC(), Plan: &plan, Account: name, Target: in.Name}); err != nil {
            return result, err
        }
    }
    var observation *cloud.SearchResult
    observe := func(event cloud.Event) error {
        if event.Observation != nil {
            observation = event.Observation
        }
        if emit != nil {
            return emit(event)
        }
        return nil
    }
    r, err := c.Cloud.Acquire(ctx, cloud.AcquireInput{Account: name, Settings: a, Target: in.Name, RemoteBase: local.remoteBase, RemoteBaseExplicit: in.RemoteBaseExplicit, Replace: in.Replace, Plan: plan, Limit: in.Limit, AllowUnquoted: in.AllowUnquoted, CheckTarget: checkTarget}, observe)
    result.Acquisition = &CloudAcquisition{Receipt: r, Observation: observation}
    if err != nil {
        if plan.Clone != nil {
            var f *fault.Error
            if errors.As(err, &f) && f.Code == "NO_STOCK" {
                copied := *f
                copied.Hint = "cloud_clone_no_stock_hint"
                err = &copied
            }
        }
        return result, err
    }
    if r.Instance == nil {
        return result, fault.New("CLOUD_UNCONFIRMED", "cloud_unconfirmed", nil)
    }
    b := cloud.Binding{Ref: *r.Instance, Settings: a}
    if plan.Shutdown != nil {
        ready := local.readyTimeout
        if ready == 0 && !in.ReadyTimeoutExplicit {
            ready = 2 * time.Minute
        }
        scheduled, e := c.Cloud.Schedule(ctx, b, *plan.Shutdown, "", ready, nil)
        r.Shutdown = scheduled.ShutdownSummary()
        result.Acquisition.Receipt = r
        if e != nil {
            return result, e
        }
    }
    bound, err := c.bindCloud(ctx, in.Name, b, local.remoteBase, in.Replace, autoDetectRemote, local.readyTimeout, plan.Clone, emit)
    bound.Request = &r
    bound.Observation = observation
    result.Binding = &bound
    if err != nil {
        return result, err
    }
    if err = c.Cloud.MarkReady(ctx, r.ID, b.Ref); err != nil {
        return result, err
    }
    r.Status = "ready"
    result.Acquisition.Receipt = r
    if in.ReleaseSource && sourceBinding != nil && sourceBinding.Ref != b.Ref {
        rel, relErr := c.Cloud.Release(ctx, *sourceBinding)
        result.SourceRelease = &rel
        bound.SourceRelease = &rel
        result.Binding = &bound
        if relErr != nil {
            return result, relErr
        }
        if emit != nil {
            if err := emit(cloud.Event{Type: "source_released", At: time.Now().UTC(), Instance: &sourceBinding.Ref, RequestID: rel.ID, Target: in.Name}); err != nil {
                return result, err
            }
        }
    }
    return result, nil
}
