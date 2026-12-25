package config

import (
    "context"
    "errors"
    "os"
    "os/exec"
    "path/filepath"
    "strings"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/localpath"
)

// ProjectFile is the optional shared project configuration.
type ProjectFile struct {
    Target    string                   `toml:"target"`
    RemoteDir string                   `toml:"remote_dir"`
    Run       RunSettings              `toml:"run"`
    Status    StatusSettings           `toml:"status,omitempty"`
    Logs      LogSettings              `toml:"logs"`
    Stop      StopSettings             `toml:"stop"`
    Pull      PullSettings             `toml:"pull"`
    Exec      ExecSettings             `toml:"exec"`
    Notify    ProjectNotifySettings    `toml:"notify,omitempty"`
    Sync      SyncSettings             `toml:"sync"`
    Shared    []string                 `toml:"shared_dirs,omitempty"`
    Resources map[string]cloud.Profile `toml:"resources,omitempty"`
    Outputs   struct {
        Paths []string `toml:"paths"`
    }   `toml:"outputs"`
}

// ReadProject reads only the specified root. A saved run may outlive its
// checkout. Callers resolve just the preferences needed by their command.
func ReadProject(root string) (ProjectFile, bool, error) {
    var c ProjectFile
    path := filepath.Join(root, "loaf.toml")
    data, err := os.ReadFile(path)
    if errors.Is(err, os.ErrNotExist) {
        return c, false, nil
    }
    if err == nil {
        err = decodeTOML(data, &c)
    }
    if err != nil {
        return c, false, configFailure(path, "project_config", err)
    }
    return c, true, nil
}

// Discover chooses the nearest project TOML, Git worktree root, or current directory.
func Discover(ctx context.Context, cwd string) (projectRoot string, c ProjectFile, err error) {
    file := ""
    defer func() {
        if file != "" {
            err = locateConfig(file, err)
        }
    }()
    root, err := localpath.Canonical(cwd)
    if err != nil {
        return "", c, err
    }
    root, err = filepath.Abs(root)
    if err != nil {
        return "", c, err
    }
    for dir := root; ; dir = filepath.Dir(dir) {
        var found bool
        c, found, err = ReadProject(dir)
        if err != nil {
            return "", c, err
        }
        if found {
            file = filepath.Join(dir, "loaf.toml")
            if c.RemoteDir != "" && !ValidRemotePath(c.RemoteDir) {
                return "", c, fault.New("BAD_CONFIG", "invalid_remote", nil)
            }
            if _, err := ResolveSync(c.Sync); err != nil {
                return "", c, err
            }
            if _, err := ResolveWait(c.Run.Wait); err != nil {
                return "", c, err
            }
            if _, err := ResolveMaxRuntime(c.Run.MaxRuntime); err != nil {
                return "", c, err
            }
            if _, err := ResolveStatusLimit(c.Status); err != nil {
                return "", c, err
            }
            if _, err := ResolveTail(c.Logs); err != nil {
                return "", c, err
            }
            if _, err := ResolveStopGrace(c.Stop); err != nil {
                return "", c, err
            }
            if _, err := ResolvePull(c.Pull); err != nil {
                return "", c, err
            }
            if _, err := ResolveExecCWD(c.Exec); err != nil {
                return "", c, err
            }
            if err := ValidateNotify(NotifySettings{Webhook: c.Notify.Webhook, AllowInsecureHTTP: c.Notify.AllowInsecureHTTP}); err != nil {
                return "", c, err
            }
            if err := validateCloud(cloud.Settings{}, c.Resources); err != nil {
                return "", c, err
            }
            return dir, c, nil
        }
        if filepath.Dir(dir) == dir {
            break
        }
    }
    if err := ctx.Err(); err != nil {
        return "", c, err
    }
    cmd := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--show-toplevel")
    if out, err := cmd.Output(); err == nil {
        root, err = localpath.Canonical(strings.TrimSpace(string(out)))
        if err != nil {
            return "", c, err
        }
    } else if ctxErr := ctx.Err(); ctxErr != nil {
        return "", c, ctxErr
    }
    return root, c, nil
}
