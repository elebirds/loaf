package config

import (
    "time"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/wire"
)

// RunPreferences contains personal execution limits, not executable commands.
type RunPreferences struct {
    MaxRuntime string `toml:"max_runtime,omitempty"`
}

// RunSettings describes explicit project execution and its time limits.
type RunSettings struct {
    Command    string            `toml:"command,omitempty"`
    Setup      string            `toml:"setup,omitempty"`
    Env        map[string]string `toml:"env,omitempty"`
    MaxRuntime string            `toml:"max_runtime,omitempty"`
}

// ResolveStopGrace preserves an explicit zero and delegates the default to the runner.
func ResolveStopGrace(grace *string) (*time.Duration, error) {
    if grace == nil {
        return nil, nil
    }
    d, err := time.ParseDuration(*grace)
    if err != nil {
        return nil, fault.Invalid("--grace", "invalid_type", "invalid_stop_grace")
    }
    if d < 0 || d > wire.MaxStopGrace {
        return nil, fault.Invalid("--grace", "out_of_range", "invalid_stop_grace")
    }
    return &d, nil
}

// ResolveWait applies individual overrides; waiting never limits remote runtime.
func ResolveWait(layers ...string) (time.Duration, error) {
    var result time.Duration
    for _, value := range layers {
        if value == "" {
            continue
        }
        duration, err := time.ParseDuration(value)
        if err != nil || duration < 0 || duration > 24*time.Hour {
            reason := "out_of_range"
            if err != nil {
                reason = "invalid_type"
            }
            return 0, fault.Invalid("--wait", reason, "invalid_wait")
        }
        result = duration
    }
    return result, nil
}

// ResolveMaxRuntime applies execution-limit overrides. An absent limit or
// explicit 0s allows the remote command to run without a time limit.
func ResolveMaxRuntime(layers ...string) (time.Duration, error) {
    var result time.Duration
    for _, value := range layers {
        if value == "" {
            continue
        }
        duration, err := time.ParseDuration(value)
        if err != nil {
            return 0, fault.Invalid("--max-runtime", "invalid_type", "invalid_max_runtime")
        }
        if duration < 0 || duration > 168*time.Hour {
            return 0, fault.Invalid("--max-runtime", "out_of_range", "invalid_max_runtime")
        }
        result = duration
    }
    return result, nil
}
