package sync

import (
    "context"
    "errors"
    "io"
    "io/fs"
    "os"
    "path"
    "path/filepath"
    "slices"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/filelock"
    "github.com/elebirds/loaf/internal/localpath"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

// OutputRemote is the read-only SSH seam needed to retrieve an existing run.
type OutputRemote interface {
    RunnerArch(context.Context, config.Target, bool) (string, error)
    Outputs(context.Context, config.Target, string, wire.Request, bool) (wire.OutputSelection, error)
}

// Downloader performs a native rsync pull into a validated local directory.
type Downloader interface {
    Pull(context.Context, config.Target, string, string, ssh.PullInput, bool) (ssh.Transfer, error)
}

// PullService reuses saved run locations, not today's target or output settings.
type PullService struct {
    Remote  OutputRemote
    Runner  func(context.Context, config.Target, string, bool) (string, error)
    Receive Downloader
}

// PullResult keeps partial selections visible without claiming failed transfers
// completed. ChangedFiles is present only when native rsync returned success.
type PullResult struct {
    RunID           string            `json:"run_id"`
    Target          string            `json:"target"`
    Destination     string            `json:"destination"`
    Paths           []string          `json:"paths"`
    DownloadedPaths []string          `json:"downloaded_paths"`
    MissingPaths    []string          `json:"missing_paths"`
    ChangedFiles    *int              `json:"changed_files,omitempty"`
    Policy          config.PullPolicy `json:"policy"`
}

// Complete also covers a successful retried transfer without a change count.
func (r PullResult) Complete() bool {
    return len(r.DownloadedPaths) > 0 && len(r.MissingPaths) == 0
}

// OutputPaths normalizes optional trailing slashes and validates work-relative
// subpaths. Metacharacters remain literal filename characters.
func OutputPaths(paths []string) ([]string, error) {
    result := []string{}
    for _, name := range paths {
        name = strings.TrimSuffix(name, "/")
        if !wire.ValidOutputPath(name) {
            return nil, fault.New("BAD_CONFIG", "pull_paths", nil)
        }
        if !slices.Contains(result, name) {
            result = append(result, name)
        }
    }
    if len(result) == 0 {
        return nil, fault.New("BAD_CONFIG", "pull_paths", nil)
    }
    return result, nil
}

func checkOutputRun(ref task.RunRef) error {
    if !wire.CompatibleVersion(wire.Version, ref.Version) {
        f := fault.New("VERSION_MISMATCH", "runner_version_mismatch", map[string]any{"Expected": wire.Version, "Actual": ref.Version})
        f.Hint = "runner_version_hint"
        return f
    }
    if ref.Cleanup != nil {
        code, message := "CLEAN_UNCONFIRMED", "clean_unconfirmed"
        if ref.Cleanup.CleanedAt != nil {
            code, message = "RUN_CLEANED", "clean_run_cleaned"
        }
        f := fault.New(code, message, nil)
        if ref.Cleanup.CleanedAt == nil {
            f.Hint = "clean_retry"
        }
        return f
    }
    return nil
}

func (s PullService) selectOutputs(ctx context.Context, ref task.RunRef, req wire.Request, batch bool) (runner string, selected wire.OutputSelection, err error) {
    preflight, cancel := context.WithTimeout(ctx, 30*time.Second)
    arch, err := s.Remote.RunnerArch(preflight, ref.Connection, batch)
    if err == nil {
        runner, err = s.Runner(preflight, ref.Connection, arch, batch)
    }
    cancel()
    if err != nil {
        return "", selected, err
    }
    req.FormatVersion, req.Version = wire.FormatVersion, ref.Version
    req.Root, req.ProjectID, req.RunID = ref.RemoteDir, ref.ProjectID, ref.ID
    selected, err = s.Remote.Outputs(ctx, ref.Connection, runner, req, batch)
    if err != nil {
        return "", selected, err
    }
    if !validOutputSelection(req.Outputs, selected) {
        return "", selected, fault.New("BAD_RESPONSE", "pull_format", nil)
    }
    return runner, selected, nil
}

// Path checks a single file on the original machine without starting rsync.
func (s PullService) Path(ctx context.Context, ref task.RunRef, name string, batch bool) (string, error) {
    if err := checkOutputRun(ref); err != nil {
        return "", err
    }
    if !wire.ValidOutputPath(name) {
        return "", fault.Invalid("relative-path", "invalid_value", "pull_paths")
    }
    work := ref.WorkDir()
    if work == "" {
        return "", fault.New("BAD_CONFIG", "run_state", nil)
    }
    req := wire.Request{Action: "path", Outputs: []string{name}, QueueTargetID: ref.QueueTargetID}
    _, selected, err := s.selectOutputs(ctx, ref, req, batch)
    if err != nil {
        return "", err
    }
    if len(selected.Missing) != 0 {
        return "", fault.New("OUTPUT_MISSING", "path_missing", map[string]any{"Path": name})
    }
    return path.Join(work, name), nil
}

// Pull downloads available selected outputs and reports missing selections as a
// partial failure. It never waits for training or mutates its records/locator.
func (s PullService) Pull(ctx context.Context, ref task.RunRef, destination string, paths []string, policy config.PullPolicy, batch bool) (result PullResult, err error) {
    result = PullResult{RunID: ref.ID, Target: ref.Target, Destination: destination, Paths: []string{}, DownloadedPaths: []string{}, MissingPaths: []string{}, Policy: policy}
    if err := checkOutputRun(ref); err != nil {
        return result, err
    }
    defer func() {
        if err != nil && ctx.Err() != nil {
            f := fault.Wrap("PULL_CANCELED", "pull_canceled", ctx.Err())
            f.Hint = "pull_retry"
            err = f
        }
    }()
    result.Paths, err = OutputPaths(paths)
    if err != nil {
        return result, err
    }
    if localpath.Supported(destination) != nil || !validDestinationPaths(result.Paths) {
        return result, fault.New("UNSAFE_PATH", "pull_destination", nil)
    }
    filesystem := destinationFilesystem(destination)
    req := wire.Request{Action: "outputs", Outputs: result.Paths, DestinationFS: filesystem}
    runner, selected, err := s.selectOutputs(ctx, ref, req, batch)
    if err != nil {
        return result, err
    }
    result.MissingPaths = append(result.MissingPaths, selected.Missing...)
    if len(selected.Available) > 0 {
        lock, err := openDestination(destination, selected.Available)
        if err != nil {
            return result, err
        }
        defer lock.Close()
        if err := validateDestinationNamespace(destination, selected, filesystem); err != nil {
            return result, err
        }
        // No persistent download state or per-run remote execution lock is used.
        transferred, err := s.Receive.Pull(ctx, ref.Connection, runner, destination, ssh.PullInput{Root: ref.RemoteDir, ProjectID: ref.ProjectID, RunID: ref.ID, Paths: selected.Available, Checksum: policy.Checksum, DestinationFS: filesystem}, batch)
        if err != nil {
            return result, err
        }
        result.DownloadedPaths = append(result.DownloadedPaths, selected.Available...)
        if !transferred.Retried {
            result.ChangedFiles = &transferred.ChangedFiles
        }
    }
    if len(selected.Missing) > 0 {
        f := fault.New("OUTPUT_MISSING", "pull_missing", nil)
        f.Hint = "pull_missing_hint"
        return result, f
    }
    return result, nil
}

func validOutputSelection(paths []string, selected wire.OutputSelection) bool {
    seen := map[string]bool{}
    for _, group := range [][]string{selected.Available, selected.Missing} {
        for _, name := range group {
            if !slices.Contains(paths, name) || seen[name] {
                return false
            }
            seen[name] = true
        }
    }
    return len(seen) == len(paths)
}

// DownloadParent resolves a command override from cwd or a configured base from the project.
func DownloadParent(project, cwd, into string) (string, error) {
    if into == "" {
        base := filepath.Join(project, config.ResultsDir)
        return Destination(project, base)
    }
    if !filepath.IsAbs(into) {
        into = filepath.Join(cwd, into)
    }
    return Destination(project, into)
}

// Destination canonicalizes outer parents without following a link at the destination itself.
func Destination(project, destination string) (string, error) {
    if strings.ContainsAny(destination, "\x00\r\n") {
        return "", fault.New("BAD_CONFIG", "pull_destination", nil)
    }
    destination = filepath.Clean(destination)
    if err := localpath.Supported(destination); err != nil {
        return "", fault.Wrap("UNSAFE_PATH", "pull_destination", err)
    }
    info, err := os.Lstat(destination)
    if err == nil && !info.IsDir() || err != nil && !errors.Is(err, fs.ErrNotExist) {
        return "", fault.New("UNSAFE_PATH", "pull_destination", nil)
    }
    // Resolve the nearest existing parent without creating the destination.
    parent := filepath.Dir(destination)
    suffix := filepath.Base(destination)
    for {
        real, err := localpath.Canonical(parent)
        if err == nil {
            destination = filepath.Join(real, suffix)
            break
        }
        if !errors.Is(err, fs.ErrNotExist) || parent == filepath.Dir(parent) {
            return "", fault.Wrap("UNSAFE_PATH", "pull_destination", err)
        }
        suffix = filepath.Join(filepath.Base(parent), suffix)
        parent = filepath.Dir(parent)
    }
    home, _ := os.UserHomeDir()
    if actual, err := filepath.EvalSymlinks(home); err == nil {
        home = actual
    }
    if destination == home {
        return "", fault.New("UNSAFE_PATH", "pull_destination", nil)
    }
    if localpath.Contains(destination, project) {
        return "", fault.New("UNSAFE_PATH", "pull_destination", nil)
    }
    return destination, nil
}

func openDestination(destination string, paths []string) (io.Closer, error) {
    if localpath.Supported(destination) != nil || !validDestinationPaths(paths) {
        return nil, fault.New("UNSAFE_PATH", "pull_destination", nil)
    }
    failure := func(err error) (io.Closer, error) {
        f := fault.Wrap("PULL_FAILED", "pull_write", err)
        f.Hint = "pull_retry"
        f.Params = map[string]any{"Detail": err.Error()}
        return nil, f
    }
    if err := os.MkdirAll(destination, 0700); err != nil {
        return failure(err)
    }
    real, err := filepath.EvalSymlinks(destination)
    if err != nil || real != destination {
        return nil, fault.New("UNSAFE_PATH", "pull_destination", nil)
    }
    lock, err := lockDestination(destination)
    if err != nil {
        if errors.Is(err, filelock.ErrBusy) {
            return nil, fault.New("PULL_BUSY", "pull_busy", nil)
        }
        return failure(err)
    }
    if err := checkDestination(destination, paths); err != nil {
        lock.Close()
        return nil, err
    }
    return lock, nil
}

func checkDestination(destination string, paths []string) error {
    for _, name := range paths {
        for parent := filepath.Dir(filepath.FromSlash(name)); parent != "."; parent = filepath.Dir(parent) {
            info, err := os.Lstat(filepath.Join(destination, parent))
            if err == nil && !info.IsDir() {
                return fault.New("UNSAFE_PATH", "pull_destination", nil)
            }
            if err != nil && !errors.Is(err, fs.ErrNotExist) {
                return fault.Wrap("PULL_FAILED", "pull_write", err)
            }
        }
        err := filepath.WalkDir(filepath.Join(destination, filepath.FromSlash(name)), func(name string, entry fs.DirEntry, err error) error {
            if errors.Is(err, fs.ErrNotExist) {
                return nil
            }
            if err != nil {
                return fault.Wrap("PULL_FAILED", "pull_write", err)
            }
            if entry.Type()&os.ModeSymlink != 0 {
                resolved, err := filepath.EvalSymlinks(name)
                rel, relErr := filepath.Rel(destination, resolved)
                if err != nil || relErr != nil || !filepath.IsLocal(rel) || rel == "." {
                    return fault.New("UNSAFE_PATH", "pull_destination", nil)
                }
            } else if !entry.IsDir() && !entry.Type().IsRegular() {
                return fault.New("UNSAFE_PATH", "pull_destination", nil)
            }
            return nil
        })
        if err != nil {
            return err
        }
    }
    return nil
}
