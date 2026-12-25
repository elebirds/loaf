package client

import (
    "context"
    "errors"
    "slices"
    "sync"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
)

// CheckInput selects bounded independent target observations.
type CheckInput struct {
    Target  *string
    Targets []string
    Timeout time.Duration
    Runner  bool
    Policy  CallPolicy
}

// CheckResult carries a native error for presentation and a safe classified failure.
type CheckResult struct {
    Target        string
    Report        ssh.Report
    Runner        *execution.RunnerInfo
    Steps         map[string]string
    ElapsedMillis int64
    Error         error
    FailureKind   string
}

// CheckBatch preserves completed, failed and unexamined rows.
type CheckBatch struct {
    Checks                                  []CheckResult
    Selected, Completed, Failed, Unexamined int
}

// CheckOutcome preserves single and multi-target result shapes.
type CheckOutcome struct {
    Single *CheckResult
    Batch  *CheckBatch
}

// Check validates every selected alias before starting bounded observations.
func (c *Machines) Check(ctx context.Context, in CheckInput) (CheckOutcome, error) {
    multiple := in.Targets != nil
    if in.Timeout <= 0 || (multiple && (len(in.Targets) == 0 || len(in.Targets) > 32 || in.Target != nil)) {
        return CheckOutcome{}, fault.Invalid("--targets", "conflicting_arguments", "check_batch_flags")
    }
    names := in.Targets
    if !multiple {
        name, _, err := machine(ctx, value(in.Target), c.CWD, c.State, c.Settings)
        if err != nil {
            return CheckOutcome{}, err
        }
        names = []string{name}
    }
    for i, name := range names {
        if !config.ValidName(name) || slices.Contains(names[:i], name) {
            return CheckOutcome{}, fault.Invalid("--targets", "conflicting_arguments", "check_batch_flags")
        }
        if _, _, err := config.Resolve(name, config.Project{}, c.Settings); err != nil {
            return CheckOutcome{}, err
        }
    }
    if c.Checker == nil {
        return CheckOutcome{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    checks := CheckBatch{Checks: make([]CheckResult, len(names)), Selected: len(names)}
    examined := make([]bool, len(names))
    jobs := make(chan int)
    var workers sync.WaitGroup
    count := 1
    if in.Policy.Batch {
        count = 4
    }
    for range min(count, len(names)) {
        workers.Go(func() {
            for i := range jobs {
                name := names[i]
                row := CheckResult{Target: name, Steps: map[string]string{"connect": "unconfirmed", "authentication": "unconfirmed", "platform": "not_checked", "runner": "not_checked"}}
                checks.Checks[i] = row
                if ctx.Err() != nil {
                    continue
                }
                examined[i] = true
                target := c.Settings.Targets[name]
                request, cancel := context.WithTimeout(ctx, in.Timeout)
                started := time.Now()
                row.Report, row.Error = c.Checker.Check(request, target, target.RemoteBase, in.Policy.Batch)
                if row.Report.OS != "" {
                    row.Steps["connect"], row.Steps["authentication"], row.Steps["platform"] = "verified", "verified", "verified"
                    if row.Report.OS != "Linux" || (row.Report.Arch != "x86_64" && row.Report.Arch != "aarch64") {
                        row.Steps["platform"] = "unsupported"
                    }
                }
                if row.Error == nil && in.Runner {
                    if c.Runner == nil {
                        row.Error = fault.New("BUILD_REQUIRED", "runner_missing", nil)
                    } else {
                        info, err := c.Runner.Verify(request, target, row.Report.Arch, in.Policy.Batch)
                        row.Error = err
                        if err == nil {
                            row.Runner = &info
                            row.Steps["runner"] = "verified"
                        }
                    }
                    if row.Error != nil {
                        row.Steps["runner"] = "failed"
                    }
                }
                row.ElapsedMillis = time.Since(started).Milliseconds()
                if row.Error != nil {
                    if request.Err() != nil {
                        // Keep the original fault and verified report, while
                        // making the observation deadline visible to all
                        // consumers, including the ordinary CLI error adapter.
                        row.Error = errors.Join(row.Error, request.Err())
                    }
                    row.FailureKind = ssh.FailureKind(row.Error)
                    if row.FailureKind == "authentication" {
                        row.Steps["authentication"] = "failed"
                    }
                }
                cancel()
                checks.Checks[i] = row
            }
        })
    }
    for i := range names {
        jobs <- i
    }
    close(jobs)
    workers.Wait()
    for i, row := range checks.Checks {
        if !examined[i] {
            checks.Unexamined++
        } else if row.Error != nil {
            checks.Failed++
        } else {
            checks.Completed++
        }
    }
    result := CheckOutcome{Batch: &checks}
    if !multiple {
        result = CheckOutcome{Single: &checks.Checks[0]}
    }
    if !multiple {
        if checks.Unexamined > 0 {
            return result, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
        }
        return result, checks.Checks[0].Error
    }
    if checks.Failed > 0 || checks.Unexamined > 0 {
        return result, fault.New("CHECK_PARTIAL", "check_batch_partial", nil)
    }
    return result, nil
}
