package config

import (
    "context"
    "errors"
    "os"
    "os/exec"
    "path"
    "path/filepath"
    "strings"
    "unicode"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/localpath"
)

// ProjectFile is the optional shared project configuration.
type ProjectFile struct {
    Run       RunSettings              `toml:"run"`
    Sync      SyncSettings             `toml:"sync"`
    Shared    []string                 `toml:"shared_dirs,omitempty"`
    Resources map[string]cloud.Profile `toml:"resources,omitempty"`
    Outputs   struct {
        Paths []string `toml:"paths"`
    }   `toml:"outputs"`
}

// RemoteDir gives each checkout a readable name without probing the machine.
// The full project ID still owns the directory, including on a suffix collision.
func (p Project) RemoteDir(base string) string {
    name := strings.Map(func(r rune) rune {
        if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-", r) {
            return r
        }
        return '-'
    }, filepath.Base(p.Root))
    label := []rune(strings.Trim(name, ".-_"))
    if len(label) == 0 {
        label = []rune("project")
    }
    id := strings.TrimPrefix(p.ID, "p_")
    return path.Join(base, string(label[:min(len(label), 48)])+"-"+id[:min(len(id), 12)])
}

// Root locates the worktree without interpreting its configuration.
func Root(ctx context.Context, cwd string) (string, error) {
    root, err := localpath.Canonical(cwd)
    if err != nil {
        return "", err
    }
    for dir := root; ; dir = filepath.Dir(dir) {
        if _, err := os.Stat(filepath.Join(dir, "loaf.toml")); err == nil {
            return dir, nil
        } else if !errors.Is(err, os.ErrNotExist) {
            return "", err
        }
        if filepath.Dir(dir) == dir {
            break
        }
    }
    cmd := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--show-toplevel")
    if out, err := cmd.Output(); err == nil {
        return localpath.Canonical(strings.TrimSpace(string(out)))
    }
    return root, ctx.Err()
}

// Discover reads the project inputs only for commands that need them.
func Discover(ctx context.Context, cwd string) (string, ProjectFile, error) {
    var c ProjectFile
    root, err := Root(ctx, cwd)
    if err != nil {
        return "", c, err
    }
    path := filepath.Join(root, "loaf.toml")
    data, err := os.ReadFile(path)
    if errors.Is(err, os.ErrNotExist) {
        return root, c, nil
    }
    if err == nil {
        err = decodeTOML(data, &c)
    }
    if err != nil {
        return "", c, configFailure(path, "project_config", err)
    }
    if _, err = ResolveSync(c.Sync); err == nil {
        _, err = ResolveMaxRuntime(c.Run.MaxRuntime)
    }
    if err == nil {
        err = validateCloud(cloud.Settings{}, c.Resources)
    }
    return root, c, locateConfig(path, err)
}
