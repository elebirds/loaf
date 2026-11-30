package cli

import (
    "context"
    "fmt"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
)

func (c *invocation) runInput() (client.RunInput, error) {
    v := c.grammar.Run
    args, err := commandArgs(v.Argv, false)
    return client.RunInput{
        Target:     c.grammar.Target,
        Wait:       v.Wait,
        MaxRuntime: v.MaxRuntime,
        Args:       args,
        Env:        v.Env,
        Name:       v.Name,
        Tags:       v.Tag,
        JobKey:     v.JobKey,
        Queue:      v.Queue,
        Direct:     v.Direct,
        Pull:       v.Pull,
        Into:       v.Into,
        AllowLarge: v.AllowLarge,
        Checksum:   v.Checksum,
        AutoStop:   v.AutoStop,
        Webhook:    v.Webhook,
        DryRun:     v.DryRun,
        Policy:     c.policy,
    }, err
}

// submitRun adapts the command directly to the shared project workflow.
func (c *invocation) submitRun(ctx context.Context, in client.RunInput) (any, error) {
    feedback := client.RunFeedback{Progress: c.progress}
    if !c.output.json {
        lastPhase := ""
        feedback.Log = func(v execution.View, kind string) error {
            if v.Phase != "" && v.Phase != lastPhase {
                lastPhase = v.Phase
                fmt.Fprintln(c.output.err, localizedRunPhase(v.Phase, c.output.locale))
            }
            return writeLog(c.output.out, v)
        }
    }
    var result client.RunResult
    err := c.input.WithNative(ctx, func() error {
        var callErr error
        result, callErr = c.app.Projects.Run(ctx, in, feedback)
        return callErr
    })
    if result.Preview != nil {
        return *result.Preview, err
    }
    if result.Run != nil {
        c.output.waited = result.Observed
        view := *result.Run
        if feedback.Log != nil {
            // The human stream has already shown these lines. Keep the
            // persisted tail for later status queries.
            view.LogTail = ""
        }
        return view, err
    }
    return nil, err
}

func (c *invocation) syncInput() client.SyncInput {
    v := c.grammar.Sync
    return client.SyncInput{
        Target:           c.grammar.Target,
        DryRun:           v.DryRun,
        Mode:             v.Mode,
        RespectGitignore: v.RespectGitignore,
        Exclude:          v.Exclude,
        Checksum:         v.Checksum,
        AllowLarge:       v.AllowLarge,
        Policy:           c.policy,
    }
}

// syncProject preserves complete sync and target-free dry-run calls.
func (c *invocation) syncProject(ctx context.Context, in client.SyncInput) (any, error) {
    var result client.SyncResult
    var err error
    if in.DryRun {
        result, err = c.app.Projects.Sync(ctx, in, nil)
    } else {
        entered := false
        err = c.input.WithNative(ctx, func() error {
            entered = true
            var callErr error
            result, callErr = c.app.Projects.Sync(ctx, in, c.progress)
            return callErr
        })
        if !entered && err != nil && ctx.Err() != nil {
            canceled := fault.Wrap("SYNC_CANCELED", "sync_canceled", ctx.Err())
            canceled.Hint = "sync_retry"
            err = canceled
        }
    }
    if err != nil {
        return nil, err
    }
    return result, nil
}
