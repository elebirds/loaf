package client

import (
    "context"
    "io"
    "os"
    "path"
    "path/filepath"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/ssh"
)

// Streams are native operation streams; ownership remains with the caller.
type Streams struct {
    In       io.Reader
    Out, Err io.Writer
}

// ExecInput is a foreground machine operation, not a project submission.
type ExecInput struct {
    Target string
    CWD    *string
    Args   []string
    Policy CallPolicy
}

// ExecResult retains target selection and the transport's confirmed/unconfirmed outcome.
type ExecResult struct {
    Target string
    ssh.ExecResult
}

// Exec preserves argv and never creates a run or synchronizes sources.
func (c *Machines) Exec(ctx context.Context, in ExecInput, streams Streams) (ExecResult, error) {
    if len(in.Args) == 0 {
        return ExecResult{}, fault.New("BAD_CONFIG", "exec_command", nil)
    }
    name, target, project, file, err := c.machine(ctx, in.Target)
    if err != nil {
        return ExecResult{}, err
    }
    if target.Cloud != nil && target.Cloud.Ref.Provider == "colab" {
        return ExecResult{}, fault.New("UNSUPPORTED_CAPABILITY", "cloud_colab_ssh_unsupported", nil)
    }
    settings := []config.ExecSettings{c.Settings.Exec, file.Exec}
    if in.CWD != nil {
        settings = append(settings, config.ExecSettings{CWD: in.CWD})
    }
    cwd, err := config.ResolveExecCWD(settings...)
    if err != nil {
        return ExecResult{}, err
    }
    if c.Operations == nil {
        return ExecResult{}, fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    projectRoot := file.RemoteDir
    if projectRoot == "" && project.ID != "" {
        projectRoot = path.Join(target.RemoteBase, project.ID)
    }
    observed, err := c.Operations.Exec(ctx, target, ssh.ExecInput{Args: in.Args, CWD: cwd, ProjectRoot: projectRoot, Batch: in.Policy.Batch}, streams.In, streams.Out, streams.Err)
    return ExecResult{Target: name, ExecResult: observed}, err
}

// SSH yields native terminal ownership to OpenSSH.
func (c *Machines) SSH(ctx context.Context, target string, streams Streams) error {
    _, machine, _, _, err := c.machine(ctx, target)
    if err != nil {
        return err
    }
    if machine.Cloud != nil && machine.Cloud.Ref.Provider == "colab" {
        return fault.New("UNSUPPORTED_CAPABILITY", "cloud_colab_ssh_unsupported", nil)
    }
    if c.Operations == nil {
        return fault.New("SSH_FAILED", "ssh_missing", nil)
    }
    return c.Operations.Interactive(ctx, machine, streams.In, streams.Out, streams.Err)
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
    name, machine, _, _, err := c.machine(ctx, target)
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
