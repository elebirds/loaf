package client

import (
    "context"
    "path/filepath"
    "strings"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/localpath"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
)

// PullInput retains literal paths and optional destination/checksum overrides.
type PullInput struct {
    ID       string
    Paths    []string
    Into     *string
    Checksum *bool
    Policy   CallPolicy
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

func (c *Projects) outputRun(id string) (task.RunRef, string, error) {
    if c.Puller == nil {
        return task.RunRef{}, "", fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    ref, root, err := c.State.LookupRun(id)
    if err == nil && !ref.Visible() {
        err = fault.New("RUN_NOT_FOUND", "run_not_found", nil)
    }
    return ref, root, err
}

// OutputPath names one verified file on the saved machine.
type OutputPath struct {
    RunID string `json:"run_id"`
    Path  string `json:"path"`
}

func (c *Projects) Path(ctx context.Context, id, name string, policy CallPolicy) (OutputPath, error) {
    ref, _, err := c.outputRun(id)
    if err != nil {
        return OutputPath{}, err
    }
    file, err := c.Puller.Path(ctx, ref, name, policy.Batch)
    return OutputPath{RunID: id, Path: file}, err
}

// Pull validates the saved binding and local destination before transferring.
func (c *Projects) Pull(ctx context.Context, in PullInput, emit ProgressFunc) (*sources.PullResult, error) {
    if err := validatePullDirectory(true, in.Into); err != nil {
        return nil, err
    }
    cwd, err := localpath.Canonical(c.CWD)
    if err != nil {
        return nil, err
    }
    policy := config.PullPolicy{BaseDir: config.ResultsDir, Checksum: value(in.Checksum)}
    ref, root, err := c.outputRun(in.ID)
    if err != nil {
        return nil, err
    }
    if in.Into == nil {
        if current, err := localpath.Canonical(root); err != nil || current != root {
            return nil, fault.Invalid("--into", "missing_argument", "pull_root_missing")
        }
    }
    parent, err := sources.DownloadParent(root, cwd, value(in.Into))
    if err != nil {
        return nil, err
    }
    if !localpath.Contains(root, cwd) && localpath.Contains(parent, cwd) {
        return nil, fault.New("UNSAFE_PATH", "pull_destination", nil)
    }
    selected := ref.Outputs
    if in.Paths != nil {
        selected = in.Paths
    }
    paths, err := sources.OutputPaths(selected)
    if err != nil {
        return nil, err
    }
    destination, err := sources.Destination(root, filepath.Join(parent, ref.ID))
    if err != nil {
        return nil, err
    }
    progress(emit, Progress{Stage: "pull", Target: ref.Target, RunID: ref.ID})
    pulled, err := c.Puller.Pull(ctx, ref, destination, paths, policy, in.Policy.Batch)
    return &pulled, err
}
