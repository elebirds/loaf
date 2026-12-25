package client

import (
    "context"
    "reflect"
    "sort"
    "strings"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
)

// CloudPreview is a local requirement plan, not a reservation or a live quote.
type CloudPreview struct {
    Account       string            `json:"account"`
    AuthMode      string            `json:"auth_mode,omitempty"`
    Target        string            `json:"target"`
    Plan          cloud.Plan        `json:"plan"`
    Sources       map[string]string `json:"sources"`
    PendingChecks []string          `json:"pending_checks"`
    CloneSource   *cloud.Ref        `json:"clone_source,omitempty"`
    Inherited     []string          `json:"inherited_pending,omitempty"`
}

// CloudPreview validates local input without credentials, network, IDs or writes.
func (c *Resources) CloudPreview(ctx context.Context, in CloudAcquireInput) (CloudPreview, error) {
    out := CloudPreview{Target: in.Name, Sources: map[string]string{}, PendingChecks: []string{"stock", "quote", "image_availability", "ssh"}}
    local, err := c.planAcquisition(ctx, in, func() error {
        return checkAcquisitionTarget(c.Settings.Targets, in)
    })
    out.Account, out.AuthMode = local.name, local.account.Credential.Mode
    if local.account.Provider == "colab" {
        out.PendingChecks = []string{"eligibility", "capacity", "proxy"}
    }
    if err != nil {
        return out, err
    }
    plan := local.plan
    out.Sources = c.resourceSources(local.layers, plan)
    if plan.DataDiskGB > 0 {
        out.Sources["data_disk_gb"] = "flags"
        delete(out.Sources, "autodl.expand_data_disk_gb")
        out.PendingChecks = append(out.PendingChecks, "free_data_disk_gb")
    }
    if plan.Shutdown != nil {
        out.Sources["shutdown"] = "flags"
        out.PendingChecks = append(out.PendingChecks, "shutdown")
    }
    if local.source != nil {
        out.CloneSource = &local.source.Ref
        out.Inherited = []string{"regions", "autodl.image", "autodl.private_image_uuid"}
        plan.AutoDL = cloud.ImageOptions{ExpandDataDiskGB: plan.AutoDL.ExpandDataDiskGB}
        if out.Sources["autodl.expand_data_disk_gb"] == "builtin" {
            out.Inherited = append(out.Inherited, "autodl.expand_data_disk_gb")
        }
        if out.Sources["gpu_models"] == "builtin" && len(plan.Requirements.GPUModels) == 0 && len(plan.Requirements.Pool) == 0 {
            out.Inherited = append(out.Inherited, "gpu_models")
        }
        if out.Sources["gpu_count"] == "builtin" {
            out.Inherited = append(out.Inherited, "gpu_count")
        }
    }
    out.Plan = plan
    if in.OfferID != "" {
        if in.Plan.Explicit.WaitTimeout == nil {
            out.Sources["wait_timeout"] = "fixed offer"
        }
        if in.Plan.Explicit.Continuous == nil {
            out.Sources["continuous"] = "fixed offer"
        }
    }
    if in.Select.Product != nil {
        out.Sources["product"] = "flag --product"
    } else if plan.Product == local.account.DefaultProduct && out.Sources["product"] == "builtin" {
        out.Sources["product"] = "account default_product"
    }
    if in.CloneFrom != nil {
        out.PendingChecks = append(out.PendingChecks, "clone_source_stopped", "clone_region", "clone_image", "clone_disk")
        for _, key := range out.Inherited {
            out.Sources[key] = "clone_source (pending)"
        }
        return out, cloud.ValidateAcquisitionWindow(plan)
    }
    return out, cloud.ValidateAcquisition(plan, out.AuthMode)
}

func (c *Resources) resourceSources(layers []resourceLayer, plan cloud.Plan) map[string]string {
    sources := map[string]string{}
    profileSources(reflect.ValueOf(cloud.Profile{}), "", "builtin", sources)
    for _, layer := range layers {
        profileSources(reflect.ValueOf(layer.profile), "", layer.name, sources)
    }
    if c.Settings.Cloud.Safety.MinCCUBalance != nil && plan.Colab.MinCCUBalance != nil && *plan.Colab.MinCCUBalance >= *c.Settings.Cloud.Safety.MinCCUBalance {
        sources["colab.min_ccu_balance"] = "user cloud.safety"
    }
    if cloud.ProviderForProduct(plan.Product) != "colab" && c.Settings.Cloud.Safety.MaxComputeHourlyPrice != "" {
        ceiling, _ := cloud.ParseMoney(c.Settings.Cloud.Safety.MaxComputeHourlyPrice, "CNY")
        if plan.Requirements.MaxComputeHourlyPrice != nil && !cloud.Less(*plan.Requirements.MaxComputeHourlyPrice, ceiling) {
            sources["max_compute_hourly_price"] = "user cloud.safety"
        }
        for _, tier := range plan.Requirements.Pool {
            if tier.MaxComputeHourlyPrice != nil && !cloud.Less(*tier.MaxComputeHourlyPrice, ceiling) {
                sources["pool"] = "user cloud.safety"
                break
            }
        }
    }
    return sources
}

func profileSources(v reflect.Value, prefix, source string, out map[string]string) {
    t := v.Type()
    for i := 0; i < v.NumField(); i++ {
        f := v.Field(i)
        key := strings.Split(t.Field(i).Tag.Get("toml"), ",")[0]
        if f.Kind() == reflect.Struct {
            profileSources(f, prefix+key+".", source, out)
        } else if source == "builtin" || (f.Kind() == reflect.Pointer || f.Kind() == reflect.Slice) && !f.IsNil() {
            out[prefix+key] = source
        }
    }
}

// CloudProfile lists the available template scopes and optionally its effective plan.
type CloudProfile struct {
    Name    string            `json:"name"`
    User    bool              `json:"user"`
    Project bool              `json:"project"`
    Plan    *cloud.Plan       `json:"plan,omitempty"`
    Sources map[string]string `json:"sources,omitempty"`
}

// CloudProfiles discovers templates without reading credentials or cloud state.
func (c *Resources) CloudProfiles(ctx context.Context, name string) ([]CloudProfile, error) {
    _, file, err := config.Discover(ctx, c.CWD)
    if err != nil {
        return nil, err
    }
    names := map[string]bool{}
    for n := range c.Settings.Resources {
        names[n] = true
    }
    for n := range file.Resources {
        names[n] = true
    }
    if name != "" && !names[name] {
        return nil, fault.New("BAD_CONFIG", "cloud_profile_unknown", nil)
    }
    keys := make([]string, 0, len(names))
    for n := range names {
        if name == "" || n == name {
            keys = append(keys, n)
        }
    }
    sort.Strings(keys)
    rows := []CloudProfile{}
    for _, n := range keys {
        _, u := c.Settings.Resources[n]
        _, p := file.Resources[n]
        row := CloudProfile{Name: n, User: u, Project: p}
        if name != "" {
            input := CloudPlanInput{Profile: n}
            layers, err := c.resourceLayers(input, file)
            if err != nil {
                return rows, err
            }
            plan, err := c.resolveResourcePlan(input, layers)
            if err != nil {
                return rows, err
            }
            row.Plan = &plan
            row.Sources = c.resourceSources(layers, plan)
        }
        rows = append(rows, row)
    }
    return rows, nil
}

// UseCloudAccount changes only the local convenience selection.
func (c *Resources) UseCloudAccount(ctx context.Context, name string, product *string) (CloudAccounts, error) {
    if err := c.Config.UseCloudAccount(ctx, name, product); err != nil {
        return CloudAccounts{}, err
    }
    settings, err := c.Config.Load()
    if err != nil {
        return CloudAccounts{}, err
    }
    c.Settings = settings
    return c.CloudAccounts()
}

// SaveCloudProfile saves explicit personal resource preferences, never approval.
func (c *Resources) SaveCloudProfile(ctx context.Context, name string, p cloud.Profile, replace bool) error {
    if err := c.Config.SaveCloudProfile(ctx, name, p, replace); err != nil {
        return err
    }
    settings, err := c.Config.Load()
    if err == nil {
        c.Settings = settings
    }
    return err
}

// SaveResolvedCloudProfile resolves local conditions without opening a provider.
func (c *Resources) SaveResolvedCloudProfile(ctx context.Context, name string, in CloudPlanInput, selection CloudSelect, replace bool) (CloudProfile, error) {
    plan, err := c.resourcePlan(ctx, in)
    if err != nil {
        return CloudProfile{}, err
    }
    if selection.Product != nil {
        plan.Product = *selection.Product
    }
    if plan.Product == "" {
        account := c.Settings.Cloud.DefaultAccount
        if selection.Account != nil {
            account = *selection.Account
        }
        if a, ok := c.Settings.Cloud.Accounts[account]; ok {
            plan.Product = a.DefaultProduct
        }
    }
    if err := c.SaveCloudProfile(ctx, name, cloud.ProfileFromPlan(plan), replace); err != nil {
        return CloudProfile{}, err
    }
    rows, err := c.CloudProfiles(ctx, name)
    if err != nil {
        return CloudProfile{}, err
    }
    return rows[0], nil
}

// RemoveCloudProfile preserves project templates, credentials and bindings.
func (c *Resources) RemoveCloudProfile(ctx context.Context, name string) ([]CloudProfile, error) {
    if err := c.Config.RemoveCloudProfile(ctx, name); err != nil {
        return nil, err
    }
    settings, err := c.Config.Load()
    if err != nil {
        return nil, err
    }
    c.Settings = settings
    return c.CloudProfiles(ctx, "")
}
