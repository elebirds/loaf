package client

import (
    "context"
    "errors"
    "maps"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/webhook"
)

// PowerForRun resolves only the submitted run, even when its alias has since moved.
func (c *Projects) PowerForRun(ctx context.Context, resources *Resources, in CloudPowerInput, approve ApproveCloud) (PowerResult, error) {
    if in.ID != "" || in.RunID == "" || in.Select != (CloudSelect{}) {
        return PowerResult{}, fault.Invalid("--run", "conflicting_arguments", "cloud_run_selection")
    }
    project, _, err := c.boundProject(ctx)
    if err != nil {
        return PowerResult{}, err
    }
    ref, err := c.State.Run(project.ID, in.RunID)
    if err != nil {
        return PowerResult{}, err
    }
    b := ref.Connection.Cloud
    if b == nil || !config.ValidCloudBinding(*b) {
        return PowerResult{}, fault.New("RUN_NOT_CLOUD", "cloud_run_static", nil)
    }
    in.ID = ref.Target
    var check func(context.Context) error
    if !in.Start {
        check = func(ctx context.Context) error {
            if c.Runs == nil {
                return fault.New("SHUTDOWN_UNVERIFIED", "cloud_shutdown_unverified", nil)
            }
            return c.Runs.CheckShutdown(ctx, ref, in.Policy.Batch)
        }
    }
    return resources.power(ctx, in, *b, check, approve)
}

func (c *Resources) CloudPower(ctx context.Context, in CloudPowerInput, approve ApproveCloud) (PowerResult, error) {
    if in.RunID != "" || in.ID == "" {
        return PowerResult{}, fault.Invalid("--run", "conflicting_arguments", "cloud_run_selection")
    }
    b, err := c.binding(in.Select, in.ID)
    if err != nil {
        return PowerResult{Reference: b.Ref}, err
    }
    return c.power(ctx, in, b, nil, approve)
}

func (c *Resources) power(ctx context.Context, in CloudPowerInput, b cloud.Binding, check func(context.Context) error, approve ApproveCloud) (result PowerResult, err error) {
    result.Reference = b.Ref
    if b.Ref.Provider == "colab" {
        return result, fault.New("UNSUPPORTED_CAPABILITY", "cloud_colab_operation_unsupported", nil)
    }
    waiting := in.WaitGPU > 0 || in.Continuous
    priced := waiting || in.MaxComputeHourlyPrice != nil
    if c.Cloud == nil || in.Wait < 0 || in.Wait > 30*time.Minute || in.NoGPU && !in.Start {
        return result, cloudConfigError()
    }
    if in.WaitGPU < 0 || in.WaitGPU > 24*time.Hour || in.WaitGPU > 0 && in.Continuous || priced && (!in.Start || in.NoGPU) {
        return result, fault.Invalid("--wait-gpu", "invalid_value", "cloud_gpu_wait_flags")
    }
    op := "stop"
    if in.Start {
        op = "start"
    }
    if err := in.Shutdown.Validate(b.Ref.Product, !in.Start); err != nil {
        return result, err
    }
    if in.Shutdown != nil && !in.Start {
        if in.RunID != "" || in.Wait != 0 {
            return result, fault.Invalid("shutdown", "conflicting_arguments", "cloud_timer_options")
        }
        if !in.Yes && approve == nil {
            return result, fault.Invalid("--yes", "missing_argument", "cloud_confirm_required")
        }
        r, e := c.Cloud.Schedule(ctx, b, *in.Shutdown, "", 0, func(change cloud.ShutdownResult) error {
            return approveCloud(ctx, in.Yes, approve, CloudApproval{Operation: "schedule", InstanceID: b.Ref.ID, Account: b.Ref.Account, Product: b.Ref.Product, Target: in.ID, Schedule: &change})
        })
        result.Receipt = &r
        return result, e
    }
    consent := CloudApproval{Shutdown: in.Shutdown, Operation: op, InstanceID: b.Ref.ID, Account: b.Ref.Account, Product: b.Ref.Product, Target: in.ID, RunID: in.RunID, NoGPU: in.NoGPU, WaitGPU: in.WaitGPU, Continuous: in.Continuous}
    power := cloud.PowerInput{Shutdown: in.Shutdown, Binding: b, On: in.Start, NoGPU: in.NoGPU, RunID: in.RunID, Wait: in.Wait, WaitGPU: in.WaitGPU, Continuous: in.Continuous, Progress: in.Progress, BeforeSend: check}
    if alias := c.Settings.Targets[in.ID].Cloud; alias != nil {
        if in.RunID != "" && alias.Ref != b.Ref {
            consent.CurrentInstanceID = alias.Ref.ID
        }
        if waiting && in.RunID == "" {
            power.BeforeSend = func(context.Context) error {
                settings, e := c.Config.Load()
                if e != nil {
                    return e
                }
                if cur := settings.Targets[in.ID].Cloud; cur == nil || cur.Ref != b.Ref || !sameCloudPrincipal(cur.Settings, b.Settings) {
                    return fault.New("INSTANCE_CHANGED", "cloud_instance_changed", nil)
                }
                return nil
            }
        }
    }
    if !in.Yes && approve == nil {
        return result, fault.Invalid("--yes", "missing_argument", "cloud_confirm_required")
    }
    if priced {
        if b.Ref.Product != "standard" {
            return result, cloud.Failure(&cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"})
        }
        if in.MaxComputeHourlyPrice != nil && *in.MaxComputeHourlyPrice == "" {
            return result, cloudConfigError()
        }
        plan, e := cloud.Resolve(c.Settings.Cloud.Safety, cloud.Profile{MaxComputeHourlyPrice: in.MaxComputeHourlyPrice})
        if e != nil {
            return result, e
        }
        spec := plan.Requirements
        if in.Yes && spec.MaxComputeHourlyPrice == nil {
            return result, fault.Invalid("--max-compute-hourly-price", "missing_argument", "cloud_start_cap")
        }
        p, e := c.Cloud.Open(ctx, b.Ref.Account, b.Settings, b.Ref.Product)
        if e != nil {
            return result, cloud.Failure(e)
        }
        current, e := p.Get(ctx, b.Ref)
        if e != nil {
            return result, cloud.Failure(e)
        }
        if current.Ref != b.Ref || current.PayMode != "payg" || current.GPUCount < 1 || current.GPUModel == "" {
            return result, fault.New("INSTANCE_NOT_READY", "cloud_start_spec", nil)
        }
        spec.GPUCount, spec.GPUModels = current.GPUCount, []string{current.GPUModel}
        if spec.MaxComputeHourlyPrice == nil {
            pricer, ok := p.(cloud.StartPricer)
            if !ok {
                return result, cloud.Failure(&cloud.APIError{Code: "UNSUPPORTED_CAPABILITY"})
            }
            spec.MaxComputeHourlyPrice, e = pricer.StartPrice(ctx, b.Ref)
            if e != nil {
                return result, cloud.Failure(e)
            }
            if spec.MaxComputeHourlyPrice == nil {
                return result, cloud.Failure(&cloud.APIError{Code: "PRICE_UNVERIFIABLE"})
            }
        }
        consent.GPU = &spec
        power.GPU = spec
    }
    var notify webhook.Config
    if in.Start && (waiting || in.Webhook != nil) {
        notify, err = resolveWebhook(c.Settings.Notify, config.ProjectNotifySettings{}, in.Webhook, nil)
        if err != nil {
            return result, err
        }
    }
    if err = approveCloud(ctx, in.Yes, approve, consent); err != nil {
        return result, err
    }
    r, err := c.Cloud.PowerWith(ctx, power)
    if in.Shutdown != nil && (err == nil || r.Status == "accepted") {
        ready := time.Duration(0)
        if r.Status == "accepted" && in.Wait == 0 {
            ready = 2 * time.Minute
        }
        scheduled, e := c.Cloud.Schedule(ctx, b, *in.Shutdown, in.RunID, ready, nil)
        r.Shutdown = scheduled.ShutdownSummary()
        if e != nil {
            err = e
        }
    }
    result.Receipt = &r
    var f *fault.Error
    if err != nil && errors.As(err, &f) && f.Code == "NO_STOCK" && in.Start && !in.NoGPU && in.RunID == "" {
        copied := *f
        copied.Params = maps.Clone(f.Params)
        if copied.Params == nil {
            copied.Params = map[string]any{}
        }
        copied.Params["Target"] = in.ID
        copied.Params["InstanceID"] = b.Ref.ID
        copied.Hint = "cloud_start_no_stock_hint"
        err = &copied
    }
    if notify.URL != "" {
        payload := webhook.Payload{Event: "cloud.start." + r.Status, RunID: in.RunID, Target: in.ID, Status: r.Status}
        if err != nil {
            payload.Event = "cloud.start.failed"
            if errors.As(err, &f) {
                payload.Reason = f.Code
            }
        }
        send, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
        defer cancel()
        _ = webhook.Send(send, nil, notify, payload)
    }
    return result, err
}

func (c *Resources) restartQuote(ctx context.Context, b cloud.Binding, limit *string) (cloud.RestartResult, error) {
    if limit != nil && *limit == "" {
        return cloud.RestartResult{}, cloudConfigError()
    }
    plan, err := cloud.Resolve(c.Settings.Cloud.Safety, cloud.Profile{MaxComputeHourlyPrice: limit})
    if err != nil {
        return cloud.RestartResult{}, err
    }
    return c.Cloud.RestartQuote(ctx, b, plan.Requirements.MaxComputeHourlyPrice)
}

func (c *Resources) restart(ctx context.Context, b cloud.Binding, q cloud.RestartResult, wait time.Duration, policy CallPolicy) (cloud.Receipt, error) {
    return c.Cloud.Restart(ctx, b, q, wait, func(ctx context.Context) error {
        return c.Runs.CheckIdle(ctx, config.Target{Cloud: &b, RemoteBase: DefaultRemoteBase}, "", policy.Batch)
    })
}

func (c *Resources) CloudRestart(ctx context.Context, in CloudPowerInput, approve ApproveCloud) (cloud.Receipt, error) {
    if !in.Yes && approve == nil {
        return cloud.Receipt{}, fault.Invalid("--yes", "missing_argument", "cloud_confirm_required")
    }
    if in.Wait < 0 || in.Wait > 30*time.Minute || in.ID == "" {
        return cloud.Receipt{}, cloudConfigError()
    }
    b, err := c.binding(in.Select, in.ID)
    if err != nil {
        return cloud.Receipt{}, err
    }
    if b.Ref.Provider == "colab" {
        return cloud.Receipt{}, fault.New("UNSUPPORTED_CAPABILITY", "cloud_colab_operation_unsupported", nil)
    }
    q, err := c.restartQuote(ctx, b, in.MaxComputeHourlyPrice)
    if err != nil {
        return cloud.Receipt{}, err
    }
    if err := approveCloud(ctx, in.Yes, approve, CloudApproval{Operation: "restart", InstanceID: b.Ref.ID, Account: b.Ref.Account, Product: b.Ref.Product, Target: in.ID, Restart: &q}); err != nil {
        return cloud.Receipt{}, err
    }
    return c.restart(ctx, b, q, in.Wait, in.Policy)
}
