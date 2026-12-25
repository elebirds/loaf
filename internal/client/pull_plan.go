package client

import (
    "context"
    "path/filepath"
    "strings"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/localpath"
    execution "github.com/elebirds/loaf/internal/run"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
)

type pullSelection struct {
    ref         task.RunRef
    policy      config.PullPolicy
    destination string
    paths       []string
}

type pullPlan struct {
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

func (c *Projects) savedAttempts(ids []string) ([]task.RunRef, error) {
    return execution.SelectAttempts(ids, func(id string) (task.RunRef, error) {
        ref, _, err := c.State.LookupRun(id)
        return ref, err
    })
}

// Check for cleanup again at download time.
func (c *Projects) pullWaitOutputs(ctx context.Context, in PullInput, emit ProgressFunc, run *execution.View) error {
    if run.Status != "succeeded" || run.QueryError != "" {
        return nil
    }
    in.IDs = []string{run.ID}
    result, err := c.Pull(ctx, in, emit)
    run.Pull = result.Single
    return err
}

// Validate the complete set before any transfer starts.
func (c *Projects) planPull(in PullInput) (pullPlan, error) {
    if err := validatePullDirectory(true, in.Into); err != nil {
        return pullPlan{}, err
    }
    if c.Puller == nil {
        return pullPlan{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    cwd, err := localpath.Canonical(c.CWD)
    if err != nil {
        return pullPlan{}, err
    }
    policy := config.PullPolicy{BaseDir: config.ResultsDir, Checksum: value(in.Checksum)}
    roots := make(map[string]string)
    refs, err := execution.SelectAttempts(in.IDs, func(id string) (task.RunRef, error) {
        ref, root, err := c.State.LookupRun(id)
        roots[ref.ProjectID] = root
        return ref, err
    })
    if err != nil {
        return pullPlan{}, err
    }
    plan := pullPlan{concurrency: 1}
    if in.Policy.Batch {
        plan.concurrency = min(4, len(refs))
    }
    for _, ref := range refs {
        root := roots[ref.ProjectID]
        if in.Into == nil {
            if current, err := localpath.Canonical(root); err != nil || current != root {
                return pullPlan{}, fault.Invalid("--into", "missing_argument", "pull_root_missing")
            }
        }
        parent, err := sources.DownloadParent(root, cwd, value(in.Into))
        if err != nil {
            return pullPlan{}, err
        }
        if !localpath.Contains(root, cwd) && localpath.Contains(parent, cwd) {
            return pullPlan{}, fault.New("UNSAFE_PATH", "pull_destination", nil)
        }
        selected := ref.Outputs
        if in.Paths != nil {
            selected = in.Paths
        }
        paths, err := sources.OutputPaths(selected)
        if err != nil {
            return pullPlan{}, err
        }
        destination, err := sources.Destination(root, filepath.Join(parent, ref.ID))
        if err != nil {
            return pullPlan{}, err
        }
        plan.selections = append(plan.selections, pullSelection{ref: ref, policy: policy, destination: destination, paths: paths})
    }
    return plan, nil
}
