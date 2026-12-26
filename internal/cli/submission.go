package cli

import (
    "context"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/fault"
)

func (c *invocation) run(ctx context.Context) (any, error) {
    v := c.grammar.Run
    if v.Quiet && (c.output.json || v.DryRun || v.Wait || v.Pull) {
        return nil, fault.Invalid("--quiet", "conflicting_arguments", "run_quiet_conflict")
    }
    args, err := commandArgs(v.Argv, false)
    if err != nil {
        return nil, err
    }
    shutdown, err := shutdownPlan(v.ShutdownAfter, v.ShutdownAt, nil, nil)
    if err != nil {
        return nil, err
    }
    result, err := c.app.Projects.Run(ctx, client.RunInput{
        Shutdown:   shutdown,
        Target:     c.grammar.Target,
        OnRun:      v.OnRun,
        Wait:       v.Wait,
        MaxRuntime: v.MaxRuntime,
        Args:       args,
        Env:        v.Env,
        JobKey:     v.JobKey,
        Direct:     v.Direct,
        Priority:   v.Priority,
        Pull:       v.Pull,
        AllowLarge: v.AllowLarge,
        Checksum:   v.Checksum,
        AutoStop:   v.AutoStop,
        DryRun:     v.DryRun,
        Policy:     c.policy,
    }, c.progress)
    if result.Preview != nil {
        return *result.Preview, err
    }
    if result.Run != nil {
        return *result.Run, err
    }
    return nil, err
}

func (c *invocation) syncInput() client.SyncInput {
    v := c.grammar.Sync
    return client.SyncInput{
        Target:     c.grammar.Target,
        DryRun:     v.DryRun,
        Checksum:   v.Checksum,
        AllowLarge: v.AllowLarge,
        Policy:     c.policy,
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
