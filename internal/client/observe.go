package client

import (
    "context"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/webhook"
    "github.com/elebirds/loaf/internal/wire"
)

// PSInput selects either one run or a bounded project history.
type PSInput struct {
    ID                         string
    Local                      bool
    Refresh                    bool
    Wait                       string
    Limit                      *int
    Target, Name, Since, Until *string
    Statuses, Tags             []string
    Policy                     CallPolicy
}

// PSResult preserves distinct single-run, offline and list contracts.
type PSResult struct {
    View    *execution.View
    Details *execution.LocalDetails
    History *execution.History
}

// PS observes saved bindings, never redirects an existing run to a new target.
func (c *Projects) PS(ctx context.Context, in PSInput) (PSResult, error) {
    budget, err := config.ResolveWait(in.Wait)
    if err != nil {
        return PSResult{}, err
    }
    if (in.ID == "" || in.Local) && budget > 0 {
        return PSResult{}, fault.Invalid("--wait", "conflicting_arguments", "ps_wait_single")
    }
    if in.ID != "" && (in.Target != nil || in.Name != nil || in.Since != nil || in.Until != nil || in.Limit != nil || in.Statuses != nil || in.Tags != nil) {
        return PSResult{}, fault.Invalid("run-id", "conflicting_arguments", "ps_list_only")
    }
    service := c.Runs
    if in.Local {
        service = &execution.Service{Index: c.State, Observations: c.State}
    }
    if service == nil {
        return PSResult{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    project, file, err := c.boundProject(ctx)
    if err != nil {
        return PSResult{}, err
    }
    if in.ID != "" {
        if in.Local {
            detail, err := c.inspectLocal(project, in.ID)
            if err != nil {
                return PSResult{}, err
            }
            return PSResult{Details: &detail}, nil
        }
        ref, err := service.Select(project.ID, in.ID)
        if err != nil {
            return PSResult{}, err
        }
        tail := 0
        if budget > 0 {
            tail, err = config.ResolveTail(c.Settings.Logs, file.Logs)
            if err != nil {
                return PSResult{}, err
            }
        }
        observed, err := service.ObserveCached(ctx, ref, budget, tail, in.Policy.Batch, in.Refresh)
        if budget == 0 {
            observed.Log = nil
        }
        return PSResult{View: &observed}, err
    }
    layers := []config.StatusSettings{c.Settings.Status, file.Status}
    if in.Limit != nil {
        layers = append(layers, config.StatusSettings{Limit: in.Limit})
    }
    limit, err := config.ResolveStatusLimit(layers...)
    if err != nil {
        return PSResult{}, err
    }
    filters := execution.HistoryFilters{Statuses: in.Statuses, Target: value(in.Target), Name: value(in.Name), Tags: in.Tags, Refresh: in.Refresh}
    for _, bound := range []struct {
        input *string
        dest  **time.Time
    }{{in.Since, &filters.Since}, {in.Until, &filters.Until}} {
        if bound.input == nil {
            continue
        }
        parsed, err := time.Parse(time.RFC3339Nano, *bound.input)
        if err != nil {
            return PSResult{}, fault.Invalid("--since/--until", "invalid_type", "ps_invalid_time")
        }
        parsed = parsed.UTC()
        *bound.dest = &parsed
    }
    if in.Target != nil && !config.ValidName(*in.Target) {
        return PSResult{}, fault.New("BAD_CONFIG", "invalid_target", nil)
    }
    var history execution.History
    if in.Local {
        history, err = service.LocalHistory(ctx, project.ID, filters, limit)
    } else {
        history, err = service.History(ctx, project.ID, filters, limit, in.Policy.Batch)
    }
    return PSResult{History: &history}, err
}

// Inspect reads only the current project's saved public facts.
func (c *Projects) Inspect(ctx context.Context, id string) (execution.LocalDetails, error) {
    project, _, err := c.boundProject(ctx)
    if err != nil {
        return execution.LocalDetails{}, err
    }
    return c.inspectLocal(project, id)
}

func (c *Projects) inspectLocal(project config.Project, id string) (execution.LocalDetails, error) {
    service := execution.Service{Index: c.State, Observations: c.State}
    details, err := service.Inspect(project, id)
    if current := c.Settings.Targets[details.Target].Cloud; current != nil && details.Instance != nil && current.Ref != *details.Instance {
        details.CurrentInstance = new(current.Ref)
    }
    return details, err
}

// InspectJob resolves a caller key offline before reading the original locator.
func (c *Projects) InspectJob(ctx context.Context, key string) (execution.LocalDetails, error) {
    project, _, err := c.boundProject(ctx)
    if err != nil {
        return execution.LocalDetails{}, err
    }
    ref, err := c.State.FindJob(ctx, project.ID, key)
    if err != nil {
        return execution.LocalDetails{}, err
    }
    if ref.ID == "" {
        return execution.LocalDetails{}, fault.New("JOB_KEY_NOT_FOUND", "job_key_not_found", nil)
    }
    return c.inspectLocal(project, ref.ID)
}

// WaitInput configures bounded waiting with optional auto-pull, cloud auto-stop, and webhook notification.
type WaitInput struct {
    IDs      []string
    Tags     []string
    Timeout  time.Duration
    FailFast bool
    Pull     bool
    Into     *string
    AutoStop bool
    Webhook  *string
    Policy   CallPolicy
}

// Wait observes a frozen set, then applies the requested pull, cloud stop, and notification.
func (c *Projects) Wait(ctx context.Context, in WaitInput, changed func(execution.View)) (execution.WaitResult, error) {
    if in.Timeout <= 0 || in.Timeout > 24*time.Hour {
        return execution.WaitResult{}, fault.Invalid("--timeout", "out_of_range", "wait_timeout")
    }
    if c.Runs == nil {
        return execution.WaitResult{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    project, file, err := c.boundProject(ctx)
    if err != nil {
        return execution.WaitResult{}, err
    }
    refs, err := c.Runs.Freeze(project.ID, in.IDs, in.Tags)
    if err != nil {
        return execution.WaitResult{}, err
    }
    var cloudTargets []task.RunRef
    if in.AutoStop {
        seen := map[cloud.Ref]bool{}
        for _, ref := range refs {
            if ref.Connection.Cloud == nil || seen[ref.Connection.Cloud.Ref] {
                continue
            }
            seen[ref.Connection.Cloud.Ref] = true
            cloudTargets = append(cloudTargets, ref)
        }
        if len(cloudTargets) == 0 || c.Cloud == nil {
            return execution.WaitResult{}, fault.Invalid("--auto-stop", "invalid_value", "wait_auto_stop_cloud_only")
        }
    }
    var webhookCfg webhook.Config
    var alreadyTerminal map[string]bool
    // Configured run notifications belong to the remote Supervisor. Wait sends
    // independently only when the caller explicitly provides an endpoint for this wait.
    if in.Webhook != nil && strings.TrimSpace(*in.Webhook) != "" {
        webhookCfg, err = resolveWebhook(c.Settings.Notify, file.Notify, in.Webhook, c.LookupEnv)
        if err != nil {
            return execution.WaitResult{}, err
        }
        alreadyTerminal = make(map[string]bool, len(refs))
        for _, ref := range refs {
            if ref.Cleanup != nil {
                alreadyTerminal[ref.ID] = true
                continue
            }
            obs, err := c.State.RunObservation(ref.ProjectID, ref.ID)
            if err != nil {
                return execution.WaitResult{}, fault.At(err, "local_state")
            }
            alreadyTerminal[ref.ID] = obs.Last != nil && wire.Terminal(obs.Last.Status)
        }
    }
    result, waitErr := c.Runs.Wait(ctx, refs, execution.WaitOptions{
        Timeout: in.Timeout, Batch: in.Policy.Batch, FailFast: in.FailFast,
    }, changed)
    var pullErr error
    if in.Pull {
        pullErr = c.pullWaitOutputs(ctx, project, file, in, result.Runs)
    }
    var stopErr error
    if in.AutoStop && !result.FailedFast && pullErr == nil && waitErr == nil && !result.TimedOut && result.Pending == 0 && result.QueryErrors == 0 && result.Interrupted == 0 && len(result.Runs) > 0 {
        eligible := true
        for _, v := range result.Runs {
            if !wire.AutoStopEligible(v.Status, v.Reason) {
                eligible = false
                break
            }
        }
        if eligible {
            for _, ref := range cloudTargets {
                res, err := c.stopCloudIfIdle(ctx, ref, in.Policy.Batch)
                result.AutoStops = append(result.AutoStops, res)
                if err != nil && stopErr == nil {
                    stopErr = err
                }
            }
        }
    }
    if webhookCfg.URL != "" && len(result.Runs) > 0 {
        sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
        for _, v := range result.Runs {
            if !wire.Terminal(v.Status) || alreadyTerminal[v.ID] {
                continue
            }
            _ = webhook.Send(sendCtx, nil, webhookCfg, webhook.Payload{
                Event:      "run.completed",
                RunID:      v.ID,
                JobKey:     v.JobKey,
                Name:       v.Name,
                Target:     v.Target,
                Status:     v.Status,
                ExitCode:   v.ExitCode,
                Reason:     v.Reason,
                LogTail:    v.LogTail,
                OccurredAt: time.Now().UTC(),
            })
        }
        cancel()
    }
    if waitErr != nil {
        return result, waitErr
    }
    if pullErr != nil {
        return result, pullErr
    }
    return result, stopErr
}

func (c *Projects) pullWaitOutputs(ctx context.Context, project config.Project, file config.ProjectFile, in WaitInput, runs []execution.View) error {
    ids := []string{}
    indices := make(map[string]int, len(runs))
    for i, v := range runs {
        if v.Status == "succeeded" && v.QueryError == "" {
            ids = append(ids, v.ID)
            indices[v.ID] = i
        }
    }
    switch len(ids) {
    case 0:
        return nil
    case 1:
        pulled, err := c.pullRunOutputs(ctx, ids[0], in.Into, in.Policy, nil)
        runs[indices[ids[0]]].Pull = pulled
        return err
    }
    into := in.Into
    if into == nil {
        policy, err := config.ResolvePull(c.Settings.Pull, file.Pull)
        if err != nil {
            return err
        }
        base, err := config.PullBase(project.Root, policy)
        if err != nil {
            return err
        }
        into = &base
    }
    input := PullInput{IDs: ids, Into: into, Policy: in.Policy}
    if in.Policy.Batch {
        input.Concurrency = new(min(4, len(ids)))
    }
    pulled, err := c.Pull(ctx, input, nil)
    if pulled.Batch != nil && pulled.Batch.Completed+pulled.Batch.Failed > 0 {
        for _, row := range pulled.Batch.Runs {
            if i, ok := indices[row.Result.RunID]; ok {
                runs[i].Pull = &row.Result
            }
        }
    }
    return err
}

// LogsInput describes bounded log reading or streaming follow.
type LogsInput struct {
    ID     string
    Tail   *int
    Follow bool
    Policy CallPolicy
}

// LogsResult holds the observed run and log chunk.
type LogsResult struct {
    View execution.View
}

// LogsFeedback receives streamed log chunks when Follow is true.
type LogsFeedback struct {
    Emit func(execution.View, string) error
}

// Logs observes or streams logs for one saved run binding.
func (c *Projects) Logs(ctx context.Context, in LogsInput, feedback LogsFeedback) (LogsResult, error) {
    if c.Runs == nil {
        return LogsResult{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    project, file, err := c.boundProject(ctx)
    if err != nil {
        return LogsResult{}, err
    }
    layers := []config.LogSettings{c.Settings.Logs, file.Logs}
    if in.Tail != nil {
        layers = append(layers, config.LogSettings{Tail: in.Tail})
    }
    tail, err := config.ResolveTail(layers...)
    if err != nil {
        return LogsResult{}, err
    }
    ref, err := c.Runs.Select(project.ID, in.ID)
    if err != nil {
        return LogsResult{}, err
    }
    if err := execution.AvailabilityError(ref); err != nil {
        return LogsResult{}, err
    }
    if !in.Follow {
        observed, err := c.Runs.ObserveLifecycle(ctx, ref, 0, tail, in.Policy.Batch)
        return LogsResult{View: observed}, err
    }
    observed, err := c.Runs.Follow(ctx, ref, 0, tail, in.Policy.Batch, feedback.Emit)
    return LogsResult{View: observed}, err
}
