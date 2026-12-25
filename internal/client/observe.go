package client

import (
    "context"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/localpath"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

// PSInput selects either one run or a bounded project history.
type PSInput struct {
    ID                         string
    JobKey                     *string
    Local                      bool
    Refresh                    bool
    Limit                      *int
    Target, Name, Since, Until *string
    Statuses, Tags             []string
    Policy                     CallPolicy
}

// PSResult preserves distinct single-run, offline and list contracts.
type PSResult struct {
    View           *execution.View
    Details        *execution.LocalDetails
    History        *execution.History
    OutsideProject bool
}

// PS observes saved bindings, never redirects an existing run to a new target.
func (c *Projects) PS(ctx context.Context, in PSInput) (PSResult, error) {
    if in.ID != "" && in.JobKey != nil {
        return PSResult{}, fault.Invalid("run-id/--job-key", "conflicting_arguments", "ps_selection")
    }
    single := in.ID != "" || in.JobKey != nil
    if single && (in.Target != nil || in.Name != nil || in.Since != nil || in.Until != nil || in.Limit != nil || in.Statuses != nil || in.Tags != nil) {
        selector := "run-id"
        if in.JobKey != nil {
            selector = "--job-key"
        }
        return PSResult{}, fault.Invalid(selector, "conflicting_arguments", "ps_list_only")
    }
    service := c.Runs
    if in.Local {
        service = &execution.Service{Index: c.State, Observations: c.State}
    }
    if service == nil {
        return PSResult{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    var project config.Project
    var file config.ProjectFile
    var ref task.RunRef
    var err error
    if in.ID != "" {
        ref, project.Root, err = c.State.LookupRun(in.ID)
    } else {
        project, file, err = c.boundProject(ctx)
        if err == nil && in.JobKey != nil {
            ref, err = c.State.FindJob(ctx, project.ID, *in.JobKey)
            if err == nil && ref.ID == "" {
                return PSResult{}, fault.New("JOB_KEY_NOT_FOUND", "job_key_not_found", nil)
            }
        }
    }
    if err != nil {
        return PSResult{}, err
    }
    if single {
        if in.Local {
            detail, err := service.Inspect(project.Root, ref)
            if err != nil {
                return PSResult{}, err
            }
            if current := c.Settings.Targets[ref.Target].Cloud; current != nil && detail.Instance != nil && current.Ref != *detail.Instance {
                detail.CurrentInstance = new(current.Ref)
            }
            return PSResult{Details: &detail}, nil
        }
        observed, err := service.ObserveCached(ctx, ref, 0, 0, in.Policy.Batch, in.Refresh)
        observed.Log = nil
        result := PSResult{View: &observed}
        if in.ID != "" {
            cwd, pathErr := localpath.Canonical(c.CWD)
            result.OutsideProject = pathErr != nil || !localpath.Contains(project.Root, cwd)
        }
        return result, err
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

// WaitInput configures bounded waiting with optional download and cloud shutdown.
type WaitInput struct {
    IDs      []string
    Tags     []string
    Timeout  time.Duration
    FailFast bool
    Pull     bool
    Into     *string
    AutoStop bool
    Policy   CallPolicy
}

// Wait observes a frozen set, then applies the requested download and cloud shutdown.
func (c *Projects) Wait(ctx context.Context, in WaitInput, changed func(execution.View)) (execution.WaitResult, error) {
    if err := validatePullDirectory(in.Pull, in.Into); err != nil {
        return execution.WaitResult{}, err
    }
    if in.Timeout <= 0 || in.Timeout > 24*time.Hour {
        return execution.WaitResult{}, fault.Invalid("--timeout", "out_of_range", "wait_timeout")
    }
    if c.Runs == nil {
        return execution.WaitResult{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    var refs []task.RunRef
    var downloads pullProjects
    var err error
    // A default download or a shutdown needs the submitting project.
    if len(in.IDs) > 0 && len(in.Tags) == 0 && !in.AutoStop && (!in.Pull || in.Into != nil) {
        refs, downloads, err = c.savedAttempts(in.IDs, in.Pull, nil)
    } else {
        project, file, bindErr := c.boundProject(ctx)
        if bindErr != nil {
            return execution.WaitResult{}, bindErr
        }
        refs, err = c.Runs.Freeze(project.ID, in.IDs, in.Tags)
        if err == nil && in.Pull {
            downloads, err = c.projectDownloads(project, file, nil)
        }
    }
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
    result, waitErr := c.Runs.Wait(ctx, refs, execution.WaitOptions{
        Timeout: in.Timeout, Batch: in.Policy.Batch, FailFast: in.FailFast,
    }, changed)
    var pullErr error
    if in.Pull {
        pullErr = c.pullWaitOutputs(ctx, downloads, in, result.Runs)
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
    if waitErr != nil {
        return result, waitErr
    }
    if pullErr != nil {
        return result, pullErr
    }
    return result, stopErr
}

func (c *Projects) pullWaitOutputs(ctx context.Context, downloads pullProjects, in WaitInput, runs []execution.View) error {
    var completed []*execution.View
    for i := range runs {
        if runs[i].Status == "succeeded" && runs[i].QueryError == "" {
            completed = append(completed, &runs[i])
        }
    }
    if len(completed) == 0 {
        return nil
    }
    input := PullInput{Into: in.Into, Policy: in.Policy}
    return c.pullCompleted(ctx, downloads, input, nil, completed...)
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
    tail, err := config.ResolveTail(c.Settings.Logs, config.LogSettings{Tail: in.Tail})
    if err != nil {
        return LogsResult{}, err
    }
    var ref task.RunRef
    var file config.ProjectFile
    if in.ID != "" {
        var root string
        ref, root, err = c.State.LookupRun(in.ID)
        if err == nil && in.Tail == nil {
            file, _, err = config.ReadProject(root)
        }
    } else {
        var project config.Project
        project, file, err = c.boundProject(ctx)
        if err == nil {
            ref, err = c.Runs.Select(project.ID, "")
        }
    }
    if err != nil {
        return LogsResult{}, err
    }
    if in.Tail == nil && file.Logs.Tail != nil {
        tail, err = config.ResolveTail(file.Logs)
        if err != nil {
            return LogsResult{}, err
        }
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
