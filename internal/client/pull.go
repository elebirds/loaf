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

// Check for cleanup again at download time.
func (c *Projects) pullWaitOutputs(ctx context.Context, in PullInput, emit ProgressFunc, run *execution.View) error {
    if run.Status != "succeeded" || run.QueryError != "" {
        return nil
    }
    in.ID = run.ID
    result, err := c.Pull(ctx, in, emit)
    run.Pull = result
    return err
}

// Pull validates the saved binding and local destination before transferring.
func (c *Projects) Pull(ctx context.Context, in PullInput, emit ProgressFunc) (*sources.PullResult, error) {
    if err := validatePullDirectory(true, in.Into); err != nil {
        return nil, err
    }
    if c.Puller == nil {
        return nil, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    cwd, err := localpath.Canonical(c.CWD)
    if err != nil {
        return nil, err
    }
    policy := config.PullPolicy{BaseDir: config.ResultsDir, Checksum: value(in.Checksum)}
    ref, root, err := c.State.LookupRun(in.ID)
    if err != nil {
        return nil, err
    }
    if !ref.Visible() {
        return nil, fault.New("RUN_NOT_FOUND", "run_not_found", nil)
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
