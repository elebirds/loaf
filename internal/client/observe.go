package client

import (
    "context"
    "time"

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
    var ref task.RunRef
    var err error
    if in.ID != "" {
        ref, project.Root, err = c.State.LookupRun(in.ID)
    } else {
        project, err = c.boundProject(ctx)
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
        if in.ID != "" && ref.Connection.Cloud != nil {
            cwd, pathErr := localpath.Canonical(c.CWD)
            result.OutsideProject = pathErr != nil || !localpath.Contains(project.Root, cwd)
        }
        return result, err
    }
    limit := 20
    if in.Limit != nil {
        limit = *in.Limit
    }
    if limit < 1 || limit > 1000 {
        return PSResult{}, fault.Invalid("--limit", "out_of_range", "ps_invalid_limit")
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

// WaitInput configures waiting with optional download and cloud shutdown.
type WaitInput struct {
    ID       string
    Timeout  *time.Duration
    Pull     bool
    Into     *string
    AutoStop bool
    Policy   CallPolicy
}

// Wait observes one run, then applies the requested download and cloud shutdown.
func (c *Projects) Wait(ctx context.Context, in WaitInput) (execution.WaitResult, error) {
    if err := validatePullDirectory(in.Pull, in.Into); err != nil {
        return execution.WaitResult{}, err
    }
    if in.Timeout != nil && *in.Timeout <= 0 {
        return execution.WaitResult{}, fault.Invalid("--timeout", "out_of_range", "wait_timeout")
    }
    if c.Runs == nil {
        return execution.WaitResult{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    ref, _, err := c.State.LookupRun(in.ID)
    if err != nil {
        return execution.WaitResult{}, err
    }
    if !ref.Visible() {
        return execution.WaitResult{}, fault.New("RUN_NOT_FOUND", "run_not_found", nil)
    }
    if in.AutoStop && (ref.Connection.Cloud == nil || c.Cloud == nil) {
        return execution.WaitResult{}, fault.Invalid("--auto-stop", "invalid_value", "wait_auto_stop_cloud_only")
    }
    result, err := c.Runs.Wait(ctx, ref, execution.WaitOptions{Timeout: value(in.Timeout), Batch: in.Policy.Batch})
    if err == nil && in.Pull {
        err = c.pullWaitOutputs(ctx, PullInput{Into: in.Into, Policy: in.Policy}, nil, &result.View)
    }
    if err == nil && in.AutoStop && wire.AutoStopEligible(result.Status, result.Reason) {
        stop, stopErr := c.stopCloudIfIdle(ctx, ref, in.Policy.Batch)
        result.AutoStop = &stop
        return result, stopErr
    }
    return result, err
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
    tail := 100
    if in.Tail != nil {
        tail = *in.Tail
    }
    if tail < 0 || tail > 10000 {
        return LogsResult{}, fault.Invalid("--tail", "out_of_range", "invalid_tail")
    }
    ref, _, err := c.State.LookupRun(in.ID)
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
    observed, err := c.Runs.Follow(ctx, ref, tail, in.Policy.Batch, feedback.Emit)
    return LogsResult{View: observed}, err
}
