package client

import (
    "context"
    "path/filepath"
    "strings"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
)

type pullSelection struct {
    ref         task.RunRef
    destination string
    paths       []string
}

type pullPlan struct {
    policy      config.PullPolicy
    selections  []pullSelection
    concurrency int
}

func validatePullDirectory(pull bool, into *string) error {
    if into == nil {
        return nil
    }
    if !pull {
        return fault.Invalid("--into", "conflicting_arguments", "auto_pull_into")
    }
    if *into == "" || strings.ContainsAny(*into, "\x00\r\n") {
        return fault.Invalid("--into", "invalid_value", "pull_into_invalid")
    }
    return nil
}

// pullCompleted keeps the caller's project and preferences. Recheck saved
// locators (including cleanup) and filesystem boundaries just before transfer.
func (c *Projects) pullCompleted(ctx context.Context, project config.Project, policy config.PullPolicy, in PullInput, emit ProgressFunc, runs ...*execution.View) error {
    for _, run := range runs {
        in.IDs = append(in.IDs, run.ID)
    }
    if len(runs) > 1 && in.Policy.Batch {
        in.Concurrency = new(min(4, len(runs)))
    }
    plan, err := c.planDownloads(project, policy, in)
    if err != nil {
        return err
    }
    result, err := c.executePull(ctx, plan, in.Policy.Batch, emit)
    if result.Single != nil {
        runs[0].Pull = result.Single
        return err
    }
    // Batch rows retain selection order even when transfers finish out of order.
    for i := range result.Batch.Runs {
        row := &result.Batch.Runs[i]
        if f, ok := row.Error.(*fault.Error); ok && f.Code == "NOT_EXAMINED" {
            continue
        }
        runs[i].Pull = &row.Result
    }
    return err
}

func (c *Projects) planPull(ctx context.Context, in PullInput) (pullPlan, error) {
    if err := validatePullDirectory(true, in.Into); err != nil {
        return pullPlan{}, err
    }
    project, file, err := c.boundProject(ctx)
    if err != nil {
        return pullPlan{}, err
    }
    policy, err := config.ResolvePull(c.Settings.Pull, file.Pull, config.PullSettings{Checksum: in.Checksum})
    if err != nil {
        return pullPlan{}, err
    }
    return c.planDownloads(project, policy, in)
}

// planDownloads validates every selection and destination before writing files.
func (c *Projects) planDownloads(project config.Project, policy config.PullPolicy, in PullInput) (pullPlan, error) {
    concurrency := 1
    if in.Concurrency != nil {
        concurrency = *in.Concurrency
        if len(in.IDs) < 2 || concurrency < 1 || concurrency > 4 || (concurrency > 1 && !in.Policy.Batch) {
            return pullPlan{}, fault.Invalid("--concurrency", "conflicting_arguments", "pull_batch_flags")
        }
    }
    if c.Runs == nil || c.Puller == nil {
        return pullPlan{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    var refs []task.RunRef
    var err error
    if len(in.IDs) == 0 {
        var latest task.RunRef
        latest, err = c.Runs.Select(project.ID, "")
        refs = []task.RunRef{latest}
    } else {
        refs, err = c.Runs.SelectAttempts(project.ID, in.IDs)
    }
    if err != nil {
        return pullPlan{}, err
    }
    parent, err := sources.DownloadParent(project.Root, c.CWD, value(in.Into), policy)
    if err != nil {
        return pullPlan{}, err
    }
    plan := pullPlan{policy: policy, concurrency: concurrency, selections: make([]pullSelection, 0, len(refs))}
    for _, ref := range refs {
        selected := ref.Outputs
        if in.Paths != nil {
            selected = in.Paths
        }
        paths, err := sources.OutputPaths(selected)
        if err != nil {
            return pullPlan{}, err
        }
        destination, err := sources.Destination(project.Root, filepath.Join(parent, ref.ID))
        if err != nil {
            return pullPlan{}, err
        }
        plan.selections = append(plan.selections, pullSelection{ref: ref, destination: destination, paths: paths})
    }
    return plan, nil
}
