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
)

// RunInput retains explicit overrides separately from configuration defaults.
type RunInput struct {
    Target     *string
    Wait       *string
    Args       []string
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
    root      string
    file      config.ProjectFile
    project   config.Project
    target    string
    machine   config.Target
    source    sources.Plan
    pull      config.PullPolicy
    metadata  task.RunMetadata
    execution execution.ExecutionSpec
    wait      time.Duration
    tail      int
    mode      config.RunMode
    webhook   webhook.Config
    existing  task.RunRef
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
    p.execution, err = execution.ResolveExecution(p.file, in.Args)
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
    p.source, err = c.sourcePlan(ctx, p.root, p.file, policy, p.pull)
    if err != nil {
        return p, err
    }
    p.project, err = c.State.Existing(p.root)
    if err != nil {
        return p, err
    }
    p.target, p.machine, err = config.Resolve(value(in.Target), p.project, p.file, c.Settings)
    p.mode = c.Settings.RunMode(p.target)
    if in.Queue != nil && *in.Queue {
        p.mode = config.RunQueue
    } else if in.Direct != nil && *in.Direct {
        p.mode = config.RunDirect
    }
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
        return RunResult{Run: &existing}, task.JobKeyExists()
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
    // Single-path auto-stop: foreground --wait on a cloud target stops via cloud power_off API
    // locally after pull completes; detached runs and static SSH targets use remote shutdown.
    remoteAutoStop := in.AutoStop && (p.wait == 0 || p.machine.Cloud == nil || c.Cloud == nil)
    submit := execution.SubmitInput{
        Project:                  p.project,
        File:                     p.file,
        Target:                   p.target,
        Connection:               p.machine,
        RemoteDir:                remote,
        Plan:                     p.source,
        Args:                     in.Args,
        Metadata:                 p.metadata,
        Batch:                    in.Policy.Batch,
        AutoStop:                 remoteAutoStop,
        WebhookURL:               p.webhook.URL,
        WebhookBearer:            p.webhook.BearerToken,
        WebhookAllowInsecureHTTP: p.webhook.AllowInsecureHTTP,
    }
    if in.JobKey != nil {
        submit.Claim = func(ctx context.Context, ref task.RunRef) (task.RunRef, error) {
            return c.State.ClaimJob(ctx, *in.JobKey, ref, nil)
        }
    }
    submitted, err := c.Runs.Submit(ctx, submit, func(stage string) { progress(feedback.Progress, Progress{Stage: "run_" + stage}) })
    result := RunResult{}
    if submitted.ID != "" {
        result.Run = &submitted
    }
    if err != nil || p.wait == 0 {
        return result, err
    }
    result.Observed = true
    if feedback.Log == nil {
        observed, obsErr := c.Runs.Observe(ctx, submitted.Ref, p.wait, p.tail, in.Policy.Batch)
        result.Run = &observed
        if obsErr != nil {
            return result, obsErr
        }
        return c.finalizeRun(ctx, result, p.machine, in, feedback.Progress)
    }
    progress(feedback.Progress, Progress{Stage: "run_accepted", RunID: submitted.ID})
    observed, obsErr := c.Runs.Follow(ctx, submitted.Ref, p.wait, p.tail, in.Policy.Batch, feedback.Log)
    observed.Log = nil // The sink already consumed the log; do not repeat it in the final view.
    result.Run = &observed
    if obsErr != nil {
        return result, obsErr
    }
    return c.finalizeRun(ctx, result, p.machine, in, feedback.Progress)
}

func (c *Projects) runQueued(ctx context.Context, p runPlan, in RunInput, feedback RunFeedback) (RunResult, error) {
    if c.queues == nil {
        return RunResult{}, queueFailure("QUEUE_UNAVAILABLE", nil)
    }
    remoteAutoStop := in.AutoStop && (p.wait == 0 || p.machine.Cloud == nil || c.Cloud == nil)
    submitted, err := c.queues.submitPlanned(ctx, p, QueueSubmitInput{
        JobKey:                   in.JobKey,
        AllowLarge:               in.AllowLarge,
        AutoStop:                 remoteAutoStop,
        WebhookURL:               p.webhook.URL,
        WebhookBearer:            p.webhook.BearerToken,
        WebhookAllowInsecureHTTP: p.webhook.AllowInsecureHTTP,
        Policy:                   in.Policy,
    }, feedback.Progress)
    result := RunResult{Run: submitted.Run}
    if err != nil || p.wait == 0 {
        return result, err
    }
    result.Observed = true
    if feedback.Log == nil {
        observed, obsErr := c.Runs.ObserveLifecycle(ctx, submitted.Run.Ref, p.wait, p.tail, in.Policy.Batch)
        result.Run = &observed
        if obsErr != nil {
            return result, obsErr
        }
        return c.finalizeRun(ctx, result, p.machine, in, feedback.Progress)
    }
    progress(feedback.Progress, Progress{Stage: "run_accepted", RunID: submitted.Run.ID})
    deadline := time.Now().Add(p.wait)
    ref := submitted.Run.Ref
    for {
        req, qErr := c.queues.ObserveQueue(ctx, ref, in.Policy.Batch)
        if qErr != nil {
            observed := execution.SavedView(ref)
            result.Run = &observed
            if ctx.Err() != nil {
                return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
            }
            return result, qErr
        }
        if req != nil && req.AttemptedAt != nil {
            if req.State == "submitted" || req.State == "completed" {
                ref.Submission = "submitted"
            } else {
                ref.Submission = "uncertain"
            }
            ref.AttemptedAt = req.AttemptedAt
            break
        }
        if req != nil && req.State == "canceled" && req.AttemptedAt == nil {
            observed := execution.SavedView(ref)
            observed.Queue = req
            observed.Status = "stopped"
            observed.Reason = "QUEUE_CANCELED"
            result.Run = &observed
            return result, nil
        }
        remaining := time.Until(deadline)
        if remaining <= 0 {
            observed := execution.SavedView(ref)
            observed.Queue = req
            if req != nil && (req.State == "queued" || req.State == "preparing") {
                observed.Status = req.State
            }
            result.Run = &observed
            return result, nil
        }
        delay := min(time.Second, remaining)
        timer := time.NewTimer(delay)
        select {
        case <-ctx.Done():
            timer.Stop()
            observed := execution.SavedView(ref)
            observed.Queue = req
            if req != nil && (req.State == "queued" || req.State == "preparing") {
                observed.Status = req.State
            }
            result.Run = &observed
            return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
        case <-timer.C:
        }
    }
    remaining := max(time.Until(deadline), time.Millisecond)
    observed, obsErr := c.Runs.Follow(ctx, ref, remaining, p.tail, in.Policy.Batch, feedback.Log)
    observed.Log = nil
    result.Run = &observed
    if obsErr != nil {
        return result, obsErr
    }
    return c.finalizeRun(ctx, result, p.machine, in, feedback.Progress)
}

func (c *Projects) finalizeRun(ctx context.Context, result RunResult, machine config.Target, in RunInput, emit ProgressFunc) (RunResult, error) {
    result, pullErr := c.maybeAutoPull(ctx, result, in, emit)
    if pullErr != nil {
        return result, pullErr
    }
    if !in.AutoStop || result.Run == nil || (result.Run.Status != "succeeded" && result.Run.Status != "failed") {
        return result, nil
    }
    if machine.Cloud != nil && c.Cloud != nil {
        stopRes, stopErr := c.stopCloudInstance(ctx, result.Run.Target, *machine.Cloud)
        result.Run.AutoStop = &stopRes
        return result, stopErr
    }
    result.Run.AutoStop = &execution.AutoStopResult{
        Target: result.Run.Target,
        Method: "remote_shutdown",
        Status: "scheduled",
    }
    return result, nil
}

func (c *Projects) stopCloudInstance(ctx context.Context, target string, binding cloud.Binding) (execution.AutoStopResult, error) {
    stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
    defer cancel()
    receipt, err := c.Cloud.PowerWith(stopCtx, cloud.PowerInput{Binding: binding, On: false})
    res := execution.AutoStopResult{
        Target:    target,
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

func (c *Projects) maybeAutoPull(ctx context.Context, result RunResult, in RunInput, emit ProgressFunc) (RunResult, error) {
    if !in.Pull || result.Run == nil || result.Run.Status != "succeeded" {
        return result, nil
    }
    pulled, pullErr := c.Pull(ctx, PullInput{IDs: []string{result.Run.ID}, To: in.Into, Policy: in.Policy}, emit)
    if pulled.Single != nil {
        result.Run.Pull = pulled.Single
    }
    return result, pullErr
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
        "setup":         source(false, f.Run.Setup != "", false), "environment_keys": source(false, len(keys) > 0, false),
        "remote_directory": source(false, f.RemoteDir != "", false),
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
    if p.webhook.URL != "" {
        provenance["webhook"] = source(in.Webhook != nil, f.Notify.Webhook != "", g.Notify.Webhook != "")
    }
    remote := f.RemoteDir
    if remote == "" && p.project.ID != "" {
        remote = path.Join(p.machine.RemoteBase, p.project.ID)
    }
    return execution.RunPreview{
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
