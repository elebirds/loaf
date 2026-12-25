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

type pullProject struct {
    root   string
    policy config.PullPolicy
}

type pullProjects map[string]pullProject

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

// savedAttempts resolves full IDs independently of the caller's directory.
// Read download preferences once per owner, before waiting or transferring.
func (c *Projects) savedAttempts(ids []string, pull bool, checksum *bool) ([]task.RunRef, pullProjects, error) {
    projects := pullProjects{}
    refs, err := execution.SelectAttempts(ids, func(id string) (task.RunRef, error) {
        ref, root, err := c.State.LookupRun(id)
        if err != nil || !pull {
            return ref, err
        }
        if _, ok := projects[ref.ProjectID]; !ok {
            file, _, err := config.ReadProject(root)
            if err != nil {
                return ref, err
            }
            policy, err := config.ResolvePull(c.Settings.Pull, file.Pull, config.PullSettings{Checksum: checksum})
            if err != nil {
                return ref, err
            }
            projects[ref.ProjectID] = pullProject{root, policy}
        }
        return ref, nil
    })
    return refs, projects, err
}

func (c *Projects) projectDownloads(project config.Project, file config.ProjectFile, checksum *bool) (pullProjects, error) {
    policy, err := config.ResolvePull(c.Settings.Pull, file.Pull, config.PullSettings{Checksum: checksum})
    return pullProjects{project.ID: {project.Root, policy}}, err
}

// Recheck cleanup against each frozen binding before downloading. The local
// preferences stay fixed even when a project changes during the wait.
func (c *Projects) pullCompleted(ctx context.Context, projects pullProjects, in PullInput, emit ProgressFunc, runs ...*execution.View) error {
    refs := make([]task.RunRef, len(runs))
    for i, run := range runs {
        ref, err := c.Runs.Select(run.Ref.ProjectID, run.ID)
        if err != nil {
            return err
        }
        refs[i] = ref
    }
    if len(runs) > 1 && in.Policy.Batch {
        in.Concurrency = new(min(4, len(runs)))
    }
    plan, err := c.planDownloads(projects, refs, in)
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
    if in.Concurrency != nil {
        n := *in.Concurrency
        if len(in.IDs) < 2 || n < 1 || n > 4 || (n > 1 && !in.Policy.Batch) {
            return pullPlan{}, fault.Invalid("--concurrency", "conflicting_arguments", "pull_batch_flags")
        }
    }
    if c.Runs == nil {
        return pullPlan{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    if len(in.IDs) > 0 && in.Into != nil {
        refs, projects, err := c.savedAttempts(in.IDs, true, in.Checksum)
        if err != nil {
            return pullPlan{}, err
        }
        return c.planDownloads(projects, refs, in)
    }
    project, file, err := c.boundProject(ctx)
    if err != nil {
        return pullPlan{}, err
    }
    projects, err := c.projectDownloads(project, file, in.Checksum)
    if err != nil {
        return pullPlan{}, err
    }
    var refs []task.RunRef
    if len(in.IDs) == 0 {
        var latest task.RunRef
        latest, err = c.Runs.Select(project.ID, "")
        refs = []task.RunRef{latest}
    } else {
        refs, err = c.Runs.Freeze(project.ID, in.IDs, nil)
    }
    if err != nil {
        return pullPlan{}, err
    }
    return c.planDownloads(projects, refs, in)
}

// planDownloads validates every selection and destination before writing files.
func (c *Projects) planDownloads(projects pullProjects, refs []task.RunRef, in PullInput) (pullPlan, error) {
    concurrency := 1
    if in.Concurrency != nil {
        concurrency = *in.Concurrency
    }
    if c.Puller == nil {
        return pullPlan{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    cwd, err := localpath.Canonical(c.CWD)
    if err != nil {
        return pullPlan{}, err
    }
    parents := make(map[string]string, len(projects))
    plan := pullPlan{concurrency: concurrency, selections: make([]pullSelection, 0, len(refs))}
    for _, ref := range refs {
        project, ok := projects[ref.ProjectID]
        if !ok {
            return pullPlan{}, fault.New("BAD_CONFIG", "run_state", nil)
        }
        parent, ok := parents[ref.ProjectID]
        if !ok {
            parent, err = sources.DownloadParent(project.root, cwd, value(in.Into), project.policy)
            if err != nil {
                return pullPlan{}, err
            }
            // DownloadParent already protects the submitting root. Protect
            // the receiving directory as well when called from outside it.
            if !localpath.Contains(project.root, cwd) && localpath.Contains(parent, cwd) {
                return pullPlan{}, fault.New("UNSAFE_PATH", "pull_destination", nil)
            }
            parents[ref.ProjectID] = parent
        }
        selected := ref.Outputs
        if in.Paths != nil {
            selected = in.Paths
        }
        paths, err := sources.OutputPaths(selected)
        if err != nil {
            return pullPlan{}, err
        }
        destination, err := sources.Destination(project.root, filepath.Join(parent, ref.ID))
        if err != nil {
            return pullPlan{}, err
        }
        plan.selections = append(plan.selections, pullSelection{ref: ref, policy: project.policy, destination: destination, paths: paths})
    }
    return plan, nil
}
