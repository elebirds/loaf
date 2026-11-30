package run

import (
    "encoding/json"
    "maps"
    "slices"
    "strings"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/wire"
)

// ExecutionSpec is a validated local execution value, not a source snapshot or
// a submission identity. Environment values remain private to the launch request.
type ExecutionSpec struct {
    Args       []string
    Setup      string
    Env        map[string]string
    SharedDirs []string
    Outputs    []string
}

// ResolveExecution applies the command, shared_dirs, and output defaults shared by preview
// and submission without allocating identities or performing side effects.
func ResolveExecution(file config.ProjectFile, args []string, env ...string) (ExecutionSpec, error) {
    spec := ExecutionSpec{Args: append([]string(nil), args...), Setup: file.Run.Setup, Env: maps.Clone(file.Run.Env)}
    if len(env) > 0 && spec.Env == nil {
        spec.Env = make(map[string]string, len(env))
    }
    for _, entry := range env {
        key, value, ok := strings.Cut(entry, "=")
        if !ok || !validEnv(key, value) {
            // The flag's contents may be a credential, even when malformed.
            return ExecutionSpec{}, fault.Invalid("--env", "invalid_value", "invalid_env")
        }
        spec.Env[key] = value
    }
    if len(spec.Args) == 0 && strings.TrimSpace(file.Run.Command) != "" {
        spec.Args = []string{"/bin/sh", "-c", file.Run.Command}
    }
    seenShared := map[string]bool{}
    for _, dir := range file.Shared {
        dir = strings.TrimSuffix(strings.TrimSpace(dir), "/")
        if !wire.ValidSharedDir(dir) {
            return ExecutionSpec{}, fault.Invalid("shared_dirs", "invalid_value", "invalid_shared_dir")
        }
        if !seenShared[dir] {
            seenShared[dir] = true
            spec.SharedDirs = append(spec.SharedDirs, dir)
        }
    }
    req := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Action: "launch", Args: spec.Args, Setup: spec.Setup, Env: spec.Env, SharedDirs: spec.SharedDirs}
    if err := validateCommand(req); err != nil {
        return ExecutionSpec{}, err
    }
    outputs := file.Outputs.Paths
    if len(outputs) == 0 {
        outputs = []string{"outputs"}
    }
    normalized, err := sources.OutputPaths(outputs)
    if err != nil {
        return ExecutionSpec{}, err
    }
    for _, dir := range spec.SharedDirs {
        if wire.SharedDirOverlapsOutputs(dir, normalized) {
            return ExecutionSpec{}, fault.Invalid("shared_dirs", "conflicting_arguments", "invalid_shared_dir")
        }
    }
    spec.Outputs = normalized
    return spec, nil
}

// EnvironmentKeys exposes the configured names without their private values.
func (s ExecutionSpec) EnvironmentKeys() []string {
    keys := []string{}
    for key := range s.Env {
        keys = append(keys, key)
    }
    slices.Sort(keys)
    return keys
}

func validEnv(key, value string) bool {
    if key == "" || strings.ContainsRune(value, 0) {
        return false
    }
    for i, r := range key {
        if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || i > 0 && r >= '0' && r <= '9') {
            return false
        }
    }
    return true
}

func validateCommand(req wire.Request) error {
    if len(req.Args) == 0 || req.Args[0] == "" {
        return fault.New("BAD_CONFIG", "run_command", nil)
    }
    for _, arg := range append(append([]string(nil), req.Args...), req.Setup) {
        if strings.ContainsRune(arg, 0) {
            return fault.New("BAD_CONFIG", "run_command", nil)
        }
    }
    for key, value := range req.Env {
        if !validEnv(key, value) {
            return fault.New("BAD_CONFIG", "run_env", nil)
        }
    }
    data, err := json.Marshal(req)
    if err != nil || len(data) > 900*1024 {
        return fault.New("BAD_CONFIG", "run_command", nil)
    }
    return nil
}
