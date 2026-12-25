package client

import (
    "context"
    "errors"
    "time"

    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
)

// CheckInput selects one machine.
type CheckInput struct {
    Target  *string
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

// Check probes the selected machine once and optionally verifies its runner.
func (c *Machines) Check(ctx context.Context, in CheckInput) (*CheckResult, error) {
    if in.Timeout <= 0 {
        return nil, fault.Invalid("--timeout", "out_of_range", "check_timeout")
    }
    name, target, err := machine(ctx, value(in.Target), c.CWD, c.State, c.Settings)
    if err != nil {
        return nil, err
    }
    if c.Checker == nil {
        return nil, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    if ctx.Err() != nil {
        return nil, fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", ctx.Err())
    }
    row := &CheckResult{Target: name, Steps: map[string]string{"connect": "unconfirmed", "authentication": "unconfirmed", "platform": "not_checked", "runner": "not_checked"}}
    request, cancel := context.WithTimeout(ctx, in.Timeout)
    defer cancel()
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
    return row, row.Error
}
