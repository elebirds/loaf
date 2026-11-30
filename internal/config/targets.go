package config

import (
    "context"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/privatefs"
    "github.com/pelletier/go-toml/v2"
)

// RunMode is a local alias preference, not part of a frozen SSH binding.
type RunMode string

const (
    RunDirect RunMode = "direct"
    RunQueue  RunMode = "queue"
)

func (m RunMode) Valid() bool { return m == RunDirect || m == RunQueue }

func (c Global) RunMode(name string) RunMode {
    if mode := c.RunModes[name]; mode != "" {
        return mode
    }
    return RunDirect
}

// SetRunMode changes only the local submission preference for one saved alias.
func (s *Store) SetRunMode(ctx context.Context, name string, mode RunMode) error {
    if !ValidName(name) {
        return fault.New("BAD_CONFIG", "invalid_target", nil)
    }
    if !mode.Valid() {
        return fault.Invalid("--run-mode", "invalid_value", "run_mode_invalid")
    }
    return locked(ctx, s.ConfigFile, func() error {
        c, err := s.Load()
        if err != nil {
            return err
        }
        if _, ok := c.Targets[name]; !ok {
            return fault.New("BAD_CONFIG", "target_unknown", map[string]any{"Target": name})
        }
        if mode == RunDirect {
            delete(c.RunModes, name)
        } else {
            if c.RunModes == nil {
                c.RunModes = map[string]RunMode{}
            }
            c.RunModes[name] = mode
        }
        data, err := toml.Marshal(c)
        if err != nil {
            return err
        }
        return privatefs.WriteFileAtomic(s.ConfigFile, data)
    })
}

// Remove deletes only a connection alias. Project choices and run locators retain
// their original names so removing a default cannot silently select another one.
func (s *Store) Remove(ctx context.Context, name string) error {
    if !ValidName(name) {
        return fault.New("BAD_CONFIG", "invalid_target", nil)
    }
    return locked(ctx, s.ConfigFile, func() error {
        c, err := s.Load()
        if err != nil {
            return err
        }
        if _, ok := c.Targets[name]; !ok {
            return fault.New("BAD_CONFIG", "target_unknown", map[string]any{"Target": name})
        }
        delete(c.Targets, name)
        delete(c.RunModes, name)
        data, err := toml.Marshal(c)
        if err != nil {
            return err
        }
        return privatefs.WriteFileAtomic(s.ConfigFile, data)
    })
}
