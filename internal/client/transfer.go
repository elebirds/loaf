package client

import (
    "context"
    "errors"
    "path"
    "path/filepath"
    "strings"
    "sync"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/wire"
)

// SyncInput contains source-policy overrides; preview performs no remote work.
type SyncInput struct {
    Target           *string
    DryRun           bool
    Mode             *string
    RespectGitignore *bool
    Exclude          []string
    Checksum         *bool
    AllowLarge       *bool
    Policy           CallPolicy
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

// Only suggest removing remote_dir if the submitting project actually set it.
func projectSyncError(err error, remoteDir string) error {
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "PROJECT_MISMATCH" || fault.Stage(err) != "sync" {
        return err
    }
    copy := *failure
    copy.Cause = err
    copy.Hint = "sync_new_directory"
    if remoteDir != "" {
        copy.Hint = "sync_remove_remote_dir"
    }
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
    syncOverride := config.SyncSettings{Mode: value(in.Mode), RespectGitignore: in.RespectGitignore, Exclude: in.Exclude, Checksum: in.Checksum, AllowLarge: in.AllowLarge}
    policy, err := config.ResolveSync(c.Settings.Sync, file.Sync, syncOverride)
    if err != nil {
        return result, err
    }
    pull, err := config.ResolvePull(c.Settings.Pull, file.Pull)
    if err != nil {
        return result, err
    }
    plan, err := c.sourcePlan(ctx, root, file, policy, pull)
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
    name, machine, err := config.Resolve(value(in.Target), personal, file, c.Settings)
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
    remote := file.RemoteDir
    if remote == "" {
        remote = path.Join(machine.RemoteBase, personal.ID)
    }
    progress(emit, Progress{Stage: "sync", Target: name, Count: result.SelectedFiles})
    synced, err := c.Syncer.Sync(ctx, machine, personal.ID, remote, plan, in.Policy.Batch)
    if err != nil {
        return result, projectSyncError(err, file.RemoteDir)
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
    policy, err := config.ResolveSync(c.Settings.Sync, file.Sync, overrides)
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
    name, machine, err := config.Resolve(value(in.Target), personal, file, c.Settings)
    if err != nil {
        return result, err
    }
    personal, err = c.State.Select(ctx, root, "")
    if err != nil {
        return result, err
    }
    remote := file.RemoteDir
    if remote == "" {
        remote = path.Join(machine.RemoteBase, personal.ID)
    }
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

// PullInput retains literal paths and optional destination/checksum overrides.
type PullInput struct {
    IDs         []string
    Paths       []string
    Into        *string
    Checksum    *bool
    Concurrency *int
    Policy      CallPolicy
}

// PullRow retains an operation error without localizing it in a worker.
type PullRow struct {
    Result sources.PullResult
    Error  error
}

// PullBatch reports complete partial coverage of a frozen input set.
type PullBatch struct {
    Runs                                    []PullRow
    Selected, Completed, Failed, Unexamined int
}

// PullResult reports one download directly or a batch in selection order.
type PullResult struct {
    Single *sources.PullResult
    Batch  *PullBatch
}

// Pull validates all selections before transfer and never mirrors local deletion.
func (c *Projects) Pull(ctx context.Context, in PullInput, emit ProgressFunc) (PullResult, error) {
    plan, err := c.planPull(ctx, in)
    if err != nil {
        return PullResult{}, err
    }
    return c.executePull(ctx, plan, in.Policy.Batch, emit)
}

func (c *Projects) executePull(ctx context.Context, plan pullPlan, batch bool, emit ProgressFunc) (PullResult, error) {
    if len(plan.selections) > 1 {
        result, err := c.batchPull(ctx, plan, batch, emit)
        return PullResult{Batch: result}, err
    }
    selected := plan.selections[0]
    progress(emit, Progress{Stage: "pull", Target: selected.ref.Target, RunID: selected.ref.ID})
    pulled, err := c.Puller.Pull(ctx, selected.ref, selected.destination, selected.paths, selected.policy, batch)
    return PullResult{Single: &pulled}, err
}

func (c *Projects) batchPull(ctx context.Context, plan pullPlan, batch bool, emit ProgressFunc) (*PullBatch, error) {
    result := &PullBatch{Selected: len(plan.selections), Runs: make([]PullRow, len(plan.selections))}
    examined := make([]bool, len(plan.selections))
    jobs := make(chan int)
    var workers sync.WaitGroup
    var progressMu sync.Mutex
    for range min(plan.concurrency, len(plan.selections)) {
        workers.Go(func() {
            for i := range jobs {
                if ctx.Err() != nil {
                    continue
                }
                item := plan.selections[i]
                progressMu.Lock()
                progress(emit, Progress{Stage: "pull", Target: item.ref.Target, RunID: item.ref.ID})
                progressMu.Unlock()
                pulled, err := c.Puller.Pull(ctx, item.ref, item.destination, item.paths, item.policy, batch)
                examined[i] = true
                result.Runs[i] = PullRow{Result: pulled, Error: err}
            }
        })
    }
    for i := range plan.selections {
        jobs <- i
    }
    close(jobs)
    workers.Wait()
    for i, row := range result.Runs {
        if !examined[i] {
            result.Unexamined++
            item := plan.selections[i]
            result.Runs[i].Result = sources.PullResult{
                RunID: item.ref.ID, Target: item.ref.Target, Destination: item.destination,
                Policy: item.policy, Paths: item.paths, DownloadedPaths: []string{}, MissingPaths: []string{},
            }
            result.Runs[i].Error = fault.New("NOT_EXAMINED", "pull_not_examined", nil)
        } else if row.Error != nil {
            result.Failed++
        } else {
            result.Completed++
        }
    }
    if result.Failed > 0 || result.Unexamined > 0 {
        return result, fault.New("PULL_PARTIAL", "pull_batch_partial", nil)
    }
    return result, nil
}
