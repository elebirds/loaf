package client

import (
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
    Wait       *string
    MaxRuntime *string
    Args       []string
    Env        []string
    Name       string
    Tags       []string
    JobKey     *string
    Queue      *bool
    Direct     *bool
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
    // Observed distinguishes a bounded observation from immediate acceptance.
    Observed bool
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
    pull             config.PullPolicy
    metadata         task.RunMetadata
    execution        execution.ExecutionSpec
    wait             time.Duration
    maxRuntimeMillis int64
    tail             int
    mode             config.RunMode
    webhook          webhook.Config
    existing         task.RunRef
}

func resolveWebhook(global config.NotifySettings, project config.ProjectNotifySettings, flagURL *string, lookup func(string) (string, bool)) (webhook.Config, error) {
    if err := config.ValidateNotify(global); err != nil {
        return webhook.Config{}, err
    }
    effective := global
    if project.Webhook != "" {
        effective.Webhook = project.Webhook
    }
    if project.AllowInsecureHTTP {
        effective.AllowInsecureHTTP = true
    }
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
    if in.Queue != nil && *in.Queue && in.Direct != nil && *in.Direct {
        return p, fault.Invalid("--queue/--direct", "conflicting_arguments", "run_mode_conflict")
    }
    p.metadata, err = task.NormalizeRunMetadata(task.RunMetadata{Name: in.Name, Tags: in.Tags})
    if err != nil {
        return p, err
    }
    p.root, p.file, err = config.Discover(ctx, c.CWD)
    if err != nil {
        return p, err
    }
    p.webhook, err = resolveWebhook(c.Settings.Notify, p.file.Notify, in.Webhook, c.LookupEnv)
    if err != nil {
        return p, err
    }
    if in.JobKey != nil {
        if err := task.ValidateJobKey(*in.JobKey); err != nil {
            return p, err
        }
        if !in.DryRun {
            p.project, err = c.State.Existing(p.root)
            if err != nil {
                return p, err
            }
            p.existing, err = c.State.FindJob(ctx, p.project.ID, *in.JobKey)
            if err != nil || p.existing.ID != "" {
                return p, err
            }
        }
    }
    p.execution, err = execution.ResolveExecution(p.file, in.Args, in.Env...)
    if err != nil {
        return p, err
    }
    waits := []string{c.Settings.Run.Wait, p.file.Run.Wait}
    if in.Wait != nil {
        waits = append(waits, *in.Wait)
    }
    p.wait, err = config.ResolveWait(waits...)
    if err != nil {
        return p, err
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
    if in.Pull && p.wait == 0 && !in.DryRun {
        return p, fault.Invalid("--pull", "conflicting_arguments", "run_pull_requires_wait")
    }
    p.tail, err = config.ResolveTail(c.Settings.Logs, p.file.Logs)
    if err != nil {
        return p, err
    }
    syncOverride := config.SyncSettings{Checksum: in.Checksum, AllowLarge: in.AllowLarge}
    policy, err := config.ResolveSync(c.Settings.Sync, p.file.Sync, syncOverride)
    if err != nil {
        return p, err
    }
    p.pull, err = config.ResolvePull(c.Settings.Pull, p.file.Pull)
    if err != nil {
        return p, err
    }
    p.project, err = c.State.Existing(p.root)
    if err != nil {
        return p, err
    }
    p.target, p.machine, err = config.Resolve(value(in.Target), p.project, p.file, c.Settings)
    if err != nil {
        return p, err
    }
    p.mode = c.Settings.RunMode(p.target)
    if in.Queue != nil && *in.Queue {
        p.mode = config.RunQueue
    } else if in.Direct != nil && *in.Direct {
        p.mode = config.RunDirect
    }
    if in.Shutdown != nil {
        if p.mode == config.RunQueue || p.machine.Cloud == nil {
            return p, fault.Invalid("shutdown", "conflicting_arguments", "run_timer_direct")
        }
        if err := in.Shutdown.Validate(p.machine.Cloud.Ref.Product, false); err != nil {
            return p, err
        }
    }
    if in.AutoStop && p.mode == config.RunQueue {
        return p, fault.Invalid("--auto-stop", "conflicting_arguments", "run_queue_auto_stop_conflict")
    }
    p.source, err = c.sourcePlan(ctx, p.root, p.file, policy, p.pull)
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
    if p.mode == config.RunQueue {
        return c.runQueued(ctx, p, in, feedback)
    }
    if c.Runs == nil {
        return RunResult{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    p.project, err = c.State.Select(ctx, p.root, "")
    if err != nil {
        return RunResult{}, err
    }
    remote := p.file.RemoteDir
    if remote == "" {
        remote = path.Join(p.machine.RemoteBase, p.project.ID)
    }
    if p.source.Policy.Mode == "update" {
        progress(feedback.Progress, Progress{Stage: "sync_update"})
    }
    submit := execution.SubmitInput{
        Project:                  p.project,
        File:                     p.file,
        Target:                   p.target,
        Connection:               p.machine,
        RemoteDir:                remote,
        Plan:                     p.source,
        Args:                     in.Args,
        Env:                      in.Env,
        Metadata:                 p.metadata,
        Batch:                    in.Policy.Batch,
        JobKey:                   value(in.JobKey),
        MaxRuntimeMillis:         p.maxRuntimeMillis,
        AutoStop:                 in.AutoStop,
        WebhookURL:               p.webhook.URL,
        WebhookBearer:            p.webhook.BearerToken,
        WebhookAllowInsecureHTTP: p.webhook.AllowInsecureHTTP,
    }
    if in.AutoStop && p.wait > 0 && (in.Pull || p.machine.Cloud != nil && c.Cloud != nil) {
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
            return RunResult{}, cloudConfigError()
        }
        submit.BeforeLaunch = func(ctx context.Context, ref task.RunRef) error {
            r, e := c.Cloud.Schedule(ctx, *ref.Connection.Cloud, *in.Shutdown, ref.ID, 0, nil)
            shutdown = r.ShutdownSummary()
            return e
        }
    }
    submitted, err := c.Runs.Submit(ctx, submit, func(stage string) { progress(feedback.Progress, Progress{Stage: "run_" + stage}) })
    submitted.Shutdown = shutdown
    result := RunResult{}
    if submitted.ID != "" {
        result.Run = &submitted
    }
    if err != nil || p.wait == 0 {
        return result, err
    }
    return c.observeSubmitted(ctx, result, p, in, feedback)
}

func (c *Projects) runQueued(ctx context.Context, p runPlan, in RunInput, feedback RunFeedback) (RunResult, error) {
    if c.queues == nil {
        return RunResult{}, queueFailure("QUEUE_UNAVAILABLE", nil)
    }
    submitted, err := c.queues.submitPlanned(ctx, p, QueueSubmitInput{
        Name:                     p.metadata.Name,
        Target:                   p.target,
        JobKey:                   in.JobKey,
        MaxRuntimeMillis:         p.maxRuntimeMillis,
        WebhookURL:               p.webhook.URL,
        WebhookBearer:            p.webhook.BearerToken,
        WebhookAllowInsecureHTTP: p.webhook.AllowInsecureHTTP,
        Policy:                   in.Policy,
    }, feedback.Progress)
    result := RunResult{Run: submitted.Run}
    if err != nil || p.wait == 0 {
        return result, err
    }
    return c.observeSubmitted(ctx, result, p, in, feedback)
}

func (c *Projects) observeSubmitted(ctx context.Context, result RunResult, p runPlan, in RunInput, feedback RunFeedback) (RunResult, error) {
    // This invocation has already verified the exact runner in the new binding.
    service := *c.Runs
    service.Runner = nil
    result.Observed = true
    ref := result.Run.Ref
    var observed execution.View
    var err error
    if feedback.Log == nil {
        observed, err = service.ObserveLifecycle(ctx, ref, p.wait, p.tail, in.Policy.Batch)
        observed.CapFailureLog()
    } else {
        progress(feedback.Progress, Progress{Stage: "run_accepted", RunID: ref.ID})
        observed, err = service.Follow(ctx, ref, p.wait, p.tail, in.Policy.Batch, feedback.Log)
        observed.Log = nil // The sink already consumed the log.
    }
    observed.Shutdown = result.Run.Shutdown
    result.Run = &observed
    if err != nil {
        return result, err
    }
    return c.finalizeRun(ctx, result, in, feedback.Progress)
}

func (c *Projects) finalizeRun(ctx context.Context, result RunResult, in RunInput, emit ProgressFunc) (RunResult, error) {
    run := result.Run
    if run == nil {
        return result, nil
    }
    if in.Pull && run.Status == "succeeded" {
        pulled, err := c.pullRunOutputs(ctx, run.ID, in.Into, in.Policy, emit)
        run.Pull = pulled
        if err != nil {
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
    keys := p.execution.EnvironmentKeys()
    source := func(explicit, project, user bool) []string {
        switch {
        case explicit:
            return []string{"flag"}
        case project:
            return []string{"project"}
        case user:
            return []string{"user"}
        default:
            return []string{"default"}
        }
    }
    targetSource := "project"
    if p.project.Target != "" {
        targetSource = "local_selection"
    }
    if in.Target != nil {
        targetSource = "flag"
    }
    modeSource := "default"
    if _, ok := c.Settings.RunModes[p.target]; ok {
        modeSource = "user"
    }
    if (in.Queue != nil && *in.Queue) || (in.Direct != nil && *in.Direct) {
        modeSource = "flag"
    }
    f, g := p.file, c.Settings
    provenance := map[string][]string{
        "target": {targetSource}, "run_mode": {modeSource},
        "command":                source(len(in.Args) > 0, len(in.Args) == 0, false),
        "wait":                   source(in.Wait != nil, f.Run.Wait != "", g.Run.Wait != ""),
        "logs.tail":              source(false, f.Logs.Tail != nil, g.Logs.Tail != nil),
        "sync.mode":              source(false, f.Sync.Mode != "", g.Sync.Mode != ""),
        "sync.respect_gitignore": source(false, f.Sync.RespectGitignore != nil, g.Sync.RespectGitignore != nil),
        "sync.exclude":           {"default"}, "outputs": source(false, len(f.Outputs.Paths) > 0, false),
        "pull.base_dir": source(false, f.Pull.BaseDir != "", g.Pull.BaseDir != ""),
        "pull.checksum": source(false, f.Pull.Checksum != nil, g.Pull.Checksum != nil),
        "setup":         source(false, f.Run.Setup != "", false), "environment_keys": source(len(in.Env) > 0, len(f.Run.Env) > 0, false),
        "remote_directory": source(false, f.RemoteDir != "", false),
    }
    if len(in.Env) > 0 && len(f.Run.Env) > 0 {
        provenance["environment_keys"] = []string{"project", "flag"}
    }
    if len(p.execution.SharedDirs) > 0 {
        provenance["shared_dirs"] = []string{"project"}
    }
    if len(g.Sync.Exclude) > 0 {
        provenance["sync.exclude"] = append(provenance["sync.exclude"], "user")
    }
    if len(f.Sync.Exclude) > 0 {
        provenance["sync.exclude"] = append(provenance["sync.exclude"], "project")
    }
    if p.metadata.Name != "" {
        provenance["name"] = []string{"flag"}
    }
    if len(p.metadata.Tags) > 0 {
        provenance["tags"] = []string{"flag"}
    }
    if in.JobKey != nil && *in.JobKey != "" {
        provenance["job_key"] = []string{"flag"}
    }
    if in.AutoStop {
        provenance["auto_stop"] = []string{"flag"}
    }
    if in.MaxRuntime != nil || f.Run.MaxRuntime != "" || g.Run.MaxRuntime != "" {
        provenance["max_runtime"] = source(in.MaxRuntime != nil, f.Run.MaxRuntime != "", g.Run.MaxRuntime != "")
    }
    if p.webhook.URL != "" {
        provenance["webhook"] = source(in.Webhook != nil, f.Notify.Webhook != "", g.Notify.Webhook != "")
    }
    remote := f.RemoteDir
    if remote == "" && p.project.ID != "" {
        remote = path.Join(p.machine.RemoteBase, p.project.ID)
    }
    if in.Shutdown != nil {
        provenance["shutdown"] = []string{"flag"}
    }
    return execution.RunPreview{
        Shutdown:          in.Shutdown,
        DryRun:            true,
        Root:              p.root,
        Target:            p.target,
        RunMode:           p.mode,
        Args:              p.execution.Args,
        SetupPresent:      p.execution.Setup != "",
        EnvironmentKeys:   keys,
        SharedDirs:        p.execution.SharedDirs,
        RemoteBase:        p.machine.RemoteBase,
        RemoteDirectory:   remote,
        ExistingProjectID: p.project.ID,
        WaitMillis:        p.wait.Milliseconds(),
        MaxRuntimeMillis:  p.maxRuntimeMillis,
        Tail:              p.tail,
        Outputs:           p.execution.Outputs,
        Pull:              p.pull,
        Source:            p.source,
        Metadata:          p.metadata,
        JobKey:            value(in.JobKey),
        AutoStop:          in.AutoStop,
        Webhook:           p.webhook.URL,
        Provenance:        provenance,
    }
}
