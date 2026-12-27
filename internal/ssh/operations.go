package ssh

import (
    "context"
    "crypto/rand"
    "errors"
    "io"
    "os/exec"
    "strconv"
    "strings"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/task"
)

// ExecInput describes a foreground machine operation, not a durable Loaf run.
type ExecInput struct {
    Args      []string
    WorkdirOf *task.RunRef
    CWD       string
    ProjectID string // If set, use CWD only for a source push from this checkout.
    Batch     bool
}

// ExecResult reports only results confirmed by OpenSSH's exit status.
type ExecResult struct {
    Status   string `json:"status"`
    ExitCode *int   `json:"exit_code,omitempty"`
}

// Exec streams a single command without synchronization, setup, or resubmission.
// SSH uses 255 for transport errors, so that value cannot confirm a command result.
func (c *Client) Exec(ctx context.Context, target config.Target, in ExecInput, stdin io.Reader, stdout, stderr io.Writer) (ExecResult, error) {
    result := ExecResult{Status: "not_started"}
    session, err := c.prepareDirect(ctx, target, in.Batch)
    if err != nil {
        return result, err
    }
    defer session.close()
    target, in.Batch = session.target, session.batch
    if len(in.Args) == 0 {
        return result, fault.New("BAD_CONFIG", "exec_command", nil)
    }
    command, marker, err := foregroundCommand(in)
    if err != nil {
        return result, err
    }
    args := []string{"-o", "ForkAfterAuthentication=no", "-o", "RemoteCommand=none", "-o", "SessionType=default"}
    args = append(args, arguments(target, command, in.Batch)...)
    cmd := foregroundProcess(ctx, c.Binary, args...)
    cmd.Env = session.env
    diagnostic := &diagnosticWriter{out: stderr, marker: marker}
    cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, diagnostic
    if err := cmd.Start(); err != nil {
        return result, fault.Wrap("SSH_FAILED", "ssh_failed", err)
    }
    err = cmd.Wait()
    if err == nil {
        code := 0
        return ExecResult{Status: "succeeded", ExitCode: &code}, nil
    }
    var exit *exec.ExitError
    if ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() >= 0 && exit.ExitCode() < 255 {
        code := exit.ExitCode()
        if failure := diagnostic.workdirFailure(code, in.ProjectID != ""); failure != nil {
            return result, failure
        }
        result = ExecResult{Status: "failed", ExitCode: &code}
        return result, fault.New("EXEC_FAILED", "exec_failed", map[string]any{"Value": code})
    }
    result.Status = "unconfirmed"
    if ctx.Err() != nil {
        err = errors.Join(err, ctx.Err())
    }
    f := fault.Wrap("EXEC_UNCONFIRMED", "exec_unconfirmed", classifyConnection(err, diagnostic.data))
    f.Hint = "exec_unconfirmed_hint"
    return result, f
}

// Interactive opens the SSH user's native interactive shell. The caller supplies
// real terminal descriptors so OpenSSH owns terminal modes and window resizing.
func (c *Client) Interactive(ctx context.Context, target config.Target, in ExecInput, stdin io.Reader, stdout, stderr io.Writer) error {
    session, err := c.prepareDirect(ctx, target, false)
    if err != nil {
        return err
    }
    defer session.close()
    target = session.target
    args := []string{"-o", "ForkAfterAuthentication=no", "-o", "RemoteCommand=none", "-o", "SessionType=default", "-t"}
    // Unlike options, interactive login intentionally allows OpenSSH prompts and PTY,
    // while preserving the private in-memory cloud askpass helper when prepared.
    args = append(args, target.Args...)
    args = append(args, "--", target.Destination)
    var terminal diagnosticWriter
    if in.WorkdirOf != nil || in.ProjectID != "" {
        var command string
        command, terminal.marker, err = foregroundCommand(in)
        if err != nil {
            return err
        }
        args = append(args, command)
    }
    cmd := foregroundProcess(ctx, c.Binary, args...)
    cmd.Env = session.env
    diagnostic := &diagnosticWriter{out: stderr}
    cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, diagnostic
    // OpenSSH merges remote diagnostics into stdout on a PTY.
    if terminal.marker != "" {
        terminal.out = stdout
        cmd.Stdout = &terminal
    }
    if err := cmd.Run(); err != nil {
        var exit *exec.ExitError
        if errors.As(err, &exit) {
            if failure := terminal.workdirFailure(exit.ExitCode(), in.ProjectID != ""); failure != nil {
                return failure
            }
        }
        if ctx.Err() != nil {
            err = errors.Join(err, ctx.Err())
        }
        return fault.Wrap("SSH_FAILED", "interactive_failed", classifyConnection(err, diagnostic.data))
    }
    return nil
}

// Forward keeps a local loopback forwarding on its own foreground SSH connection.
// No ControlMaster socket is used or closed, even if SSH Config enables sharing.
func (c *Client) Forward(ctx context.Context, target config.Target, local, remote int, batch bool, stderr io.Writer) error {
    session, err := c.prepareDirect(ctx, target, batch)
    if err != nil {
        return err
    }
    defer session.close()
    target, batch = session.target, session.batch
    if local < 1 || local > 65535 || remote < 1 || remote > 65535 {
        return fault.New("BAD_CONFIG", "forward_port", nil)
    }
    args := forwardArguments(target, local, remote, batch)
    cmd := foregroundProcess(ctx, c.Binary, args...)
    cmd.Env = session.env
    diagnostic := &diagnosticWriter{out: stderr}
    cmd.Stderr = diagnostic
    err = cmd.Run()
    if errors.Is(ctx.Err(), context.Canceled) {
        return nil
    }
    if err != nil {
        return fault.Wrap("SSH_FAILED", "forward_failed", classifyConnection(err, diagnostic.data))
    }
    return nil
}

// Give native SSH an opportunity to restore terminal modes before forced exit.
func foregroundProcess(ctx context.Context, binary string, args ...string) *process {
    cmd := commandContext(ctx, binary, args...)
    cancelForeground(cmd)
    return cmd
}

func forwardArguments(target config.Target, local, remote int, batch bool) []string {
    args := []string{
        "-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ControlPersist=no",
        "-o", "ForkAfterAuthentication=no", "-o", "ExitOnForwardFailure=yes",
        "-o", "RemoteCommand=none", "-N", "-L", "127.0.0.1:" + strconv.Itoa(local) + ":127.0.0.1:" + strconv.Itoa(remote),
    }
    args = append(args, options(target, batch)...)
    return append(args, "--", target.Destination)
}

func foregroundCommand(in ExecInput) (string, string, error) {
    args, cwd, ref := in.Args, in.CWD, in.WorkdirOf
    if (ref == nil && in.ProjectID == "" && len(args) == 0) || (len(args) != 0 && args[0] == "") {
        return "", "", fault.New("BAD_CONFIG", "exec_command", nil)
    }
    marker := ""
    if ref != nil || in.ProjectID != "" {
        marker = "LOAF_WORKDIR_ERROR:" + rand.Text() + ":"
    }
    words := []string{"/bin/sh", "-c", execPreamble, "loaf-exec", cwd, in.ProjectID, marker}
    if ref != nil {
        if !validRunnerPath(ref.Runner) || ref.WorkDir() == "" || cwd != "" {
            return "", "", fault.New("BAD_CONFIG", "run_state", nil)
        }
        words = []string{ref.Runner, "__workdir", marker, ref.Version, ref.RemoteDir, ref.ProjectID, ref.ID, ref.QueueTargetID}
    }
    words = append(words, args...)
    for i, word := range words {
        if strings.ContainsRune(word, 0) {
            return "", "", fault.New("BAD_CONFIG", "exec_command", nil)
        }
        words[i] = Quote(word)
    }
    return strings.Join(words, " "), marker, nil
}

const execPreamble = `_loaf_dir=$1
_loaf_project=$2
_loaf_error=$3
shift 3
case "$_loaf_dir" in
    ''|'~') _loaf_dir=$HOME ;;
    '~/'*) _loaf_dir="$HOME/${_loaf_dir#\~/}" ;;
    /*) ;;
    *) _loaf_dir="$HOME/$_loaf_dir" ;;
esac
if [ -n "$_loaf_project" ]; then
    _loaf_fail() { echo "${_loaf_error}${1:-UNSAFE_PATH}" >&2; exit 125; }
    _loaf_base=${_loaf_dir%/*}
    _loaf_state=$_loaf_base/.loaf/${_loaf_dir##*/}
    _loaf_mark=$_loaf_state/checkout
    # An inaccessible ancestor also makes test -e return false.
    _loaf_path=${_loaf_base:-/}
    while [ ! -e "$_loaf_path" ]; do
        [ ! -L "$_loaf_path" ] || _loaf_fail
        _loaf_path=${_loaf_path%/*}
        _loaf_path=${_loaf_path:-/}
    done
    [ -d "$_loaf_path" ] && [ -x "$_loaf_path" ] || _loaf_fail
    for _loaf_path in "$_loaf_dir" "$_loaf_base/.loaf" "$_loaf_state"; do
        [ ! -L "$_loaf_path" ] || _loaf_fail
        if [ -e "$_loaf_path" ]; then
            [ -d "$_loaf_path" ] && [ -x "$_loaf_path" ] || _loaf_fail
        fi
    done
    _loaf_owner=-
    if [ -d "$_loaf_state" ]; then
        [ ! -L "$_loaf_mark" ] && [ -f "$_loaf_mark" ] || _loaf_fail
        IFS=' ' read -r _loaf_id _loaf_owner 2>/dev/null <"$_loaf_mark" || _loaf_fail
        [ "$_loaf_owner" = - ] || [ "$_loaf_owner" = "$_loaf_project" ] || _loaf_fail PROJECT_MISMATCH
        CDPATH= cd -- "$_loaf_dir" 2>/dev/null || _loaf_fail
        _loaf_here=$(command -p stat -c '%d:%i' . 2>/dev/null) || _loaf_fail
        [ "$_loaf_here" = "$_loaf_id" ] || _loaf_fail PROJECT_UNOWNED
    elif [ -e "$_loaf_dir" ]; then
        _loaf_fail
    fi
    if [ "$_loaf_owner" = - ]; then
        CDPATH= cd -- "$HOME" 2>/dev/null || _loaf_fail
        if [ "$#" -eq 0 ]; then exec "${SHELL:-/bin/sh}" -il; fi
    fi
    unset _loaf_base _loaf_path _loaf_state _loaf_here _loaf_id _loaf_owner _loaf_mark
else
    CDPATH= cd -- "$_loaf_dir" || exit 1
fi
unset _loaf_dir _loaf_project _loaf_error
if [ "$#" -eq 0 ]; then exec "${SHELL:-/bin/sh}" -i; fi
exec "$@"`
