package cli

import (
    "context"
    "fmt"

    "github.com/elebirds/loaf/internal/client"
    execution "github.com/elebirds/loaf/internal/run"
)

func (c *invocation) runInput() (client.RunInput, error) {
    v := c.grammar.Run
    args, err := commandArgs(v.Argv, false)
    shutdown, e := shutdownPlan(v.ShutdownAfter, v.ShutdownAt, nil, nil)
    if e != nil {
        return client.RunInput{}, e
    }
    return client.RunInput{
        Shutdown:   shutdown,
        Target:     c.grammar.Target,
        Wait:       v.Wait,
        Timeout:    v.Timeout,
        MaxRuntime: v.MaxRuntime,
        Args:       args,
        Env:        v.Env,
        Name:       v.Name,
        Tags:       v.Tag,
        JobKey:     v.JobKey,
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
    result, err := c.app.Projects.Run(ctx, in, feedback)
    if result.Preview != nil {
        return *result.Preview, err
    }
    if result.Run != nil {
        view := *result.Run
        if feedback.Log != nil {
            // The human stream has already shown these lines. Keep the
            // persisted tail for later status queries.
            view.LogTail = ""
        }
        if result.Observed {
            return waitedRun{View: view, TimedOut: result.TimedOut, Examined: true}, err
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
    emit := c.progress
    if in.DryRun {
        emit = nil
    }
    result, err := c.app.Projects.Sync(ctx, in, emit)
    if err != nil {
        return nil, err
    }
    return result, nil
}
