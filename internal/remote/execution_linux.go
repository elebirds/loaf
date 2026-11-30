package remote

import (
    "errors"
    "io/fs"
    "maps"
    "os"
    "os/exec"
    "path/filepath"
    "regexp"
    "slices"
    "strings"

    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

var environmentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validateExecution(req wire.Request) error {
    if len(req.Args) == 0 || req.Args[0] == "" || strings.ContainsRune(req.Setup, 0) {
        return errors.New("BAD_COMMAND")
    }
    for _, arg := range req.Args {
        if strings.ContainsRune(arg, 0) {
            return errors.New("BAD_COMMAND")
        }
    }
    for key, value := range req.Env {
        if !environmentName.MatchString(key) || strings.ContainsRune(value, 0) {
            return errors.New("BAD_ENV")
        }
    }
    outputs := req.Outputs
    // Queue preparation also calls this with just the command and shared dirs.
    // Apply the output default to the complete, executable request.
    if len(outputs) == 0 && req.Action == "launch" {
        outputs = []string{"outputs"}
    }
    for _, dir := range req.SharedDirs {
        if !wire.ValidSharedDir(dir) || wire.SharedDirOverlapsOutputs(dir, outputs) {
            return errors.New("UNSAFE_PATH")
        }
    }
    return nil
}

func commandEnvironment(projectRoot string, overrides map[string]string) ([]string, map[string]string) {
    envMap := map[string]string{}
    for _, entry := range os.Environ() {
        key, value, ok := strings.Cut(entry, "=")
        if ok {
            envMap[key] = value
        }
    }
    if _, ok := envMap["PYTHONUNBUFFERED"]; !ok {
        envMap["PYTHONUNBUFFERED"] = "1"
    }
    if projectRoot != "" {
        cacheDir := filepath.Join(projectRoot, "shared", ".cache")
        base := filepath.Dir(filepath.Clean(projectRoot))
        var stat unix.Stat_t
        if base != "/" && base != "." && base != "/tmp" && base != "/var/tmp" &&
            unix.Stat(base, &stat) == nil && stat.Mode&unix.S_IFMT == unix.S_IFDIR &&
            stat.Uid == uint32(os.Geteuid()) && stat.Mode&unix.S_ISVTX == 0 && unix.Access(base, unix.W_OK) == nil {
            cacheDir = filepath.Join(base, ".cache")
        }
        defaults := map[string]string{
            "UV_CACHE_DIR":  filepath.Join(cacheDir, "uv"),
            "PIP_CACHE_DIR": filepath.Join(cacheDir, "pip"),
            "HF_HOME":       filepath.Join(cacheDir, "huggingface"),
            "TORCH_HOME":    filepath.Join(cacheDir, "torch"),
        }
        for k, v := range defaults {
            if _, exists := envMap[k]; !exists {
                envMap[k] = v
            }
        }
    }
    maps.Copy(envMap, overrides)
    if _, explicitPath := overrides["PATH"]; !explicitPath {
        envMap["PATH"] = enhancedPath(projectRoot, envMap["PATH"])
    }
    keys := make([]string, 0, len(envMap))
    for k := range envMap {
        keys = append(keys, k)
    }
    slices.Sort(keys)
    env := make([]string, 0, len(keys))
    for _, k := range keys {
        env = append(env, k+"="+envMap[k])
    }
    return env, envMap
}

func enhancedPath(projectRoot, current string) string {
    home, _ := os.UserHomeDir()
    candidates := []string{}
    if projectRoot != "" {
        candidates = append(candidates, filepath.Join(projectRoot, "shared", ".venv", "bin"))
    }
    if home != "" {
        candidates = append(candidates, filepath.Join(home, ".local", "bin"))
    }
    candidates = append(candidates, "/root/miniconda3/bin", "/opt/conda/bin")
    if home != "" {
        candidates = append(candidates, filepath.Join(home, "miniconda3", "bin"), filepath.Join(home, "anaconda3", "bin"))
    }
    candidates = append(candidates, "/usr/local/cuda/bin")

    existing := filepath.SplitList(current)
    seen := make(map[string]bool, len(existing)+len(candidates))
    for _, dir := range existing {
        if dir != "" {
            seen[dir] = true
        }
    }
    prefix := []string{}
    for _, dir := range candidates {
        if dir == "" || seen[dir] {
            continue
        }
        if info, err := os.Stat(dir); err == nil && info.IsDir() {
            seen[dir] = true
            prefix = append(prefix, dir)
        }
    }
    if len(prefix) == 0 {
        return current
    }
    if current == "" {
        return strings.Join(prefix, string(os.PathListSeparator))
    }
    return strings.Join(prefix, string(os.PathListSeparator)) + string(os.PathListSeparator) + current
}

const setupPreamble = `_loaf_setup="$1"
shift
_loaf_run_setup() {
    for _loaf_c in /root/miniconda3/etc/profile.d/conda.sh /opt/conda/etc/profile.d/conda.sh "$HOME/miniconda3/etc/profile.d/conda.sh" "$HOME/anaconda3/etc/profile.d/conda.sh"; do
        if [ -f "$_loaf_c" ]; then
            . "$_loaf_c" >/dev/null 2>&1 || true
            break
        fi
    done
    set -e
    eval "$_loaf_setup"
}
_loaf_run_setup
set +e
exec "$@"`

func preferredShell() string {
    for _, candidate := range []string{"/bin/bash", "/usr/bin/bash"} {
        if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && unix.Access(candidate, unix.X_OK) == nil {
            return candidate
        }
    }
    if found, err := exec.LookPath("bash"); err == nil {
        return found
    }
    return "/bin/sh"
}

// buildCommand prepares direct execution or unified shell execution when setup is configured.
// Literal argv is always preserved via exec "$@" without shell string interpolation.
func buildCommand(projectRoot, work string, req wire.Request) (*exec.Cmd, error) {
    envList, envMap := commandEnvironment(projectRoot, req.Env)
    if strings.TrimSpace(req.Setup) == "" {
        program, err := executable(req.Args[0], work, envMap)
        if err != nil {
            return nil, err
        }
        cmd := exec.Command(program, req.Args[1:]...)
        cmd.Dir = work
        cmd.Env = envList
        return cmd, nil
    }
    shell := preferredShell()
    shellArgs := make([]string, 0, len(req.Args)+4)
    shellArgs = append(shellArgs, "-c", setupPreamble, "loaf-run", req.Setup)
    shellArgs = append(shellArgs, req.Args...)
    cmd := exec.Command(shell, shellArgs...)
    cmd.Dir = work
    cmd.Env = envList
    return cmd, nil
}

// Resolve with the child's PATH, including explicit project overrides. Relative
// PATH components refer to its work directory, not the supervisor's directory.
func executable(name, work string, env map[string]string) (string, error) {
    if strings.ContainsRune(name, '/') {
        return name, nil
    }
    paths, ok := env["PATH"]
    if !ok {
        paths = os.Getenv("PATH")
    }
    for _, dir := range filepath.SplitList(paths) {
        if !filepath.IsAbs(dir) {
            dir = filepath.Join(work, dir)
        }
        candidate := filepath.Join(dir, name)
        info, err := os.Stat(candidate)
        if err == nil && info.Mode().IsRegular() && unix.Access(candidate, unix.X_OK) == nil {
            return candidate, nil
        }
    }
    return "", fs.ErrNotExist
}
