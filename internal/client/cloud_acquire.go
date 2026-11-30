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

func (c *Resources) resourcePlan(ctx context.Context, in CloudPlanInput, defaults ...cloud.Profile) (cloud.Plan, error) {
    _, file, err := config.Discover(ctx, c.CWD)
    if err != nil {
        return cloud.Plan{}, err
    }
    if in.Profile != "" {
        _, global := c.Settings.Resources[in.Profile]
        _, project := file.Resources[in.Profile]
        if !global && !project {
            return cloud.Plan{}, fault.New("BAD_CONFIG", "cloud_profile_unknown", nil)
        }
    }
    layers := append(defaults, c.Settings.Cloud.Defaults, c.Settings.Resources["default"], c.Settings.Resources[in.Profile], file.Resources["default"], file.Resources[in.Profile], in.Explicit)
    plan, err := cloud.Resolve(c.Settings.Cloud.Safety, layers...)
    plan.InventoryOffset = in.InventoryOffset
    return plan, err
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

func (c *Resources) acquisitionPlan(ctx context.Context, in CloudAcquireInput) (string, cloud.Account, cloud.Plan, *cloud.Binding, error) {
    plan, err := c.resourcePlan(ctx, in.Plan)
    if err != nil {
        return "", cloud.Account{}, plan, nil, err
    }
    if in.CloneFrom == nil {
        name, a, err := c.selectAccount(in.Select)
        plan.Product = selectedProduct(in.Select, a, plan.Product)
        plan.AutoDL.Compatibility = in.Plan.Compatibility
        plan.AutoDL.Name = in.Plan.ImageName
        plan.OfferID = in.OfferID
        applyOffer(&plan, in)
        return name, a, plan, nil, err
    }
    if err := validateCloneOptions(in); err != nil {
        return "", cloud.Account{}, plan, nil, err
    }
    if target, ok := c.Settings.Targets[*in.CloneFrom]; ok && target.Cloud == nil {
        return "", cloud.Account{}, plan, nil, fault.Invalid("--clone-from", "conflicting_arguments", "cloud_clone_options")
    }
    selection := in.Select
    if _, ok := c.Settings.Targets[*in.CloneFrom]; !ok && selection.Product == nil && plan.Product != "" {
        selection.Product = &plan.Product
    }
    sourceBinding, err := c.binding(selection, *in.CloneFrom)
    if err != nil {
        return "", cloud.Account{}, plan, nil, err
    }
    if plan.Product != "" && plan.Product != sourceBinding.Ref.Product {
        return "", cloud.Account{}, plan, nil, fault.New("BAD_CONFIG", "cloud_product_mismatch", nil)
    }
    name, a := sourceBinding.Ref.Account, sourceBinding.Settings
    if sourceBinding.Ref.Product != "standard" || a.Credential.Mode != "session" {
        return name, a, plan, nil, fault.New("UNSUPPORTED_CAPABILITY", "cloud_clone_unsupported", nil)
    }
    p, err := c.Cloud.Open(ctx, name, a, sourceBinding.Ref.Product)
    if err != nil {
        return name, a, plan, nil, cloud.Failure(err)
    }
    cloner, ok := p.(cloud.Cloner)
    if !ok {
        return name, a, plan, nil, fault.New("UNSUPPORTED_CAPABILITY", "cloud_clone_unsupported", nil)
    }
    source, err := cloner.CloneSource(ctx, sourceBinding.Ref)
    if err != nil {
        return name, a, plan, nil, cloud.Failure(err)
    }
    wait := "30m"
    defaults := cloud.Profile{WaitTimeout: &wait, AutoDL: cloud.AutoDLProfile{ExpandDataDiskGB: &source.ExpandDataDiskGB}}
    if source.GPUModel != "" && len(in.Plan.Explicit.Pool) == 0 {
        defaults.GPUModels = []string{source.GPUModel}
    }
    if source.GPUCount > 0 {
        count := source.GPUCount
        defaults.GPUCount = &count
    }
    plan, err = c.resourcePlan(ctx, in.Plan, defaults)
    if err != nil {
        return name, a, plan, nil, err
    }
    plan.Product = sourceBinding.Ref.Product
    plan, err = cloud.PrepareClone(plan, source)
    plan.OfferID = in.OfferID
    applyOffer(&plan, in)
    return name, a, plan, &sourceBinding, err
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
    name, _, plan, _, err := c.acquisitionPlan(ctx, in)
    return name, plan, err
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
    if in.ReleaseSource && in.CloneFrom == nil {
        return result, fault.Invalid("--release-source", "conflicting_arguments", "cloud_clone_options")
    }
    remoteBase := in.RemoteBase
    autoDetectRemote := !in.RemoteBaseExplicit && (remoteBase == "" || remoteBase == DefaultRemoteBase)
    if remoteBase == "" {
        remoteBase = DefaultRemoteBase
    }
    maxReady := maxReadyTimeout
    readyTimeout := in.ReadyTimeout
    if in.CloneFrom != nil {
        maxReady = MaxCloneReadyTimeout
        if !in.ReadyTimeoutExplicit && readyTimeout == 0 {
            readyTimeout = DefaultCloneReadyTimeout
        }
    }
    if !config.ValidName(in.Name) || !config.ValidRemotePath(remoteBase) || readyTimeout < 0 || readyTimeout > maxReady || in.Limit < 1 || in.Limit > 1000 {
        return result, cloudConfigError()
    }
    checkTarget := func() error {
        current, err := c.Config.Load()
        if err != nil {
            return err
        }
        if !in.Replace {
            if _, ok := current.Targets[in.Name]; ok {
                return fault.New("BAD_CONFIG", "target_exists", map[string]any{"Target": in.Name})
            }
        }
        return nil
    }
    if err := checkTarget(); err != nil {
        return result, err
    }
    name, a, plan, sourceBinding, err := c.acquisitionPlan(ctx, in)
    if err != nil {
        return result, err
    }
    result.Plan = &plan
    if in.Plan.Explicit.Continuous != nil && *in.Plan.Explicit.Continuous && in.Plan.Explicit.WaitTimeout != nil {
        return result, fault.Invalid("--continuous", "conflicting_arguments", "cloud_continuous_wait")
    }
    if err = cloud.ValidateAcquisition(plan, a.Credential.Mode); err != nil {
        return result, err
    }
    if (plan.Continuous || plan.OfferID != "") && plan.Clone == nil {
        if err := c.populateImageCompatibility(ctx, name, a, nil, &plan, true, true); err != nil {
            return result, err
        }
    }
    if err = approveCloud(ctx, in.Yes, approve, CloudApproval{Operation: "acquire", Plan: &plan, Account: name, Product: plan.Product, Target: in.Name, Replace: in.Replace, ReleaseSource: in.ReleaseSource}); err != nil {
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
    if plan.Clone == nil {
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
    r, err := c.Cloud.Acquire(ctx, cloud.AcquireInput{Account: name, Settings: a, Target: in.Name, RemoteBase: remoteBase, RemoteBaseExplicit: in.RemoteBaseExplicit, Replace: in.Replace, Plan: plan, Limit: in.Limit, AllowUnquoted: in.AllowUnquoted, CheckTarget: checkTarget}, observe)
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
    bound, err := c.bindCloud(ctx, in.Name, b, remoteBase, in.Replace, autoDetectRemote, readyTimeout, plan.Clone, emit)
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
