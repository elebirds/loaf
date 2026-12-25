package client

import (
    "context"
    "errors"
    "path"
    "path/filepath"
    "strings"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/wire"
)

// SyncInput selects a destination and transfer options; preview performs no remote work.
type SyncInput struct {
    Target     *string
    DryRun     bool
    Checksum   *bool
    AllowLarge *bool
    Policy     CallPolicy
}

// SyncResult describes local selection and, when performed, transfer observation.
type SyncResult struct {
    DryRun          bool                `json:"dry_run"`
    Root            string              `json:"root"`
    Target          string              `json:"target,omitempty"`
    ProjectID       string              `json:"project_id,omitempty"`
    RemoteDir       string              `json:"remote_dir,omitempty"`
    Policy          config.SyncPolicy   `json:"policy"`
    SelectionSource string              `json:"selection_source"`
    SelectedFiles   int                 `json:"selected_files"`
    SelectedBytes   int64               `json:"selected_bytes"`
    ChangedFiles    *int                `json:"changed_files,omitempty"`
    Files           []sources.File      `json:"files,omitempty"`
    Excluded        []sources.Exclusion `json:"excluded"`
}

func projectSyncError(err error) error {
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "PROJECT_MISMATCH" || fault.Stage(err) != "sync" {
        return err
    }
    copy := *failure
    copy.Cause = err
    copy.Hint = "sync_new_directory"
    return &copy
}

// Sync selects working files, resolves one target and performs one transfer.
func (c *Projects) Sync(ctx context.Context, in SyncInput, emit ProgressFunc) (result SyncResult, err error) {
    defer func() {
        if err != nil && ctx.Err() != nil {
            failure := fault.Wrap("SYNC_CANCELED", "sync_canceled", ctx.Err())
            if !in.DryRun {
                failure.Hint = "sync_retry"
            }
            err = failure
        }
    }()
    if err := ctx.Err(); err != nil {
        return result, err
    }
    root, file, err := config.Discover(ctx, c.CWD)
    if err != nil {
        return result, err
    }
    syncOverride := config.SyncSettings{Checksum: in.Checksum, AllowLarge: in.AllowLarge}
    policy, err := config.ResolveSync(config.SyncSettings{Exclude: c.Settings.Sync.Exclude}, file.Sync, syncOverride)
    if err != nil {
        return result, err
    }
    plan, err := c.sourcePlan(ctx, root, file, policy)
    if err != nil {
        return result, err
    }
    result = SyncResult{DryRun: in.DryRun, Root: plan.Root, Policy: plan.Policy, SelectionSource: plan.Source, SelectedFiles: len(plan.Files), SelectedBytes: plan.Bytes, Excluded: plan.Excluded}
    if in.DryRun {
        result.Files = plan.Files
        return result, nil
    }
    personal, err := c.State.Existing(plan.Root)
    if err != nil {
        return result, err
    }
    name, machine, err := config.Resolve(value(in.Target), personal, c.Settings)
    if err != nil {
        return result, err
    }
    if c.Syncer == nil {
        return result, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    personal, err = c.State.Select(ctx, plan.Root, "")
    if err != nil {
        return result, err
    }
    remote := path.Join(machine.RemoteBase, personal.ID)
    progress(emit, Progress{Stage: "sync", Target: name, Count: result.SelectedFiles})
    synced, err := c.Syncer.Sync(ctx, machine, personal.ID, remote, plan, in.Policy.Batch)
    if err != nil {
        return result, projectSyncError(err)
    }
    result.Target, result.ProjectID, result.RemoteDir = name, personal.ID, synced.RemoteDir
    result.ChangedFiles = &synced.ChangedFiles
    return result, nil
}

// UploadInput explicitly selects local data and one declared shared directory.
type UploadInput struct {
    LocalPath  string
    SharedDir  string
    Target     *string
    Checksum   *bool
    AllowLarge bool
    DryRun     bool
    Policy     CallPolicy
}

type UploadResult struct {
    DryRun        bool   `json:"dry_run"`
    LocalPath     string `json:"local_path"`
    SharedDir     string `json:"shared_dir"`
    Target        string `json:"target,omitempty"`
    ProjectID     string `json:"project_id,omitempty"`
    RemoteDir     string `json:"remote_dir,omitempty"`
    SelectedFiles int    `json:"selected_files"`
    SelectedBytes int64  `json:"selected_bytes"`
    Checksum      bool   `json:"checksum"`
    ChangedFiles  *int   `json:"changed_files,omitempty"`
}

// Upload merges a file or directory's contents into a declared project mount.
// A dry run only checks the local declaration and selection.
func (c *Projects) Upload(ctx context.Context, in UploadInput, emit ProgressFunc) (UploadResult, error) {
    root, file, err := config.Discover(ctx, c.CWD)
    if err != nil {
        return UploadResult{}, err
    }
    dir := strings.TrimSuffix(strings.TrimSpace(in.SharedDir), "/")
    if !wire.ValidSharedDir(dir) || strings.ContainsRune(dir, '\\') {
        return UploadResult{}, fault.Invalid("shared-dir", "invalid_value", "invalid_shared_dir")
    }
    declared := false
    for _, entry := range file.Shared {
        if dir == strings.TrimSuffix(strings.TrimSpace(entry), "/") {
            declared = true
            break
        }
    }
    if !declared {
        return UploadResult{}, fault.Invalid("shared-dir", "invalid_value", "upload_undeclared_shared_dir")
    }
    if in.LocalPath == "" {
        return UploadResult{}, fault.Invalid("local-path", "missing_argument", "upload_local_path")
    }
    local := in.LocalPath
    if !filepath.IsAbs(local) {
        local = filepath.Join(c.CWD, local)
    }
    overrides := config.SyncSettings{Checksum: in.Checksum}
    if in.AllowLarge {
        overrides.AllowLarge = &in.AllowLarge
    }
    policy, err := config.ResolveSync(config.SyncSettings{Exclude: c.Settings.Sync.Exclude}, file.Sync, overrides)
    if err != nil {
        return UploadResult{}, err
    }
    plan, err := sources.PlanUpload(ctx, local, policy)
    if err != nil {
        return UploadResult{}, err
    }
    result := UploadResult{
        DryRun: in.DryRun, LocalPath: plan.Path, SharedDir: dir,
        SelectedFiles: plan.Files, SelectedBytes: plan.Bytes, Checksum: plan.Checksum,
    }
    if in.DryRun {
        return result, nil
    }
    if c.Syncer == nil {
        return result, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    personal, err := c.State.Existing(root)
    if err != nil {
        return result, err
    }
    name, machine, err := config.Resolve(value(in.Target), personal, c.Settings)
    if err != nil {
        return result, err
    }
    personal, err = c.State.Select(ctx, root, "")
    if err != nil {
        return result, err
    }
    remote := path.Join(machine.RemoteBase, personal.ID)
    result.Target, result.ProjectID = name, personal.ID
    progress(emit, Progress{Stage: "upload", Target: name, Count: plan.Files})
    sent, err := c.Syncer.Upload(ctx, machine, personal.ID, remote, dir, plan, in.Policy.Batch)
    if err != nil {
        return result, err
    }
    result.RemoteDir = path.Join(sent.RemoteDir, "shared", dir)
    result.ChangedFiles = &sent.ChangedFiles
    return result, nil
}
