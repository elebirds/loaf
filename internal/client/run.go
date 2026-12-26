package client

import (
    "context"
    "errors"
    "os"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/webhook"
)

// RunInput retains explicit overrides separately from configuration defaults.
type RunInput struct {
    Shutdown   *cloud.ShutdownPlan
    Target     *string
    OnRun      *string
    Wait       bool
    MaxRuntime *string
    Args       []string
    Env        []string
    JobKey     *string
    Direct     bool
    Priority   *int
    Pull       bool
    AllowLarge *bool
    Checksum   *bool
    AutoStop   bool
    DryRun     bool
    Policy     CallPolicy
}

// RunResult is either an offline preview or the saved submission/observation.
type RunResult struct {
    Preview *execution.RunPreview
    Run     *execution.View
}

func resolveWebhook(global config.NotifySettings, flagURL *string, lookup func(string) (string, bool)) (webhook.Config, error) {
    if err := config.ValidateNotify(global); err != nil {
        return webhook.Config{}, err
    }
    effective := global
    if flagURL != nil {
        effective.Webhook = strings.TrimSpace(*flagURL)
    }
    if effective.Webhook == "" {
        return webhook.Config{}, nil
    }
    if effective.Webhook != global.Webhook {
        effective.BearerEnv = ""
    }
    cfg := webhook.Config{
        URL:               effective.Webhook,
        AllowInsecureHTTP: effective.AllowInsecureHTTP,
    }
    if effective.BearerEnv != "" {
        if lookup == nil {
            lookup = os.LookupEnv
        }
        val, ok := lookup(effective.BearerEnv)
        if !ok || strings.TrimSpace(val) == "" || strings.ContainsAny(val, "\r\n\x00") {
            return webhook.Config{}, fault.Invalid("notify.bearer_env", "invalid_value", "invalid_webhook")
        }
        cfg.BearerToken = val
    }
    if err := cfg.Validate(); err != nil {
        return webhook.Config{}, fault.Invalid("--webhook", "invalid_value", "invalid_webhook")
    }
    return cfg, nil
}

// Run plans locally, submits once, then optionally observes and pulls that same binding.
func (c *Projects) Run(ctx context.Context, in RunInput, emit ProgressFunc) (RunResult, error) {
    if in.OnRun != nil && *in.OnRun == "" {
        return RunResult{}, fault.Invalid("--on-run", "invalid_value", "run_id_arg")
    }
    if in.OnRun != nil && in.Target != nil {
        return RunResult{}, fault.Invalid("--on-run/--target", "conflicting_arguments", "run_target_conflict")
    }
    if in.Direct && in.Priority != nil {
        return RunResult{}, fault.Invalid("--priority", "conflicting_arguments", "run_priority_direct")
    }
    submit := execution.SubmitInput{Batch: in.Policy.Batch, JobKey: value(in.JobKey), AutoStop: in.AutoStop, Priority: in.Priority}
    in.Wait = in.Wait || in.Pull
    root, file, err := config.Discover(ctx, c.CWD)
    if err != nil {
        return RunResult{}, err
    }
    submit.Webhook, err = resolveWebhook(c.Settings.Notify, nil, c.LookupEnv)
    if err != nil {
        return RunResult{}, err
    }
    if in.JobKey != nil {
        if err := task.ValidateJobKey(*in.JobKey); err != nil {
            return RunResult{}, err
        }
    }
    submit.Project, err = c.State.Existing(root)
    if err != nil {
        return RunResult{}, err
    }
    if in.JobKey != nil && !in.DryRun {
        ref, err := c.State.FindJob(ctx, submit.Project.ID, submit.JobKey)
        if err != nil {
            return RunResult{}, err
        }
        if ref.ID != "" {
            existing, conflict := (execution.Service{Observations: c.State}).JobKeyConflict(ref)
            return RunResult{Run: &existing}, conflict
        }
    }
    submit.Execution, err = execution.ResolveExecution(file, in.Args, in.Env...)
    if err != nil {
        return RunResult{}, err
    }
    limits := []string{c.Settings.Run.MaxRuntime, file.Run.MaxRuntime}
    if in.MaxRuntime != nil {
        limit := *in.MaxRuntime
        if limit == "" {
            limit = "0s"
        }
        limits = append(limits, limit)
    }
    maxRuntime, err := config.ResolveMaxRuntime(limits...)
    if err != nil {
        return RunResult{}, err
    }
    // Rounding a positive submillisecond duration down would disable the limit.
    submit.MaxRuntimeMillis = (maxRuntime + time.Millisecond - 1).Milliseconds()
    // Rapid edits can leave both size and rsync's whole-second mtime unchanged.
    if in.Checksum == nil {
        in.Checksum = new(true)
    }
    syncOverride := config.SyncSettings{Checksum: in.Checksum, AllowLarge: in.AllowLarge}
    policy, err := config.ResolveSync(config.SyncSettings{Exclude: c.Settings.Sync.Exclude}, file.Sync, syncOverride)
    if err != nil {
        return RunResult{}, err
    }
    if in.OnRun != nil {
        ref, _, err := c.State.LookupRun(*in.OnRun)
        if err != nil {
            return RunResult{}, err
        }
        if !ref.Visible() {
            return RunResult{}, fault.New("RUN_NOT_FOUND", "run_not_found", nil)
        }
        if err := ref.CheckPayload(); err != nil {
            return RunResult{}, err
        }
        if !config.ValidRemotePath(ref.Connection.RemoteBase) {
            return RunResult{}, fault.New("BAD_CONFIG", "invalid_target", nil)
        }
        submit.Target, submit.Connection, submit.OnRun = ref.Target, ref.Connection, &ref
    } else {
        submit.Target, submit.Connection, err = config.Resolve(value(in.Target), submit.Project, c.Settings)
        if err != nil {
            return RunResult{}, err
        }
    }
    if in.Shutdown != nil {
        if submit.Connection.Cloud == nil {
            return RunResult{}, fault.Invalid("shutdown", "conflicting_arguments", "run_timer_direct")
        }
        if err := in.Shutdown.Validate(submit.Connection.Cloud.Ref.Product, false); err != nil {
            return RunResult{}, err
        }
    }
    submit.Plan, err = c.sourcePlan(ctx, root, file, policy)
    if err != nil {
        return RunResult{}, err
    }
    if in.DryRun {
        preview := previewRun(in, submit)
        return RunResult{Preview: &preview}, nil
    }
    if c.Runs == nil || c.Runs.Send == nil || c.Runs.Check == nil || c.Runs.Runner == nil {
        return RunResult{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    submit.Project, err = c.State.Select(ctx, root, "")
    if err != nil {
        return RunResult{}, err
    }
    submitted, err := c.submit(ctx, submit, in, emit)
    result := RunResult{}
    if submitted.ID != "" {
        if submitted.Reason == "NOT_SUBMITTED" {
            err = projectSyncError(err)
        }
        result.Run = &submitted
    }
    if err != nil || !in.Wait {
        return result, err
    }
    progress(emit, Progress{Stage: "run_accepted", RunID: submitted.ID})
    waited, err := c.waitRun(ctx, submitted.Ref, WaitInput{
        Pull: in.Pull, AutoStop: in.AutoStop, Policy: in.Policy,
    }, true, emit)
    waited.Shutdown = submitted.Shutdown
    return RunResult{Run: &waited}, err
}

func (c *Projects) submit(ctx context.Context, submit execution.SubmitInput, in RunInput, emit ProgressFunc) (execution.View, error) {
    if !in.Direct && c.queues != nil {
        submit.Admission = c.queues
    }
    if in.AutoStop && in.Wait && (in.Pull || submit.Connection.Cloud != nil && c.Cloud != nil) {
        // Give foreground pull and cloud power-off priority. The Supervisor
        // still owns the fallback if the client disconnects.
        submit.AutoStopDelayMillis = (60 * time.Second).Milliseconds()
    }
    var shutdown *cloud.ShutdownResult
    if in.Shutdown != nil {
        if c.Cloud == nil {
            return execution.View{}, cloudConfigError()
        }
        submit.BeforeLaunch = func(ctx context.Context, ref task.RunRef) error {
            r, e := c.Cloud.Schedule(ctx, *ref.Connection.Cloud, *in.Shutdown, ref.ID, 0, nil)
            shutdown = r.ShutdownSummary()
            return e
        }
    }
    submitted, err := c.Runs.Submit(ctx, submit, func(stage string) { progress(emit, Progress{Stage: "run_" + stage}) })
    submitted.Shutdown = shutdown
    return submitted, err
}

func (c *Projects) stopCloudIfIdle(ctx context.Context, ref task.RunRef, batch bool) (execution.AutoStopResult, error) {
    binding := *ref.Connection.Cloud
    if c.queues != nil {
        if blocked := c.queues.autoStopBlocker(ctx, ref, batch); blocked != nil {
            return execution.AutoStopResult{
                Target: ref.Target, Instance: binding.Ref.ID, Method: "cloud_api", Status: "skipped", Error: blocked.Code,
            }, blocked
        }
    }
    // Queue counts omit preparations, direct runs and transfers. Check the
    // original machine after the provider read, just before sending power-off.
    stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
    defer cancel()
    receipt, err := c.Cloud.PowerWith(stopCtx, cloud.PowerInput{
        Binding: binding,
        BeforeSend: func(ctx context.Context) error {
            return c.Runs.CheckIdle(ctx, ref.Connection, ref.Runner, batch)
        },
    })
    res := execution.AutoStopResult{
        Target:    ref.Target,
        Instance:  binding.Ref.ID,
        Method:    "cloud_api",
        Status:    receipt.Status,
        RequestID: receipt.ID,
    }
    if err != nil {
        if res.Status == "" {
            res.Status = "failed"
        }
        var f *fault.Error
        if errors.As(err, &f) && f.Code != "" {
            res.Error = f.Code
            if f.Code == "MACHINE_NOT_IDLE" || f.Code == "SHUTDOWN_UNVERIFIED" {
                res.Status = "skipped"
            }
        } else {
            res.Error = "CLOUD_FAILED"
        }
        return res, err
    }
    if res.Status == "" {
        res.Status = "accepted"
    }
    return res, nil
}

func previewRun(in RunInput, submit execution.SubmitInput) execution.RunPreview {
    spec, plan := submit.Execution, submit.Plan
    return execution.RunPreview{
        Shutdown:         in.Shutdown,
        DryRun:           true,
        Target:           submit.Target,
        OnRun:            value(in.OnRun),
        Direct:           in.Direct,
        Priority:         in.Priority,
        Args:             spec.Args,
        EnvironmentKeys:  spec.EnvironmentKeys(),
        SharedDirs:       spec.SharedDirs,
        Wait:             in.Wait,
        MaxRuntimeMillis: submit.MaxRuntimeMillis,
        Outputs:          spec.Outputs,
        Pull:             in.Pull,
        Source: execution.SourceSummary{
            Files: len(plan.Files), Bytes: plan.Bytes,
            Checksum: plan.Policy.Checksum, AllowLarge: plan.Policy.AllowLarge,
        },
        JobKey:   submit.JobKey,
        AutoStop: submit.AutoStop,
        Webhook:  submit.Webhook.URL != "",
    }
}
