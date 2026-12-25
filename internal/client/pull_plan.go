package client

import (
    "context"
    "path/filepath"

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
    batch       *PullBatch
    concurrency int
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
    } else if result.Batch.Completed+result.Batch.Failed > 0 {
        // Batch rows retain selection order even when transfers finish out of order.
        for i := range result.Batch.Runs {
            row := &result.Batch.Runs[i]
            if f, ok := row.Error.(*fault.Error); ok && f.Code == "NOT_EXAMINED" {
                continue
            }
            runs[i].Pull = &row.Result
        }
        if len(runs) == 1 {
            return result.Batch.Runs[0].Error
        }
    }
    return err
}

func (c *Projects) planPull(ctx context.Context, in PullInput) (pullPlan, error) {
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
    multi, concurrency := len(in.IDs) > 1 || in.Into != nil, 1
    if in.Concurrency != nil {
        concurrency = *in.Concurrency
    }
    if (multi && (len(in.IDs) == 0 || in.To != nil)) || (in.Into != nil && *in.Into == "") ||
        (!multi && in.Concurrency != nil) || concurrency < 1 || concurrency > 4 || (concurrency > 1 && !in.Policy.Batch) {
        return pullPlan{}, fault.Invalid("--into/--to/--concurrency", "conflicting_arguments", "pull_batch_flags")
    }
    if c.Runs == nil || c.Puller == nil {
        return pullPlan{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    if in.To != nil && *in.To == "" {
        return pullPlan{}, fault.New("BAD_CONFIG", "pull_destination", nil)
    }
    var err error
    var refs []task.RunRef
    if multi {
        refs, err = c.Runs.SelectAttempts(project.ID, in.IDs)
    } else {
        id := ""
        if len(in.IDs) > 0 {
            id = in.IDs[0]
        }
        var ref task.RunRef
        ref, err = c.Runs.Select(project.ID, id)
        refs = []task.RunRef{ref}
    }
    if err != nil {
        return pullPlan{}, err
    }
    result := pullPlan{policy: policy, concurrency: concurrency, selections: make([]pullSelection, 0, len(refs))}
    var parent string
    if multi {
        result.batch = &PullBatch{}
        parent, err = sources.Destination(project.Root, c.CWD, value(in.Into), "", policy)
        if err != nil {
            return result, err
        }
        result.batch.Runs = make([]PullRow, len(refs))
        result.batch.Selected = len(refs)
    }
    for i, ref := range refs {
        selected := ref.Outputs
        if in.Paths != nil {
            selected = in.Paths
        }
        paths, err := sources.OutputPaths(selected)
        if err != nil {
            return result, err
        }
        to := value(in.To)
        if parent != "" {
            to = filepath.Join(parent, ref.ID)
        }
        destination, err := sources.Destination(project.Root, c.CWD, to, ref.ID, policy)
        if err != nil {
            return result, err
        }
        result.selections = append(result.selections, pullSelection{ref: ref, destination: destination, paths: paths})
        if multi {
            result.batch.Runs[i].Result = sources.PullResult{RunID: ref.ID, Target: ref.Target, Destination: destination, Policy: policy, Paths: paths, DownloadedPaths: []string{}, MissingPaths: []string{}}
        }
    }
    return result, nil
}
