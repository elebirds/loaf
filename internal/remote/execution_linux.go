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

// ExecWorkdir replaces this SSH helper with a foreground program or interactive
// shell. Leave stdin, terminal ownership and the SSH environment intact.
func ExecWorkdir(args []string) error {
    if len(args) < 5 {
        return errors.New("BAD_REQUEST")
    }
    req := wire.Request{Version: args[0], Root: args[1], ProjectID: args[2], RunID: args[3], QueueTargetID: args[4]}
    if !wire.CompatibleVersion(wire.Version, req.Version) {
        return errors.New("VERSION_MISMATCH")
    }
    lock, err := lockRunWork(req, true)
    if err != nil {
        return err
    }
    defer lock.Close()
    // Use the locked directory itself, never a second lookup through a link.
    // All locks close on exec so a login does not hold off idle shutdown.
    fd, err := unix.Openat(int(lock.Fd()), "work", unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_PATH, 0)
    if err != nil {
        return errors.New("UNSAFE_PATH")
    }
    defer unix.Close(fd)
    if unix.Fchdir(fd) != nil || os.Setenv("PWD", filepath.Join(lock.Name(), "work")) != nil {
        return errors.New("UNSAFE_PATH")
    }
    argv := []string{"sh", "-c", `exec "${SHELL:-/bin/sh}" -i`}
    if len(args) > 5 {
        argv = append([]string{"sh", "-c", `exec "$@"`, "loaf-exec"}, args[5:]...)
    }
    return unix.Exec("/bin/sh", argv, os.Environ())
}

func validateExecution(req wire.Request) error {
    if len(req.Args) == 0 || req.Args[0] == "" {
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

func commandEnvironment(projectRoot string, overrides map[string]string) map[string]string {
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
        cacheDir := filepath.Join(wire.ProjectStateDir(projectRoot), ".cache")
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
    if _, explicit := overrides["PATH"]; !explicit && projectRoot != "" {
        bin := filepath.Join(projectRoot, ".venv", "bin")
        if info, err := os.Stat(bin); err == nil && info.IsDir() {
            paths := filepath.SplitList(envMap["PATH"])
            if !slices.Contains(paths, bin) {
                envMap["PATH"] = strings.Join(append([]string{bin}, paths...), string(os.PathListSeparator))
            }
        }
    }
    maps.Copy(envMap, overrides)
    return envMap
}

func buildCommand(projectRoot, work string, req wire.Request) (*exec.Cmd, error) {
    env := commandEnvironment(projectRoot, req.Env)
    program, err := executable(req.Args[0], work, env["PATH"])
    if err != nil {
        return nil, err
    }
    cmd := exec.Command(program, req.Args[1:]...)
    cmd.Dir = work
    cmd.Env = make([]string, 0, len(env))
    for _, key := range slices.Sorted(maps.Keys(env)) {
        cmd.Env = append(cmd.Env, key+"="+env[key])
    }
    return cmd, nil
}

// Resolve with the child's PATH, including explicit project overrides. Relative
// PATH components refer to its work directory, not the supervisor's directory.
func executable(name, work, paths string) (string, error) {
    if strings.ContainsRune(name, '/') {
        return name, nil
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
