package client

import (
    "cmp"
    "context"
    "errors"
    "os"
    "path"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/webhook"
    "github.com/elebirds/loaf/internal/wire"
)

// RunInput retains explicit overrides separately from configuration defaults.
type RunInput struct {
    Shutdown   *cloud.ShutdownPlan
    Target     *string
    Wait       bool
    Timeout    *time.Duration
    MaxRuntime *string
    Args       []string
    Env        []string
    Name       string
    Tags       []string
    JobKey     *string
    Direct     bool
    Pull       bool
    Into       *string
    AllowLarge *bool
    Checksum   *bool
    AutoStop   bool
    Webhook    *string
    DryRun     bool
    Policy     CallPolicy
}

// RunFeedback observes preparation and successful log consumption.
type RunFeedback struct {
    Progress ProgressFunc
    Log      func(execution.View, string) error
}

// RunResult is either an offline preview or the saved submission/observation.
type RunResult struct {
    Observed bool
    TimedOut bool
    Preview  *execution.RunPreview
    Run      *execution.View
}

type runPlan struct {
    root             string
    file             config.ProjectFile
    project          config.Project
    target           string
    machine          config.Target
    source           sources.Plan
    metadata         task.RunMetadata
    execution        execution.ExecutionSpec
    maxRuntimeMillis int64
    webhook          webhook.Config
    existing         task.RunRef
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

func (c *Projects) planRun(ctx context.Context, in RunInput) (runPlan, error) {
    var p runPlan
    var err error
    p.metadata, err = task.NormalizeRunMetadata(task.RunMetadata{Name: in.Name, Tags: in.Tags})
    if err != nil {
        return p, err
    }
    p.root, p.file, err = config.Discover(ctx, c.CWD)
    if err != nil {
        return p, err
    }
    p.webhook, err = resolveWebhook(c.Settings.Notify, in.Webhook, c.LookupEnv)
    if err != nil {
        return p, err
    }
    if in.JobKey != nil {
        if err := task.ValidateJobKey(*in.JobKey); err != nil {
            return p, err
        }
    }
    p.project, err = c.State.Existing(p.root)
    if err != nil {
        return p, err
    }
    if in.JobKey != nil && !in.DryRun {
        p.existing, err = c.State.FindJob(ctx, p.project.ID, *in.JobKey)
        if err != nil || p.existing.ID != "" {
            return p, err
        }
    }
    p.execution, err = execution.ResolveExecution(p.file, in.Args, in.Env...)
    if err != nil {
        return p, err
    }
    if in.Timeout != nil {
        if !in.Wait {
            return p, fault.Invalid("--timeout", "conflicting_arguments", "run_timeout_requires_wait")
        }
        if *in.Timeout <= 0 {
            return p, fault.Invalid("--timeout", "out_of_range", "wait_timeout")
        }
    }
    limits := []string{c.Settings.Run.MaxRuntime, p.file.Run.MaxRuntime}
    if in.MaxRuntime != nil {
        limit := *in.MaxRuntime
        if limit == "" {
            limit = "0s"
        }
        limits = append(limits, limit)
    }
    maxRuntime, err := config.ResolveMaxRuntime(limits...)
    if err != nil {
        return p, err
    }
    // Rounding a positive submillisecond duration down would disable the limit.
    p.maxRuntimeMillis = (maxRuntime + time.Millisecond - 1).Milliseconds()
    if err := validatePullDirectory(in.Pull, in.Into); err != nil {
        return p, err
    }
    if in.Pull && !in.Wait {
        return p, fault.Invalid("--pull", "conflicting_arguments", "run_pull_requires_wait")
    }
    syncOverride := config.SyncSettings{Checksum: in.Checksum, AllowLarge: in.AllowLarge}
    policy, err := config.ResolveSync(config.SyncSettings{Exclude: c.Settings.Sync.Exclude}, p.file.Sync, syncOverride)
    if err != nil {
        return p, err
    }
    p.target, p.machine, err = config.Resolve(value(in.Target), p.project, c.Settings)
    if err != nil {
        return p, err
    }
    if in.Shutdown != nil {
        if p.machine.Cloud == nil {
            return p, fault.Invalid("shutdown", "conflicting_arguments", "run_timer_direct")
        }
        if err := in.Shutdown.Validate(p.machine.Cloud.Ref.Product, false); err != nil {
            return p, err
        }
    }
    p.source, err = c.sourcePlan(ctx, p.root, p.file, policy)
    return p, err
}

// Run plans locally, submits once, then optionally observes and pulls that same binding.
func (c *Projects) Run(ctx context.Context, in RunInput, feedback RunFeedback) (RunResult, error) {
    p, err := c.planRun(ctx, in)
    if err != nil {
        return RunResult{}, err
    }
    if p.existing.ID != "" {
        existing := execution.SavedView(p.existing)
        return RunResult{Run: &existing}, task.JobKeyExists(p.existing.ID)
    }
    if in.DryRun {
        preview := c.previewRun(in, p)
        return RunResult{Preview: &preview}, nil
    }
    if c.Runs == nil || c.Runs.Send == nil || c.Runs.Check == nil || c.Runs.Runner == nil {
        return RunResult{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    p.project, err = c.State.Select(ctx, p.root, "")
    if err != nil {
        return RunResult{}, err
    }
    submitted, err := c.submit(ctx, p, in, feedback.Progress)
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
    return c.observeSubmitted(ctx, result, in, feedback)
}

func (p runPlan) remoteDir() string {
    if p.project.ID == "" {
        return ""
    }
    return path.Join(p.machine.RemoteBase, p.project.ID)
}

func (c *Projects) submit(ctx context.Context, p runPlan, in RunInput, emit ProgressFunc) (execution.View, error) {
    if p.source.Policy.Mode == "update" {
        progress(emit, Progress{Stage: "sync_update"})
    }
    submit := execution.SubmitInput{
        Project:                  p.project,
        Execution:                p.execution,
        Target:                   p.target,
        Connection:               p.machine,
        RemoteDir:                p.remoteDir(),
        Plan:                     p.source,
        Metadata:                 p.metadata,
        Batch:                    in.Policy.Batch,
        JobKey:                   value(in.JobKey),
        MaxRuntimeMillis:         p.maxRuntimeMillis,
        AutoStop:                 in.AutoStop,
        WebhookURL:               p.webhook.URL,
        WebhookBearer:            p.webhook.BearerToken,
        WebhookAllowInsecureHTTP: p.webhook.AllowInsecureHTTP,
    }
    if !in.Direct && c.queues != nil {
        submit.Admission = c.queues
    }
    if in.AutoStop && in.Wait && (in.Pull || p.machine.Cloud != nil && c.Cloud != nil) {
        // Give foreground pull and cloud power-off priority. The Supervisor
        // still owns the fallback if the client times out or disconnects.
        submit.AutoStopDelayMillis = (60 * time.Second).Milliseconds()
    }
    if in.JobKey != nil {
        submit.Claim = func(ctx context.Context, ref task.RunRef) (task.RunRef, error) {
            return c.State.ClaimJob(ctx, *in.JobKey, ref)
        }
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

func (c *Projects) observeSubmitted(ctx context.Context, result RunResult, in RunInput, feedback RunFeedback) (RunResult, error) {
    // This invocation has already verified the exact runner in the new binding.
    service := *c.Runs
    service.Runner = nil
    result.Observed = true
    ref := result.Run.Ref
    if feedback.Log != nil {
        progress(feedback.Progress, Progress{Stage: "run_accepted", RunID: ref.ID})
    }
    waited, err := service.Wait(ctx, []task.RunRef{ref}, execution.WaitOptions{
        Timeout: value(in.Timeout), Batch: in.Policy.Batch, Log: feedback.Log,
    }, nil)
    run := &waited.Runs[0]
    run.Shutdown = result.Run.Shutdown
    result.Run, result.TimedOut = run, waited.TimedOut
    if err != nil {
        return result, err
    }
    if in.Pull {
        input := PullInput{Into: in.Into, Policy: in.Policy}
        if err := c.pullWaitOutputs(ctx, input, feedback.Progress, waited.Runs); err != nil {
            if in.AutoStop {
                _ = c.Runs.CancelAutoStop(ctx, run.Ref, in.Policy.Batch)
            }
            return result, err
        }
    }
    if !in.AutoStop || !wire.AutoStopEligible(run.Status, run.Reason) {
        return result, nil
    }
    if run.Ref.Connection.Cloud != nil && c.Cloud != nil {
        stopRes, stopErr := c.stopCloudIfIdle(ctx, run.Ref, in.Policy.Batch)
        run.AutoStop = &stopRes
        if stopRes.Status == "skipped" {
            _ = c.Runs.CancelAutoStop(ctx, run.Ref, in.Policy.Batch)
        }
        return result, stopErr
    }
    run.AutoStop = &execution.AutoStopResult{
        Target: run.Target,
        Method: "remote_shutdown",
        Status: "scheduled",
    }
    return result, nil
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

func (c *Projects) previewRun(in RunInput, p runPlan) execution.RunPreview {
    mode := "auto"
    if in.Direct {
        mode = "direct"
    }
    var pull *config.PullPolicy
    if in.Pull {
        pull = &config.PullPolicy{BaseDir: cmp.Or(value(in.Into), config.ResultsDir)}
    }
    var timeoutMillis int64
    if in.Timeout != nil {
        timeoutMillis = max(1, in.Timeout.Milliseconds())
    }
    return execution.RunPreview{
        Shutdown:          in.Shutdown,
        DryRun:            true,
        Root:              p.root,
        Target:            p.target,
        RunMode:           mode,
        Args:              p.execution.Args,
        SetupPresent:      p.execution.Setup != "",
        EnvironmentKeys:   p.execution.EnvironmentKeys(),
        SharedDirs:        p.execution.SharedDirs,
        RemoteBase:        p.machine.RemoteBase,
        RemoteDirectory:   p.remoteDir(),
        ExistingProjectID: p.project.ID,
        Wait:              in.Wait,
        TimeoutMillis:     timeoutMillis,
        MaxRuntimeMillis:  p.maxRuntimeMillis,
        Outputs:           p.execution.Outputs,
        Pull:              pull,
        Source:            p.source,
        Metadata:          p.metadata,
        JobKey:            value(in.JobKey),
        AutoStop:          in.AutoStop,
        Webhook:           p.webhook.URL,
    }
}
