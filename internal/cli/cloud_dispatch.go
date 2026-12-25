package cli

import (
    "context"
    "errors"
    "fmt"
    "io"
    "strconv"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/cli/prompt"
    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/fault"
)

func dataDiskSize(raw string) (int, error) {
    value, ok := strings.CutSuffix(raw, "GB")
    size, err := strconv.Atoi(value)
    if !ok || err != nil || size <= 0 || strings.HasPrefix(value, "+") || int64(size) > 1<<33-1 {
        return 0, fault.Invalid("--data-disk", "invalid_value", "cloud_disk_size")
    }
    return size, nil
}

func shutdownPlan(after *time.Duration, at *string, extend *time.Duration, cancel *bool) (*cloud.ShutdownPlan, error) {
    if after == nil && at == nil && extend == nil && cancel == nil {
        return nil, nil
    }
    p := &cloud.ShutdownPlan{}
    if after != nil {
        p.After = after.String()
    }
    if extend != nil {
        p.Extend = extend.String()
    }
    if at != nil {
        when, err := time.Parse(time.RFC3339, *at)
        // time.Parse also accepts +24:00, which cannot be encoded in JSON.
        _, offset := when.Zone()
        if err != nil || offset <= -24*3600 || offset >= 24*3600 || when.Format(time.RFC3339) != *at && when.Format("2006-01-02T15:04:05-07:00") != *at {
            return nil, fault.Invalid("shutdown", "invalid_value", "cloud_timer_time")
        }
        p.At = &when
    }
    if cancel != nil {
        if !*cancel {
            return nil, fault.Invalid("--cancel-schedule", "invalid_value", "cloud_timer_options")
        }
        p.Cancel = true
    }
    return p, p.Validate("standard", true)
}

func cloudInstanceID(id string) (string, error) {
    if id == "" {
        return "", fault.Invalid("instance", "missing_argument", "cloud_instance_required")
    }
    return id, nil
}

func (c *invocation) cloud(ctx context.Context, path string) (data any, err error) {
    defer func() {
        if actionErr := c.cloudNavigation(path, data, err); actionErr != nil {
            err = errors.Join(err, actionErr)
        }
    }()
    g, p, r := c.grammar.Cloud, c.output, c.app.Resources
    selectInput := client.CloudSelect{Account: g.Account, Product: g.Product}
    if g.Product != nil && !cloud.ValidProduct(*g.Product) {
        return nil, fault.New("BAD_CONFIG", "cloud_config", nil)
    }
    var approval client.ApproveCloud
    if c.interactiveInput() {
        approval = c.approveCloud
    }
    switch path {
    case "cloud profile save":
        v := g.Profile.Save
        plan, e := v.ResourceFlags.plan(g.Product)
        if e != nil {
            return nil, e
        }
        row, e := r.SaveResolvedCloudProfile(ctx, v.Name, plan, selectInput, v.Replace)
        return cloudProfilesResult{Profiles: []client.CloudProfile{row}}, e
    case "cloud profile remove":
        v := g.Profile.Remove
        if !v.Yes {
            if !c.interactiveInput() {
                if c.ui && !c.options.Interactive {
                    return nil, fault.Invalid("--interactive", "invalid_value", "ui_terminal_required")
                }
                return nil, fault.Invalid("--yes", "missing_argument", "cloud_confirm_required")
            }
            accepted, e := c.input.Confirm(ctx, p.locale.Text("cloud_profile_remove_confirm", map[string]any{"Target": v.Name}), "", false, p.locale.Text("yes"), p.locale.Text("no"))
            if e != nil {
                return nil, e
            }
            if !accepted {
                return nil, prompt.ErrCanceled
            }
        }
        rows, e := r.RemoveCloudProfile(ctx, v.Name)
        return cloudProfilesResult{Profiles: rows}, e
    case "cloud account use":
        return complete(r.UseCloudAccount(ctx, g.AccountCommands.Use.Name, g.Product))
    case "cloud profile list", "cloud profile show":
        name := ""
        if path == "cloud profile show" {
            name = g.Profile.Show.Name
        }
        rows, e := r.CloudProfiles(ctx, name)
        return cloudProfilesResult{Profiles: rows}, e
    case "cloud catalog gpu", "cloud catalog region", "cloud catalog image":
        v := g.Catalog.GPU
        category, kind := "gpu", ""
        if path == "cloud catalog region" {
            v = g.Catalog.Region
            category = "region"
        }
        if path == "cloud catalog image" {
            v = g.Catalog.Image.catalogQuery
            kind = g.Catalog.Image.Kind
            category = "image"
        }
        return r.CloudCatalog(ctx, selectInput, cloud.CatalogInput{Category: category, Kind: kind, Query: v.Query, Limit: v.Limit})
    case "cloud account list":
        return complete(r.CloudAccounts())
    case "cloud account add":
        v := g.AccountCommands.Add
        provider := v.Provider
        if provider == "" {
            provider = "autodl"
        }
        authMode := v.Auth
        product := "standard"
        if provider == "colab" {
            if authMode == "" || authMode == "session" {
                authMode = "adc"
            }
            if v.QuotaProject != "" || authMode == "adc" {
                product = "api"
            } else {
                product = "tun"
            }
        }
        if g.Product != nil {
            product = *g.Product
        }
        account := cloud.Account{
            Provider:       provider,
            DefaultProduct: product,
            Credential:     cloud.CredentialRef{Mode: authMode, Env: v.TokenEnv},
            AppVersion:     v.AppVersion,
            QuotaProject:   v.QuotaProject,
        }
        return complete(r.AddCloudAccount(ctx, client.CloudAccountInput{Name: v.Name, Account: account, Replace: v.Replace, Default: v.Default}))
    case "cloud account remove":
        return complete(r.RemoveCloudAccount(ctx, g.AccountCommands.Remove.Name))
    case "cloud login":
        return c.login(ctx)
    case "cloud logout":
        return complete(r.Logout(ctx, g.Logout.Name))
    case "cloud list":
        return complete(r.CloudList(ctx, selectInput, g.List.Limit))
    case "cloud info":
        id, e := cloudInstanceID(g.Info.ID)
        if e != nil {
            return nil, e
        }
        return complete(r.CloudInfo(ctx, client.CloudInstanceInput{Select: selectInput, ID: id}))
    case "cloud credentials":
        return complete(r.CloudCredentials(ctx, client.CloudInstanceInput{Select: selectInput, ID: g.Credentials.ID, ShowPassword: g.Credentials.ShowPassword || g.Credentials.ShowToken}))
    case "cloud restart":
        v := g.Restart
        result, e := r.CloudRestart(ctx, client.CloudPowerInput{ID: v.ID, Select: selectInput, Yes: v.Yes, Wait: v.Wait, Policy: c.policy, MaxComputeHourlyPrice: v.MaxComputeHourlyPrice}, approval)
        if result.Instance == nil {
            return nil, e
        }
        return result, e
    case "cloud resize":
        v := g.Resize
        size, e := dataDiskSize(v.DataDisk)
        if e != nil {
            return nil, e
        }
        var wait time.Duration
        if v.Wait != nil {
            wait = *v.Wait
        }
        if v.Wait != nil && !v.Restart {
            return nil, fault.Invalid("--wait", "conflicting_arguments", "cloud_restart_options")
        }
        result, e := r.CloudResize(ctx, client.CloudResizeInput{Select: selectInput, Restart: v.Restart, Wait: wait, Policy: c.policy, MaxComputeHourlyPrice: v.MaxComputeHourlyPrice, ID: v.ID, DataDiskGB: size, Quote: v.Quote, Yes: v.Yes, MaxStorageDailyPrice: v.MaxStorageDailyPrice}, approval)
        if result.Instance == nil {
            return nil, e
        }
        return result, e
    case "cloud start", "cloud stop":
        v := g.Stop.powerCommand
        input := client.CloudPowerInput{Select: selectInput, Policy: c.policy, Start: path == "cloud start"}
        if input.Start {
            input.Shutdown, err = shutdownPlan(g.Start.ShutdownAfter, g.Start.ShutdownAt, nil, nil)
            v = g.Start.powerCommand
            input.NoGPU, input.MaxComputeHourlyPrice, input.Webhook = g.Start.NoGPU, g.Start.MaxComputeHourlyPrice, g.Start.Webhook
            if g.Start.WaitGPU != nil {
                if input.NoGPU {
                    return nil, fault.Invalid("--wait-gpu", "conflicting_arguments", "cloud_gpu_wait_flags")
                }
                wait, e := cloud.ParseStockWait(*g.Start.WaitGPU)
                if e != nil {
                    return nil, fault.Invalid("--wait-gpu", "invalid_value", "cloud_gpu_wait_flags")
                }
                input.WaitGPU = wait
            }
        } else {
            input.Shutdown, err = shutdownPlan(g.Stop.After, g.Stop.At, g.Stop.Extend, g.Stop.CancelSchedule)
        }
        if err != nil {
            return nil, err
        }
        if !input.Start && input.Shutdown != nil && (v.Run != nil || v.Wait != nil) {
            return nil, fault.Invalid("shutdown", "conflicting_arguments", "cloud_timer_options")
        }
        if v.Run != nil && (*v.Run == "" || v.ID != "") {
            return nil, fault.Invalid("--run", "conflicting_arguments", "cloud_run_selection")
        }
        if v.Run == nil && v.ID == "" {
            return nil, fault.Invalid("instance/--run", "missing_argument", "cloud_run_selection")
        }
        if !v.Yes && c.ui && !c.options.Interactive {
            return nil, fault.Invalid("--interactive", "invalid_value", "ui_terminal_required")
        }
        feedback := &cloudFeedback{call: c, mode: v.Progress}
        input.ID, input.Yes, input.Progress = v.ID, v.Yes, feedback.emit
        if v.Wait != nil {
            input.Wait = *v.Wait
        }
        var result client.PowerResult
        if v.Run != nil {
            input.RunID = *v.Run
            result, err = c.app.Projects.PowerForRun(ctx, r, input, approval)
        } else {
            result, err = r.CloudPower(ctx, input, approval)
        }
        if result.Receipt != nil && (result.Receipt.ID != "" || result.Receipt.Instance != nil) {
            return *result.Receipt, err
        }
        if result.Reference.ID != "" {
            return result.Reference, err
        }
        return nil, err
    case "cloud release":
        id, e := cloudInstanceID(g.Release.ID)
        if e != nil {
            return nil, e
        }
        if !g.Release.Yes && c.ui && !c.options.Interactive {
            return nil, fault.Invalid("--interactive", "invalid_value", "ui_terminal_required")
        }
        result, err := r.CloudRelease(ctx, client.CloudReleaseInput{Select: selectInput, ID: id, Yes: g.Release.Yes}, approval)
        if result.Receipt != nil && (result.Receipt.ID != "" || result.Receipt.Instance != nil) {
            return *result.Receipt, err
        }
        if result.Reference.ID != "" {
            return result.Reference, err
        }
        return nil, err
    case "cloud keepalive":
        v := g.KeepAlive
        id, e := cloudInstanceID(v.ID)
        if e != nil {
            return nil, e
        }
        if v.ReleaseOnExit && !v.Yes && c.ui && !c.options.Interactive {
            return nil, fault.Invalid("--interactive", "invalid_value", "ui_terminal_required")
        }
        feedback := &cloudFeedback{call: c, mode: v.Progress}
        return r.CloudKeepAlive(ctx, client.CloudKeepAliveInput{
            Select:        selectInput,
            ID:            id,
            Duration:      v.For,
            Interval:      v.Interval,
            ReleaseOnExit: v.ReleaseOnExit,
            Yes:           v.Yes,
            Progress:      feedback.emit,
        }, approval)
    case "cloud search":
        v := g.Search
        plan, err := v.inventoryFlags.plan(g.Product)
        if err != nil {
            return nil, err
        }
        if v.Watch != nil && (*v.Watch <= 0 || *v.Watch > 24*time.Hour) {
            return nil, fault.Invalid("--watch", "invalid_value", "cloud_watch_duration")
        }
        if v.PollInterval != nil && v.Watch == nil {
            return nil, fault.Invalid("--poll-interval", "conflicting_arguments", "cloud_poll_requires_watch")
        }
        plan.Explicit.PollInterval = v.PollInterval
        result, err := r.CloudSearch(ctx, client.CloudSearchInput{
            Select: selectInput, Plan: plan, Limit: v.Limit, ShowRejected: v.ShowRejected, Watch: deref(v.Watch),
        }, c.cloudEvent)
        if v.Watch == nil || !p.json {
            return result, err
        }
        if err != nil {
            return nil, err
        }
        return struct {
            Type        string             `json:"type"`
            Observation cloud.SearchResult `json:"observation"`
        }{Type: "end", Observation: result}, nil
    case "cloud acquire":
        return c.acquireCloud(ctx)
    case "cloud bind":
        v := g.Bind
        if v.Instance == "" && v.Request == "" {
            return nil, fault.Invalid("--instance/--request", "missing_argument", "cloud_instance_required")
        }
        feedback := &cloudFeedback{call: c, mode: v.Progress}
        bindIn := client.CloudBindInput{
            Select:              selectInput,
            Name:                v.Name,
            Instance:            v.Instance,
            Request:             v.Request,
            RemoteBase:          v.RemoteDir,
            Replace:             v.Replace,
            DefaultReadyTimeout: v.ReadyTimeout == nil,
            Progress:            feedback.emit,
        }
        if v.ReadyTimeout != nil {
            bindIn.ReadyTimeout = *v.ReadyTimeout
        }
        return r.CloudBind(ctx, bindIn)
    case "cloud requests":
        if g.Requests.ID != "" {
            return r.CloudRequest(ctx, selectInput, g.Requests.ID)
        }
        return r.CloudRequests(ctx, selectInput)
    case "cloud reconcile":
        v := g.Reconcile
        if v.NoInstance && !v.Yes && c.ui && !c.options.Interactive {
            return nil, fault.Invalid("--interactive", "invalid_value", "ui_terminal_required")
        }
        return r.CloudReconcile(ctx, client.CloudReconcileInput{Select: selectInput, Request: v.ID, Instance: v.Instance, NoInstance: v.NoInstance, Yes: v.Yes}, approval)
    }
    return nil, parseFailure()
}

func (c *invocation) approveCloud(ctx context.Context, approval client.CloudApproval) error {
    p, l := c.output, c.output.locale
    target := approval.Target
    if target == approval.InstanceID {
        target = ""
    }
    var lines []string
    lines = append(lines, l.TextOrFallback("cloud_ui_approve_"+approval.Operation, approval.Operation))
    if scope := cloudScopeLine(l, approval.Account, approval.Product, target); scope != "" {
        lines = append(lines, scope)
    }
    if approval.InstanceID != "" {
        lines = append(lines, fmt.Sprintf("  %s: %s", l.Text("cloud_ui_label_instance"), approval.InstanceID))
    }
    if approval.RunID != "" {
        lines = append(lines, l.Text("cloud_run_origin", map[string]any{"ID": approval.RunID, "Value": approval.InstanceID}))
        if approval.CurrentInstanceID != "" {
            lines = append(lines, l.Text("cloud_run_rebound", map[string]any{"Target": target, "Value": approval.CurrentInstanceID}))
        }
        if approval.Operation == "stop" {
            lines = append(lines, l.Text("cloud_run_scope"))
        }
    }
    if spec := approval.GPU; spec != nil {
        duration := approval.WaitGPU.String()
        if approval.WaitGPU == cloud.UntilCanceled {
            duration = l.Text("cloud_ui_wait_continuous")
        }
        lines = append(lines, l.Text("cloud_gpu_approval", map[string]any{"Spec": cloudGPUSpec(l, safeToken(spec.GPUModels[0]), spec.GPUCount), "Price": spec.MaxComputeHourlyPrice.Amount, "Duration": duration}))
    }
    if approval.Disk != nil {
        disk := *approval.Disk
        if approval.Restart != nil {
            disk.RestartRequired = false
        }
        lines = append(lines, diskSummary(l, disk))
    }
    if approval.Restart != nil {
        lines = append(lines, restartSummary(l, *approval.Restart))
    }
    if approval.Shutdown != nil {
        lines = append(lines, timerPlan(l, approval.Shutdown))
    }
    if approval.Schedule != nil {
        lines = append(lines, timerChange(l, *approval.Schedule))
    }
    if approval.RequestID != "" {
        lines = append(lines, fmt.Sprintf("  %s: %s", l.Text("cloud_ui_label_request"), approval.RequestID))
    }
    if approval.AccountInfo != nil {
        if approval.AccountInfo.SubscriptionTier != "" {
            lines = append(lines, fmt.Sprintf("  %s: %s", l.Text("cloud_ui_label_tier"), approval.AccountInfo.SubscriptionTier))
        }
        if approval.AccountInfo.ComputeUnitsBalance != nil {
            lines = append(lines, fmt.Sprintf("  %s: %.2f CCU", l.Text("cloud_ui_label_ccu"), *approval.AccountInfo.ComputeUnitsBalance))
        }
    }
    if approval.ReleaseOnExit {
        lines = append(lines, l.Text("cloud_ui_release_on_exit_notice", map[string]any{"Duration": approval.KeepAliveDuration.String()}))
    }
    if approval.Plan != nil {
        lines = append(lines, cloudPlanSummaryLines(l, *approval.Plan, p.regionCatalog)...)
        if approval.Plan.Clone != nil {
            lines = append(lines, l.Text("cloud_ui_clone_notice"))
        }
    }
    if approval.NoGPU {
        lines = append(lines, l.Text("cloud_ui_no_gpu_notice"))
    }
    if approval.Replace {
        lines = append(lines, l.Text("cloud_ui_replace_notice"))
    }
    if approval.ReleaseSource {
        lines = append(lines, l.Text("cloud_ui_release_source_notice"))
    }
    if notice, ok := l.TryText("cloud_ui_notice_" + approval.Operation); ok {
        lines = append(lines, notice)
    }
    yes, err := c.input.ConfirmTypedYes(ctx, l.Text("cloud_ui_type_yes"), strings.Join(lines, "\n"))
    if err != nil {
        if errors.Is(err, context.Canceled) || errors.Is(err, prompt.ErrCanceled) {
            p.cloudDeclined = true
        }
        return err
    }
    if !yes {
        p.cloudDeclined = true
        return fault.New("BAD_CONFIG", "cloud_confirm_required", nil)
    }
    return nil
}

func (c *invocation) cloudEvent(event cloud.Event) error {
    if c.output.json {
        return c.output.stream(event)
    }
    if event.Observation != nil {
        printCloud(c.output.err, *event.Observation, c.output.locale)
    }
    if event.RequestID != "" {
        fmt.Fprintln(c.output.err, event.RequestID)
    }
    return nil
}

func (c *invocation) login(ctx context.Context) (any, error) {
    v, g := c.grammar.Cloud.Login, c.grammar.Cloud
    return c.loginRequest(ctx, client.LoginInput{
        Name: v.Name, Provider: v.Provider, Username: v.Username, PhoneArea: v.PhoneArea,
        QuotaProject: v.QuotaProject, OAuthClientFile: v.OAuthClientFile, FromColabCLI: v.FromColabCLI, NoBrowser: v.NoBrowser,
        CredentialStore: v.CredentialStore, Product: g.Product,
        PasswordStdin: v.PasswordStdin, Prompt: v.Prompt, Verify: v.Verify,
        Remember: v.RememberPassword, Replace: v.Replace, Default: v.Default,
    })
}

// loginRequest reads the inputs for an explicit login.
func (c *invocation) loginRequest(ctx context.Context, in client.LoginInput) (any, error) {
    p := c.output
    prompts := client.LoginPrompts{
        NotifyURL: func(authURL string) {
            fmt.Fprintf(c.output.err, "%s\n%s\n", p.locale.Text("cloud_oauth_open_url"), authURL)
        },
    }
    if !c.policy.Batch && (c.interactiveInput() || in.Prompt || in.Verify || in.NoBrowser) {
        prompts.Username = func(ctx context.Context) (string, error) {
            value, err := c.input.PlainText(ctx, p.locale.Text("cloud_username_prompt"), 4096)
            return value, loginInputError(err, "cloud_username_required")
        }
        prompts.Password = func(ctx context.Context) ([]byte, error) {
            value, err := c.input.Secret(ctx, p.locale.Text("cloud_password_prompt"), 4096)
            return value, loginInputError(err, "cloud_password_required")
        }
        prompts.Verification = func(ctx context.Context) ([]byte, error) {
            value, err := c.input.Secret(ctx, p.locale.Text("cloud_verification_prompt"), 4096)
            return value, loginInputError(err, "cloud_verification_required")
        }
        prompts.OAuthCode = func(ctx context.Context, authURL string) (string, error) {
            fmt.Fprintf(c.output.err, "%s\n%s\n", p.locale.Text("cloud_oauth_open_url"), authURL)
            value, err := c.input.PlainText(ctx, p.locale.Text("cloud_oauth_code_prompt"), 4096)
            return value, loginInputError(err, "cloud_oauth_code_required")
        }
    }
    prompts.StdinPassword = func(ctx context.Context) ([]byte, error) {
        value, err := c.input.ReadSecretLine(ctx, 4096)
        return value, loginInputError(err, "cloud_password_required")
    }
    return complete(c.app.Resources.Login(ctx, in, c.policy, prompts))
}

func (f ResourceFlags) plan(product *string) (client.CloudPlanInput, error) {
    plan, err := f.inventoryFlags.plan(product)
    plan.Explicit.WaitTimeout = f.Wait
    plan.Explicit.PollInterval = f.PollInterval
    plan.Explicit.AutoDL.GPUSpecUUID = f.GPUSpec
    plan.Explicit.AutoDL.CUDAFrom = f.CUDAFrom
    plan.Explicit.Colab = cloud.ColabProfile{Variant: f.ColabVariant, HighMem: f.ColabHighMem, MinCCUBalance: f.MinCCUBalance}
    return plan, err
}

func (f inventoryFlags) plan(product *string) (client.CloudPlanInput, error) {
    profile := cloud.Profile{
        Product:               product,
        GPUVendor:             f.GPUVendor,
        GPUCount:              f.GPUCount,
        MinCPUs:               f.MinCPUs,
        MaxComputeHourlyPrice: f.MaxComputeHourlyPrice,
        AutoDL: cloud.AutoDLProfile{
            Image:              f.Image,
            PrivateImageUUID:   f.PrivateImage,
            GPUSpecID:          f.GPUSpecID,
            ExpandSystemDiskGB: f.ExpandSystemDisk,
            ExpandDataDiskGB:   f.ExpandDataDisk,
        },
    }
    profile.MaxStorageDailyPrice = f.MaxStorageDailyPrice
    if f.GPUModel.Present {
        profile.GPUModels = f.GPUModel.Values
    }
    if f.Pool.Present {
        profile.Pool = f.Pool.Values
    }
    if f.Region.Present {
        profile.Regions = f.Region.Values
    }
    for _, field := range []struct {
        raw  *string
        dest **int
    }{{f.MinGPUMemory, &profile.MinGPUMemoryGiB}, {f.MinMemory, &profile.MinMemoryGiB}, {f.MinDisk, &profile.MinDiskGiB}} {
        if field.raw == nil {
            continue
        }
        n, err := strconv.Atoi(strings.TrimSuffix(*field.raw, "GiB"))
        if err != nil || n < 0 {
            return client.CloudPlanInput{}, fault.New("BAD_CONFIG", "cloud_config", nil)
        }
        *field.dest = &n
    }
    return client.CloudPlanInput{Profile: f.Profile, Explicit: profile}, nil
}

func loginInputError(err error, message string) error {
    if errors.Is(err, prompt.ErrEmptySecret) || errors.Is(err, prompt.ErrInputTooLong) || errors.Is(err, prompt.ErrTerminalRequired) || errors.Is(err, io.EOF) {
        return fault.New("BAD_CONFIG", message, nil)
    }
    return err
}
