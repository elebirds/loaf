package client

import (
    "context"
    "io"
    "os"
    "path/filepath"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
    "github.com/elebirds/loaf/internal/task"
)

// Streams are native operation streams; ownership remains with the caller.
type Streams struct {
    In       io.Reader
    Out, Err io.Writer
}

// ExecInput is a foreground machine operation, not a project submission.
type ExecInput struct {
    Target    *string
    WorkdirOf *string
    CWD       *string
    Args      []string
    Policy    CallPolicy
}

// ExecResult retains target selection and the transport's confirmed/unconfirmed outcome.
type ExecResult struct {
    Target string
    ssh.ExecResult
}

// Look up the original connection without resolving the current target alias.
func savedMachineRun(state *local.Store, id string) (*task.RunRef, error) {
    ref, _, err := state.LookupRun(id)
    if err != nil {
        return nil, err
    }
    if !ref.Visible() {
        return nil, fault.New("RUN_NOT_FOUND", "run_not_found", nil)
    }
    if err := ref.CheckPayload(); err != nil {
        return nil, err
    }
    return &ref, nil
}

func (c *Machines) foreground(ctx context.Context, target, id, cwd *string) (string, config.Target, *task.RunRef, error) {
    if id != nil && (target != nil || cwd != nil) {
        return "", config.Target{}, nil, fault.Invalid("--workdir-of", "conflicting_arguments", "workdir_conflict")
    }
    if id != nil && *id == "" {
        return "", config.Target{}, nil, fault.Invalid("--workdir-of", "invalid_value", "run_id_arg")
    }
    var name string
    var selected config.Target
    var ref *task.RunRef
    var err error
    if id == nil {
        name, selected, err = machine(ctx, value(target), c.CWD, c.State, c.Settings)
    } else {
        ref, err = savedMachineRun(c.State, *id)
        if err == nil {
            name, selected = ref.Target, ref.Connection
        }
    }
    if err != nil {
        return "", config.Target{}, nil, err
    }
    if selected.Cloud != nil && selected.Cloud.Ref.Provider == "colab" {
        return "", config.Target{}, nil, fault.New("UNSUPPORTED_CAPABILITY", "cloud_colab_ssh_unsupported", nil)
    }
    if c.Operations == nil {
        return "", config.Target{}, nil, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    return name, selected, ref, nil
}

// Exec preserves argv and never creates a run or synchronizes sources.
func (c *Machines) Exec(ctx context.Context, in ExecInput, streams Streams) (ExecResult, error) {
    if len(in.Args) == 0 {
        return ExecResult{}, fault.New("BAD_CONFIG", "exec_command", nil)
    }
    name, target, ref, err := c.foreground(ctx, in.Target, in.WorkdirOf, in.CWD)
    if err != nil {
        return ExecResult{}, err
    }
    input := ssh.ExecInput{Args: in.Args, CWD: value(in.CWD), WorkdirOf: ref, Batch: in.Policy.Batch}
    observed, err := c.Operations.Exec(ctx, target, input, streams.In, streams.Out, streams.Err)
    return ExecResult{Target: name, ExecResult: observed}, err
}

// SSH yields native terminal ownership to OpenSSH.
func (c *Machines) SSH(ctx context.Context, target, workdirOf *string, streams Streams, emit ProgressFunc) error {
    _, machine, ref, err := c.foreground(ctx, target, workdirOf, nil)
    if err != nil {
        return err
    }
    if ref != nil {
        progress(emit, Progress{Stage: "ssh_workdir", RunID: ref.ID, Path: ref.WorkDir()})
    }
    return c.Operations.Interactive(ctx, machine, ref, streams.In, streams.Out, streams.Err)
}

// Forward opens one foreground tunnel; readiness does not assert application health.
func (c *Machines) Forward(ctx context.Context, target string, remote int, local *int, policy CallPolicy, diagnostics io.Writer, emit ProgressFunc) error {
    port := remote
    if local != nil {
        port = *local
    }
    if remote < 1 || remote > 65535 || port < 1 || port > 65535 {
        return fault.Invalid("port/--local-port", "out_of_range", "forward_port")
    }
    name, machine, err := machine(ctx, target, c.CWD, c.State, c.Settings)
    if err != nil {
        return err
    }
    if machine.Cloud != nil && machine.Cloud.Ref.Provider == "colab" {
        return fault.New("UNSUPPORTED_CAPABILITY", "cloud_colab_ssh_unsupported", nil)
    }
    if c.Operations == nil {
        return fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    progress(emit, Progress{Stage: "forward", Target: name, Count: port})
    return c.Operations.Forward(ctx, machine, port, remote, policy.Batch, diagnostics)
}

// SSHConfigResult describes generated or written native OpenSSH config entries.
type SSHConfigResult struct {
    Path         string `json:"path,omitempty"`
    Content      string `json:"content"`
    Written      bool   `json:"written"`
    IncludeAdded bool   `json:"include_added,omitempty"`
    Targets      int    `json:"targets"`
}

// SSHConfig renders OpenSSH config blocks for saved targets and optionally writes
// ~/.ssh/config.d/loaf plus an idempotent Include line in ~/.ssh/config.
func (c *Machines) SSHConfig(ctx context.Context, write bool) (SSHConfigResult, error) {
    if err := ctx.Err(); err != nil {
        return SSHConfigResult{}, fault.Wrap("OPERATION_CANCELED", "operation_canceled", err)
    }
    content := renderSSHConfig(c.Settings.Targets)
    sshTargets := 0
    for _, t := range c.Settings.Targets {
        if t.Cloud == nil || t.Cloud.Ref.Provider != "colab" {
            sshTargets++
        }
    }
    result := SSHConfigResult{
        Content: content,
        Targets: sshTargets,
    }
    if !write {
        return result, nil
    }
    home, err := sshHomeDir(c.HomeDir)
    if err != nil {
        return result, err
    }
    cfgPath, includeAdded, err := ssh.WriteConfig(home, content)
    if err != nil {
        return result, err
    }
    result.Path = cfgPath
    result.Written = true
    result.IncludeAdded = includeAdded
    return result, nil
}

func renderSSHConfig(targets map[string]config.Target) string {
    loafBin, err := os.Executable()
    if err != nil || loafBin == "" {
        loafBin = "loaf"
    }
    return ssh.RenderConfig(targets, loafBin)
}

// Refresh only an export the user has already opted into. The saved target
// remains authoritative if the optional native SSH export cannot be written.
func refreshManagedSSHConfig(store *config.Store, homeOverride string) {
    home, err := sshHomeDir(homeOverride)
    if err != nil {
        return
    }
    info, err := os.Lstat(filepath.Join(home, ".ssh", "config.d", "loaf"))
    if err != nil || !info.Mode().IsRegular() {
        return
    }
    if settings, err := store.Load(); err == nil {
        _, _, _ = ssh.WriteConfig(home, renderSSHConfig(settings.Targets))
    }
}

func sshHomeDir(override string) (string, error) {
    if override != "" {
        return override, nil
    }
    return os.UserHomeDir()
}
