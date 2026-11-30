package client

import (
    "context"
    "path/filepath"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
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

// pullRunOutputs shares Pull's destination validation and --into resolution
// without changing the single-run result or error embedded in run and wait.
func (c *Projects) pullRunOutputs(ctx context.Context, id string, into *string, policy CallPolicy, emit ProgressFunc) (*sources.PullResult, error) {
    result, err := c.Pull(ctx, PullInput{IDs: []string{id}, Into: into, Policy: policy}, emit)
    if result.Batch != nil && result.Batch.Completed+result.Batch.Failed == 1 {
        row := result.Batch.Runs[0]
        return &row.Result, row.Error
    }
    return result.Single, err
}

// planPull resolves every saved locator, path and destination before transfer.
func (c *Projects) planPull(ctx context.Context, in PullInput) (pullPlan, error) {
    multi, concurrency := len(in.IDs) > 1 || in.Into != nil, 1
    if in.Concurrency != nil {
        concurrency = *in.Concurrency
    }
    if (multi && (value(in.Into) == "" || len(in.IDs) == 0 || in.To != nil)) || (!multi && in.Concurrency != nil) || concurrency < 1 || concurrency > 4 || (concurrency > 1 && !in.Policy.Batch) {
        return pullPlan{}, fault.Invalid("--into/--to/--concurrency", "conflicting_arguments", "pull_batch_flags")
    }
    if c.Runs == nil || c.Puller == nil {
        return pullPlan{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    project, file, err := c.boundProject(ctx)
    if err != nil {
        return pullPlan{}, err
    }
    policy, err := config.ResolvePull(c.Settings.Pull, file.Pull, config.PullSettings{Checksum: in.Checksum})
    if err != nil {
        return pullPlan{}, err
    }
    var parent string
    if !multi && in.To == nil {
        parent, err = config.PullBase(project.Root, policy)
        if err != nil {
            return pullPlan{}, err
        }
    }
    if in.To != nil && *in.To == "" {
        return pullPlan{}, fault.New("BAD_CONFIG", "pull_destination", nil)
    }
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
    if multi {
        result.batch = &PullBatch{}
        parent, err = sources.Destination(project.Root, c.CWD, *in.Into, "", policy)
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
