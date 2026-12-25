package client

import (
    "context"
    "path/filepath"
    "sort"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
    sources "github.com/elebirds/loaf/internal/sync"
)

// AddResult is the saved static target identity.
type AddResult struct {
    Target      string `json:"target"`
    Destination string `json:"destination"`
    RemoteBase  string `json:"remote_base"`
}

// UseResult identifies the project-local target selection.
type UseResult struct {
    Target    string `json:"target"`
    ProjectID string `json:"project_id"`
    Root      string `json:"root"`
}

// TargetEntry is a named, locally configured target.
type TargetEntry struct {
    Name string `json:"name"`
    config.Target
    Selected bool           `json:"selected"`
    RunMode  config.RunMode `json:"run_mode"`
}

type RunModeResult struct {
    Target  string         `json:"target"`
    RunMode config.RunMode `json:"run_mode"`
}

func (c *Machines) SetRunMode(ctx context.Context, name string, mode config.RunMode) (RunModeResult, error) {
    if err := c.Config.SetRunMode(ctx, name, mode); err != nil {
        return RunModeResult{}, err
    }
    return RunModeResult{Target: name, RunMode: mode}, nil
}

// TargetChoice reports project preference without creating one.
type TargetChoice struct {
    Root      string `json:"root"`
    ProjectID string `json:"project_id,omitempty"`
    Target    string `json:"target,omitempty"`
    Source    string `json:"source"`
    Available bool   `json:"available"`
}

// TargetsResult contains local configuration only.
type TargetsResult struct {
    Targets []TargetEntry `json:"targets"`
    Project TargetChoice  `json:"project"`
}

// RemoveResult reports alias removal without altering historical run bindings.
type RemoveResult struct {
    Target   string `json:"target"`
    Selected bool   `json:"selected"`
}

// AddTarget parses a connection without interpreting appended shell commands.
func (c *Machines) AddTarget(ctx context.Context, name, connection, remote string, replace bool) (AddResult, error) {
    target, err := ssh.ParseConnection(connection)
    if err != nil {
        return AddResult{}, err
    }
    target.RemoteBase = remote
    if err := c.Config.Add(ctx, name, target, replace); err != nil {
        return AddResult{}, err
    }
    if replace {
        refreshManagedSSHConfig(c.Config, c.HomeDir)
    }
    return AddResult{name, target.Destination, target.RemoteBase}, nil
}

// UseTarget records a choice only for the discovered project.
func (c *Machines) UseTarget(ctx context.Context, name string) (UseResult, error) {
    settings, err := c.Config.Load()
    if err != nil {
        return UseResult{}, err
    }
    if _, ok := settings.Targets[name]; !ok {
        return UseResult{}, fault.New("BAD_CONFIG", "target_unknown", map[string]any{"Target": name})
    }
    root, err := config.Root(ctx, c.CWD)
    if err != nil {
        return UseResult{}, err
    }
    project, err := c.State.Select(ctx, root, name)
    return UseResult{name, project.ID, project.Root}, err
}

func (c *Machines) projectChoice(ctx context.Context) (TargetChoice, error) {
    root, err := config.Root(ctx, c.CWD)
    if err != nil {
        return TargetChoice{}, err
    }
    personal, err := c.State.Existing(root)
    if err != nil {
        return TargetChoice{}, err
    }
    choice := TargetChoice{Root: root, ProjectID: personal.ID, Source: "none"}
    if personal.Target != "" {
        choice.Target, choice.Source = personal.Target, "personal"
    }
    _, choice.Available = c.Settings.Targets[choice.Target]
    return choice, nil
}

// Targets returns sorted aliases and the unmodified project preference.
func (c *Machines) Targets(ctx context.Context, name string) (TargetsResult, error) {
    choice, err := c.projectChoice(ctx)
    if err != nil {
        return TargetsResult{}, err
    }
    names := make([]string, 0, len(c.Settings.Targets))
    if name != "" {
        if _, ok := c.Settings.Targets[name]; !ok {
            return TargetsResult{}, fault.New("BAD_CONFIG", "target_unknown", map[string]any{"Target": name})
        }
        names = append(names, name)
    } else {
        for name := range c.Settings.Targets {
            names = append(names, name)
        }
        sort.Strings(names)
    }
    result := TargetsResult{Targets: []TargetEntry{}, Project: choice}
    for _, name := range names {
        result.Targets = append(result.Targets, TargetEntry{Name: name, Target: c.Settings.Targets[name], Selected: choice.Target == name, RunMode: c.Settings.RunMode(name)})
    }
    return result, nil
}

// RemoveTarget removes an alias, not its historical runs or project TOML.
func (c *Machines) RemoveTarget(ctx context.Context, name string) (RemoveResult, error) {
    choice, err := c.projectChoice(ctx)
    if err != nil {
        return RemoveResult{}, err
    }
    if err := c.Config.Remove(ctx, name); err != nil {
        return RemoveResult{}, err
    }
    if home, err := sshHomeDir(c.HomeDir); err == nil {
        // An export is optional; failure to update it does not undo removal.
        _ = ssh.RemoveHost(home, name)
    }
    return RemoveResult{Target: name, Selected: choice.Target == name}, nil
}

func (c *Projects) boundProject(ctx context.Context) (config.Project, error) {
    root, err := config.Root(ctx, c.CWD)
    if err != nil {
        return config.Project{}, err
    }
    return c.State.Existing(root)
}

func machine(ctx context.Context, explicit, cwd string, state *local.Store, settings config.Global) (string, config.Target, error) {
    var project config.Project
    if explicit == "" {
        root, err := config.Root(ctx, cwd)
        if err != nil {
            return "", config.Target{}, err
        }
        project, err = state.Existing(root)
        if err != nil {
            return "", config.Target{}, err
        }
    }
    return config.Resolve(explicit, project, settings)
}

func (c *Projects) sourcePlan(ctx context.Context, root string, file config.ProjectFile, policy config.SyncPolicy) (sources.Plan, error) {
    shared := append([]string(nil), file.Shared...)
    return sources.Select(ctx, root, sources.SelectOptions{
        Mode:              policy.Mode,
        RespectGitignore:  &policy.RespectGitignore,
        Checksum:          policy.Checksum,
        Exclude:           policy.Exclude,
        Outputs:           file.Outputs.Paths,
        SharedDirs:        shared,
        ResultsDir:        filepath.Join(root, config.ResultsDir),
        PrivatePaths:      []string{filepath.Dir(c.Config.ConfigFile), c.State.Dir},
        MaxFileSizeBytes:  policy.MaxFileSizeBytes,
        MaxTotalSizeBytes: policy.MaxTotalSizeBytes,
        AllowLarge:        policy.AllowLarge,
    })
}
