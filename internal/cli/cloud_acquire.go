package cli

import (
    "context"
    "encoding/csv"
    "errors"
    "fmt"
    "slices"
    "sort"
    "strconv"
    "strings"
    "time"
    "unicode"

    "github.com/elebirds/loaf/internal/cli/prompt"
    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
)

func cloudPointer[T any](v T) *T { return &v }

func (c *invocation) acquireInput() (client.CloudAcquireInput, error) {
    g, v := c.grammar.Cloud, c.grammar.Cloud.Acquire
    plan, err := v.ResourceFlags.plan(g.Product)
    offer, offset, decodeErr := decodeOfferSelection(v.Offer)
    if decodeErr != nil {
        return client.CloudAcquireInput{}, fault.Invalid("--offer", "invalid_value", "cloud_config")
    }
    plan.InventoryOffset = offset
    plan.Explicit.Continuous = v.Continuous
    remoteBase := client.DefaultRemoteBase
    remoteExplicit := false
    if v.RemoteDir != nil {
        remoteBase = *v.RemoteDir
        remoteExplicit = true
    }
    readyTimeout := 5 * time.Minute
    readyExplicit := false
    if v.ReadyTimeout != nil {
        readyTimeout = *v.ReadyTimeout
        readyExplicit = true
    } else if v.CloneFrom != nil {
        readyTimeout = client.DefaultCloneReadyTimeout
    }
    shutdown, e := shutdownPlan(v.ShutdownAfter, v.ShutdownAt, nil, nil)
    if e != nil {
        return client.CloudAcquireInput{}, e
    }
    var disk int
    if v.DataDisk != nil {
        disk, e = dataDiskSize(*v.DataDisk)
        if e != nil {
            return client.CloudAcquireInput{}, e
        }
    }
    return client.CloudAcquireInput{
        Shutdown: shutdown, DataDiskGB: disk,
        Select:               client.CloudSelect{Account: g.Account, Product: g.Product},
        Plan:                 plan,
        Name:                 v.Name,
        Limit:                v.Limit,
        CloneFrom:            v.CloneFrom,
        Replace:              v.Replace,
        ReleaseSource:        v.ReleaseSource,
        Yes:                  v.Yes,
        AllowUnquoted:        v.AllowUnquoted,
        RemoteBase:           remoteBase,
        RemoteBaseExplicit:   remoteExplicit,
        ReadyTimeout:         readyTimeout,
        ReadyTimeoutExplicit: readyExplicit,
        OfferID:              offer,
        DryRun:               v.DryRun,
        Webhook:              v.Webhook,
    }, err
}

func acquisitionData(result client.AcquisitionResult) any {
    if result.Preview != nil {
        return *result.Preview
    }
    if result.Binding != nil {
        return *result.Binding
    }
    if result.Acquisition != nil {
        return *result.Acquisition
    }
    if result.Plan != nil {
        return *result.Plan
    }
    return nil
}

func (c *invocation) acquireOnce(ctx context.Context, in client.CloudAcquireInput, approvals ...client.ApproveCloud) (client.AcquisitionResult, error) {
    feedback := &cloudFeedback{call: c, mode: c.grammar.Cloud.Acquire.Progress}
    var approval client.ApproveCloud
    if c.interactiveInput() {
        approval = c.approveCloud
    }
    if len(approvals) > 0 {
        approval = approvals[0]
    }
    return c.app.Resources.CloudAcquire(ctx, in, approval, feedback.emit)
}

// acquireCloud runs direct acquisition when non-interactive/--yes/--dry-run,
// or a streamlined 4-step inline prompt flow when invoked with -i.
func (c *invocation) acquireCloud(ctx context.Context) (any, error) {
    in, err := c.acquireInput()
    if err != nil {
        return nil, err
    }
    if !c.interactiveInput() || in.Yes || in.DryRun {
        if !in.Yes && !in.DryRun && c.ui && !c.options.Interactive {
            return nil, fault.Invalid("--interactive", "invalid_value", "ui_terminal_required")
        }
        if in.Name == "" {
            return nil, fault.Invalid("name", "missing_argument", "cloud_name_required")
        }
        result, e := c.acquireOnce(ctx, in)
        return acquisitionData(result), e
    }
    in, preview, edited, err := c.acquireInteractiveFlow(ctx, in)
    if err != nil {
        if errors.Is(err, prompt.ErrCanceled) || errors.Is(err, context.Canceled) {
            c.output.cloudDeclined = true
            if preview.Plan.Requirements.GPUCount > 0 {
                return preview.Plan, err
            }
        }
        return nil, err
    }
    if preview.Account != "" {
        c.output.cloudContext = &cloudContext{Account: preview.Account, Product: preview.Plan.Product, Target: in.Name}
    }
    if cmd, cmdErr := commandDisplay(cloudPlanCommand(in, preview)); cmdErr == nil {
        fmt.Fprintf(c.output.err, "\n%s\n  %s\n\n", c.output.locale.Text("cloud_ui_equivalent_command"), cmd)
    }
    if edited {
        save, saveErr := c.input.Confirm(ctx, c.output.locale.Text("cloud_ui_save_profile_prompt"), "", false, c.output.locale.Text("yes"), c.output.locale.Text("no"))
        if saveErr != nil {
            if errors.Is(saveErr, prompt.ErrCanceled) || errors.Is(saveErr, context.Canceled) {
                c.output.cloudDeclined = true
                return preview.Plan, saveErr
            }
            return nil, saveErr
        }
        if save {
            profileName, nameErr := c.input.Input(ctx, c.output.locale.Text("cloud_ui_profile_name"), "", in.Name, in.Name, func(v string) error {
                if !config.ValidName(v) {
                    return errors.New(c.output.locale.Text("ux_a_name_invalid"))
                }
                return nil
            })
            if nameErr != nil {
                return nil, nameErr
            }
            if _, err := c.app.Resources.SaveResolvedCloudProfile(ctx, profileName, in.Plan, in.Select, true); err != nil {
                return nil, err
            }
        }
    }
    result, e := c.acquireOnce(ctx, in)
    return acquisitionData(result), e
}

func (c *invocation) acquireInteractiveFlow(ctx context.Context, in client.CloudAcquireInput) (client.CloudAcquireInput, client.CloudPreview, bool, error) {
    r, l := c.app.Resources, c.output.locale
    if err := c.ensureCloudAccount(ctx, &in); err != nil {
        return in, client.CloudPreview{}, false, err
    }
    aliasExplicit := in.Name != ""
    if in.Name == "" {
        in.Name = nextCloudAlias(r.Settings.Targets)
    }
    preview, previewErr := r.CloudPreview(ctx, in)
    complete := previewErr == nil && preview.Plan.HasComputeBudget()
    // Step 1: New instance vs Clone from existing cloud machine.
    if !complete && in.CloneFrom == nil {
        cloudTargets := cloudTargetAliases(r.Settings.Targets)
        if len(cloudTargets) > 0 {
            mode, err := c.input.Select(ctx, l.Text("cloud_step_mode"), "", []prompt.Choice{
                {Label: l.Text("cloud_mode_new"), Value: "new"},
                {Label: l.Text("cloud_mode_clone"), Value: "clone"},
            }, "new")
            if err != nil {
                return in, preview, true, err
            }
            if mode == "clone" {
                choices := make([]prompt.Choice, 0, len(cloudTargets))
                for _, alias := range cloudTargets {
                    ref := r.Settings.Targets[alias].Cloud.Ref
                    choices = append(choices, prompt.Choice{Label: fmt.Sprintf("%s (%s)", alias, ref.ID), Value: alias})
                }
                src, err := c.input.Select(ctx, l.Text("cloud_step_clone_source"), "", choices, cloudTargets[0])
                if err != nil {
                    return in, preview, true, err
                }
                in.CloneFrom = cloudPointer(src)
                if !in.ReadyTimeoutExplicit {
                    in.ReadyTimeout = client.DefaultCloneReadyTimeout
                }
            }
        }
    }
    // Step 2: GPU / Region / Budget & wait policy.
    if in.CloneFrom == nil && in.Select.Product == nil && preview.Plan.Product != "" {
        in.Select.Product = cloudPointer(preview.Plan.Product)
    }
    if in.CloneFrom != nil {
        account, plan, err := r.CloudClonePlan(ctx, in)
        if err != nil {
            return in, preview, true, err
        }
        in.Select.Account = cloudPointer(account)
        if in.Select.Product == nil {
            in.Select.Product = cloudPointer(plan.Product)
        }
        live := preview
        live.Account, live.Plan = account, plan
        changed, err := c.acquireCloneGPU(ctx, &in, &live)
        if err != nil {
            return in, live, true, err
        }
        if complete {
            if changed {
                preview, err = r.CloudPreview(ctx, in)
            }
            return in, preview, changed, err
        }
        preview = live
    } else if complete {
        return in, preview, false, nil
    }
    if err := c.acquireStepCompute(ctx, &in, &preview); err != nil {
        return in, preview, true, err
    }
    // Step 3: Image (new only; clone skips) + target alias.
    if in.CloneFrom == nil && in.Plan.Explicit.AutoDL.Image == nil && in.Plan.Explicit.AutoDL.PrivateImageUUID == nil && preview.Plan.AutoDL.Image == "" && preview.Plan.AutoDL.PrivateImageUUID == "" {
        if err := c.acquireStepImage(ctx, &in); err != nil {
            return in, preview, true, err
        }
    }
    if !aliasExplicit {
        defaultAlias := in.Name
        if in.CloneFrom != nil {
            if _, exists := r.Settings.Targets[*in.CloneFrom]; exists {
                defaultAlias = *in.CloneFrom
            }
        }
        alias, err := c.input.Input(ctx, l.Text("cloud_step_alias"), "", defaultAlias, defaultAlias, func(v string) error {
            if !config.ValidName(v) {
                return errors.New(l.Text("ux_a_name_invalid"))
            }
            return nil
        })
        if err != nil {
            return in, preview, true, err
        }
        in.Name = alias
    }
    if !in.Replace {
        if _, exists := r.Settings.Targets[in.Name]; exists {
            replace, err := c.input.Confirm(ctx, l.Text("cloud_step_replace", map[string]any{"Target": in.Name}), "", in.CloneFrom != nil && *in.CloneFrom == in.Name, l.Text("yes"), l.Text("no"))
            if err != nil {
                return in, preview, true, err
            }
            in.Replace = replace
        }
    }
    if in.CloneFrom != nil && !in.ReleaseSource {
        releaseSource, err := c.input.Confirm(ctx, l.Text("cloud_step_release_source"), "", false, l.Text("yes"), l.Text("no"))
        if err != nil {
            return in, preview, true, err
        }
        in.ReleaseSource = releaseSource
    }
    finalPreview, err := r.CloudPreview(ctx, in)
    if err != nil && finalPreview.Plan.Requirements.GPUCount == 0 {
        return in, preview, true, err
    }
    if finalPreview.Account != "" {
        preview = finalPreview
    }
    return in, preview, true, nil
}

func (c *invocation) ensureCloudAccount(ctx context.Context, in *client.CloudAcquireInput) error {
    r, l := c.app.Resources, c.output.locale
    accounts := r.Settings.Cloud.Accounts
    name := r.Settings.Cloud.DefaultAccount
    frozenSource := false
    if in.CloneFrom != nil {
        if t, ok := r.Settings.Targets[*in.CloneFrom]; ok && t.Cloud != nil {
            name = t.Cloud.Ref.Account
            frozenSource = true
        }
    }
    if in.Select.Account != nil {
        name = *in.Select.Account
        if _, ok := accounts[name]; !ok && !frozenSource {
            return fault.New("BAD_CONFIG", "cloud_account_unknown", nil)
        }
    }
    if name == "" {
        names := make([]string, 0, len(accounts))
        for n := range accounts {
            names = append(names, n)
        }
        sort.Strings(names)
        switch len(names) {
        case 0:
            name = "__login"
        case 1:
            name = names[0]
        default:
            choices := make([]prompt.Choice, 0, len(names)+1)
            for _, n := range names {
                choices = append(choices, prompt.Choice{Label: n, Value: n})
            }
            choices = append(choices, prompt.Choice{Label: l.Text("cloud_wizard_login"), Value: "__login"})
            picked, err := c.input.Select(ctx, l.Text("cloud_wizard_account"), "", choices, names[0])
            if err != nil {
                return err
            }
            name = picked
        }
    }
    if name == "__login" || name == "" {
        v, err := c.input.Input(ctx, l.Text("cloud_wizard_account_name"), "", "main", "", func(v string) error {
            if !config.ValidName(v) {
                return errors.New(l.Text("cloud_name_required"))
            }
            return nil
        })
        if err != nil {
            return err
        }
        if _, err := c.loginRequest(ctx, client.LoginInput{Name: v, Product: copyCloudValue(in.Select.Product), Remember: true}); err != nil {
            return err
        }
        name = v
    }
    in.Select.Account = cloudPointer(name)
    return nil
}

func (c *invocation) acquireStepCompute(ctx context.Context, in *client.CloudAcquireInput, preview *client.CloudPreview) error {
    l := c.output.locale
    if in.CloneFrom == nil {
        if err := c.acquireNewGPUAndRegion(ctx, in, preview); err != nil {
            return err
        }
    }
    if in.Plan.Explicit.MaxComputeHourlyPrice == nil && !preview.Plan.HasComputeBudget() {
        raw, err := c.input.Input(ctx, l.Text("cloud_step_budget"), "", "3.00", "", func(v string) error {
            trimmed := strings.TrimSpace(v)
            if _, parseErr := cloud.ParseMoney(trimmed, "CNY"); parseErr != nil {
                return errors.New(l.Text("cloud_config"))
            }
            return nil
        })
        if err != nil {
            return err
        }
        in.Plan.Explicit.MaxComputeHourlyPrice = cloudPointer(strings.TrimSpace(raw))
    }
    if in.Plan.Explicit.Continuous == nil && in.Plan.Explicit.WaitTimeout == nil && in.OfferID == "" {
        waitMode, err := c.input.Select(ctx, l.Text("cloud_step_wait"), "", []prompt.Choice{
            {Label: l.Text("cloud_wait_mode_30m"), Value: "30m"},
            {Label: l.Text("cloud_wait_mode_continuous"), Value: "continuous"},
            {Label: l.Text("cloud_wait_mode_once"), Value: "0s"},
        }, "30m")
        if err != nil {
            return err
        }
        if waitMode == "continuous" {
            in.Plan.Explicit.Continuous = cloudPointer(true)
        } else {
            in.Plan.Explicit.Continuous = cloudPointer(false)
            in.Plan.Explicit.WaitTimeout = cloudPointer(waitMode)
        }
    }
    return nil
}

func (c *invocation) acquireNewGPUAndRegion(ctx context.Context, in *client.CloudAcquireInput, preview *client.CloudPreview) error {
    r, l := c.app.Resources, c.output.locale
    fmt.Fprintln(c.output.err, l.Text("cloud_loading_catalog"))
    gpuPage, err := r.CloudCatalog(ctx, in.Select, cloud.CatalogInput{Category: "gpu", Limit: 1000})
    if err != nil {
        return err
    }
    regionPage, err := r.CloudCatalog(ctx, in.Select, cloud.CatalogInput{Category: "region", Limit: 1000})
    if err != nil {
        return err
    }
    c.output.regionCatalog = regionPage.Items
    req, explicit := preview.Plan.Requirements, &in.Plan.Explicit
    if explicit.GPUModels == nil && len(req.GPUModels) == 0 && len(req.Pool) == 0 && len(explicit.Pool) == 0 && len(gpuPage.Items) > 0 {
        explicit.GPUModels, err = c.chooseGPUModels(ctx, "cloud_step_gpu", gpuPage.Items, nil)
        if err != nil {
            return err
        }
    }
    if explicit.GPUCount == nil {
        explicit.GPUCount, err = c.chooseGPUCount(ctx, req.GPUCount, 8)
        if err != nil {
            return err
        }
    }
    if explicit.Regions == nil && len(regionPage.Items) > 0 {
        var current []string
        if src := preview.Sources["regions"]; src != "" && src != "builtin" {
            current = req.Regions
            if current == nil {
                current = []string{}
            }
        }
        menu := newRegionMenu(regionPage.Items, current, l)
        picked, err := c.input.MultiSelect(ctx, l.Text("cloud_step_region"), "", menu.choices, menu.selected)
        if err != nil {
            return err
        }
        explicit.Regions = menu.expand(picked)
    }
    return nil
}

func (c *invocation) acquireCloneGPU(ctx context.Context, in *client.CloudAcquireInput, preview *client.CloudPreview) (bool, error) {
    if in.OfferID != "" {
        return false, nil
    }
    l := c.output.locale
    req, explicit := &preview.Plan.Requirements, &in.Plan.Explicit
    inherited := func(field string) bool {
        switch preview.Sources[field] {
        case "", "builtin", "clone_source (pending)":
            return true
        }
        return false
    }
    chooseModel := explicit.GPUModels == nil && explicit.Pool == nil && len(req.Pool) == 0 && inherited("gpu_models")
    chooseCount := explicit.GPUCount == nil && inherited("gpu_count")
    if !chooseModel && !chooseCount {
        return false, nil
    }
    models := req.GPUModels
    if len(req.Pool) > 0 {
        models = cloudPoolStrings(req.Pool)
    }
    spec := cloudGPUSpec(l, strings.Join(models, " / "), req.GPUCount)
    choices := []prompt.Choice{{Label: l.Text("cloud_clone_gpu_keep", map[string]any{"Value": spec}), Value: "keep"}}
    if chooseModel {
        choices = append(choices,
            prompt.Choice{Label: l.Text("cloud_clone_gpu_models"), Value: "models"},
            prompt.Choice{Label: l.Text("cloud_clone_gpu_pool"), Value: "pool"})
    }
    if chooseCount {
        choices = append(choices, prompt.Choice{Label: l.Text("cloud_clone_gpu_count"), Value: "count"})
    }
    mode, err := c.input.Select(ctx, l.Text("cloud_step_clone_gpu"), "", choices, "keep")
    if err != nil || mode == "keep" {
        return false, err
    }
    switch mode {
    case "models":
        fmt.Fprintln(c.output.err, l.Text("cloud_loading_catalog"))
        page, err := c.app.Resources.CloudCloneCatalog(ctx, in.Select, *in.CloneFrom, cloud.CatalogInput{Category: "gpu", Limit: 1000})
        if err != nil {
            return false, err
        }
        if len(page.Items) == 0 {
            return false, fault.Invalid("--gpu-model", "missing_argument", "cloud_clone_gpu_catalog_empty")
        }
        picked, err := c.chooseGPUModels(ctx, "cloud_step_clone_models", page.Items, req.GPUModels)
        if err != nil {
            return false, err
        }
        if len(picked) != 0 {
            explicit.GPUModels = picked
        }
    case "pool":
        var tiers []cloud.PoolTier
        _, err := c.input.Input(ctx, l.Text("cloud_step_clone_pool"), l.Text("cloud_step_clone_pool_hint"), "", "", func(raw string) error {
            entries, err := csv.NewReader(strings.NewReader(raw)).Read()
            if err == nil {
                tiers, err = cloud.ParsePool(entries)
            }
            if err != nil {
                return errors.New(l.Text("cloud_config"))
            }
            return nil
        })
        if err != nil {
            return false, err
        }
        explicit.Pool = cloudPoolStrings(tiers)
        req.Pool = tiers // The budget step can use caps just entered here.
    }
    if chooseCount {
        explicit.GPUCount, err = c.chooseGPUCount(ctx, req.GPUCount, 64)
        if err != nil {
            return false, err
        }
    }
    return explicit.GPUModels != nil || explicit.Pool != nil || chooseCount, nil
}

func (c *invocation) chooseGPUModels(ctx context.Context, label string, items []cloud.CatalogItem, defaults []string) ([]string, error) {
    choices := make([]prompt.Choice, 0, len(items))
    for _, item := range items {
        label := item.Name
        if label == "" {
            label = item.ID
        }
        choices = append(choices, prompt.Choice{Label: label, Value: item.ID})
    }
    return c.input.MultiSelect(ctx, c.output.locale.Text(label), "", choices, defaults)
}

func (c *invocation) chooseGPUCount(ctx context.Context, count, maxCount int) (*int, error) {
    initial := strconv.Itoa(max(count, 1))
    var chosen int
    title := c.output.locale.Text("cloud_step_gpu_count", map[string]any{"Max": maxCount})
    _, err := c.input.Input(ctx, title, "", initial, initial, func(v string) error {
        n, err := parseCloudInteger(v)
        if err != nil || n < 1 || n > maxCount {
            return errors.New(c.output.locale.Text("cloud_config"))
        }
        chosen = n
        return nil
    })
    if err != nil {
        return nil, err
    }
    return &chosen, nil
}

func (c *invocation) acquireStepImage(ctx context.Context, in *client.CloudAcquireInput) error {
    r, l := c.app.Resources, c.output.locale
    fmt.Fprintln(c.output.err, l.Text("cloud_loading_images"))
    page, err := r.CloudCatalog(ctx, in.Select, cloud.CatalogInput{Category: "image", Kind: "base", Limit: 200})
    if err != nil {
        return err
    }
    var privateItems []cloud.CatalogItem
    if privPage, pErr := r.CloudCatalog(ctx, in.Select, cloud.CatalogInput{Category: "image", Kind: "private", Limit: 100}); pErr == nil {
        privateItems = privPage.Items
    }
    if len(page.Items) == 0 && len(privateItems) == 0 {
        return fault.Invalid("--image", "missing_argument", "cloud_image_required")
    }
    choices := make([]prompt.Choice, 0, len(privateItems)+len(page.Items))
    imageNames := map[string]string{}
    for _, item := range privateItems {
        label := item.Name
        if label == "" {
            label = item.ID
        }
        val := "private:" + item.ID
        choices = append(choices, prompt.Choice{Label: fmt.Sprintf("[%s] %s", l.Text("cloud_image_private"), label), Value: val})
        imageNames[val] = item.Name
    }
    items := rankCloudImages(page.Items, recentCloudImages(r))
    for _, item := range items {
        label := item.Name
        if label == "" {
            label = item.ID
        }
        val := "base:" + item.ID
        choices = append(choices, prompt.Choice{Label: label, Value: val})
        imageNames[val] = item.Name
    }
    picked, err := c.input.Select(ctx, l.Text("cloud_step_image"), "", choices, choices[0].Value)
    if err != nil {
        return err
    }
    if id, ok := strings.CutPrefix(picked, "private:"); ok {
        in.Plan.Explicit.AutoDL.PrivateImageUUID = cloudPointer(id)
    } else {
        id = strings.TrimPrefix(picked, "base:")
        in.Plan.Explicit.AutoDL.Image = cloudPointer(id)
    }
    in.Plan.ImageName = imageNames[picked]
    return nil
}

func recentCloudImages(r *client.Resources) []string {
    seen := map[string]bool{}
    recent := []string{}
    if r == nil || r.Cloud == nil {
        return recent
    }
    receipts, err := r.Cloud.Receipts.List()
    if err != nil {
        return recent
    }
    for _, receipt := range receipts {
        if len(recent) == 3 {
            break
        }
        img := receipt.Plan.AutoDL.Image
        if img != "" && !seen[img] {
            seen[img] = true
            recent = append(recent, img)
        }
    }
    return recent
}

// rankCloudImages pins recently used images first, then common PyTorch/CUDA bases.
func rankCloudImages(items []cloud.CatalogItem, recent []string) []cloud.CatalogItem {
    recentOrder := map[string]int{}
    for i, id := range recent {
        recentOrder[id] = i + 1
    }
    ranked := slices.Clone(items)
    sort.SliceStable(ranked, func(i, j int) bool {
        ri, rj := recentOrder[ranked[i].ID], recentOrder[ranked[j].ID]
        if ri != rj {
            if ri == 0 {
                return false
            }
            if rj == 0 {
                return true
            }
            return ri < rj
        }
        pi := strings.Contains(strings.ToLower(ranked[i].Name), "pytorch")
        pj := strings.Contains(strings.ToLower(ranked[j].Name), "pytorch")
        if pi != pj {
            return pi
        }
        return false
    })
    return ranked
}

func cloudTargetAliases(targets map[string]config.Target) []string {
    aliases := []string{}
    for name, target := range targets {
        if target.Cloud != nil {
            aliases = append(aliases, name)
        }
    }
    sort.Strings(aliases)
    return aliases
}

func nextCloudAlias(targets map[string]config.Target) string {
    alias := "gpu"
    for n := 1; ; n++ {
        if _, exists := targets[alias]; !exists {
            return alias
        }
        alias = fmt.Sprintf("gpu-%d", n)
    }
}

func copyCloudValue[T any](value *T) *T {
    if value == nil {
        return nil
    }
    result := *value
    return &result
}

func parseCloudInteger(raw string) (int, error) {
    trimmed := strings.TrimFunc(raw, unicode.IsSpace)
    if trimmed == "" {
        return 0, strconv.ErrSyntax
    }
    var b strings.Builder
    for _, r := range trimmed {
        if r >= '０' && r <= '９' {
            r = '0' + (r - '０')
        }
        b.WriteRune(r)
    }
    return strconv.Atoi(b.String())
}
