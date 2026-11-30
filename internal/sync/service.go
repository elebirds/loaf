package sync

import (
    "context"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/ssh"
)

// Checker observes only the capabilities needed before a real transfer.
type Checker interface {
    Check(context.Context, config.Target, string, bool) (ssh.Report, error)
}

// Sender transfers selected paths through the receiver's project lock.
type Sender interface {
    Sync(context.Context, config.Target, string, string, ssh.SyncInput, bool) (ssh.Transfer, error)
}

type uploadSender interface {
    Upload(context.Context, config.Target, string, string, ssh.UploadInput, bool) (ssh.Transfer, error)
}

// Service composes existing connections and packaging; it owns no CLI rendering.
type Service struct {
    Check  Checker
    Runner func(context.Context, config.Target, string, bool) (string, error)
    Send   Sender
}

// Result identifies the cache updated by a successfully acknowledged transfer.
type Result struct {
    RemoteDir    string `json:"remote_dir"`
    ChangedFiles int    `json:"changed_files"`
}

// Sync deploys the receiver only for a real sync, never for local selection.
func (s Service) Sync(ctx context.Context, target config.Target, projectID, remoteDir string, plan Plan, batch bool) (Result, error) {
    report, runner, err := s.prepare(ctx, target, remoteDir, batch)
    if err != nil {
        return Result{}, err
    }
    req := ssh.SyncInput{Root: report.RemoteDir, ProjectID: projectID, Mode: plan.Policy.Mode, Checksum: plan.Policy.Checksum}
    for _, file := range plan.Files {
        req.Paths = append(req.Paths, file.Path)
    }
    transferred, err := s.Send.Sync(ctx, target, runner, plan.Root, req, batch)
    if err != nil {
        return Result{}, err
    }
    return Result{RemoteDir: report.RemoteDir, ChangedFiles: transferred.ChangedFiles}, nil
}

// Upload writes only to the project's shared mount, not its cache or any run.
func (s Service) Upload(ctx context.Context, target config.Target, projectID, remoteDir, sharedDir string, plan UploadPlan, batch bool) (Result, error) {
    sender, ok := s.Send.(uploadSender)
    if !ok {
        return Result{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    report, runner, err := s.prepare(ctx, target, remoteDir, batch)
    if err != nil {
        return Result{}, err
    }
    req := ssh.UploadInput{Root: report.RemoteDir, ProjectID: projectID, SharedDir: sharedDir, Directory: plan.Directory, Checksum: plan.Checksum}
    transferred, err := sender.Upload(ctx, target, runner, plan.Path, req, batch)
    if err != nil {
        return Result{}, err
    }
    return Result{RemoteDir: report.RemoteDir, ChangedFiles: transferred.ChangedFiles}, nil
}

func (s Service) prepare(ctx context.Context, target config.Target, dir string, batch bool) (ssh.Report, string, error) {
    report, err := s.Check.Check(ctx, target, dir, batch)
    if err != nil {
        return report, "", err
    }
    if report.RunnerVerified && report.RunnerPath != "" {
        return report, report.RunnerPath, nil
    }
    runner, err := s.Runner(ctx, target, report.Arch, batch)
    return report, runner, err
}
