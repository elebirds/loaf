package cli

import (
    "context"
    "encoding/json"
    "fmt"
    "io"
    "strings"
    "sync"

    "github.com/elebirds/loaf/internal/cli/prompt"
    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
)

// interactiveInput enables local prompts for an explicit interactive invocation.
func (c *invocation) interactiveInput() bool {
    return c.ui && !c.policy.Batch && !c.output.json
}

type invocation struct {
    ui      bool
    app     *client.App
    options Options
    grammar *grammar
    output  *presenter
    input   *prompt.Session
    policy  client.CallPolicy
}

// dispatch only adapts parsed input and presentation callbacks to application calls.
func (c *invocation) dispatch(ctx context.Context, path string) (any, error) {
    g, p := c.grammar, c.output
    switch path {
    case "machine add", "machine use", "machine list", "machine show", "machine remove", "machine ssh-config":
        return c.machine(ctx, path)
    case "check":
        return c.check(ctx)
    case "push":
        return c.push(ctx)
    case "run":
        return c.run(ctx)
    case "status":
        v := g.PS
        result, err := c.app.Projects.PS(ctx, client.PSInput{
            ID: v.ID, JobKey: v.JobKey, Local: v.Local, Refresh: v.Refresh, Limit: v.Limit,
            Target: g.Target, Policy: c.policy,
        })
        if result.View != nil {
            p.outsideProject = result.OutsideProject
            return *result.View, err
        }
        if result.Details != nil && result.Details.ID != "" {
            return *result.Details, err
        }
        if result.History != nil {
            return *result.History, err
        }
        return nil, err
    case "stop":
        v := g.Stop
        result, err := c.app.Projects.Stop(ctx, client.StopInput{ID: v.ID, Grace: v.Grace, Policy: c.policy}, c.progress)
        if result.ID == "" {
            return nil, err
        }
        return result, err
    case "wait":
        v := g.Wait
        result, err := c.app.Projects.Wait(ctx, client.WaitInput{
            ID: v.ID, Timeout: v.Timeout, Pull: v.Pull, Into: v.Into,
            AutoStop: v.AutoStop, Policy: c.policy,
        })
        if result.ID == "" {
            return nil, err
        }
        return result, err
    case "logs":
        return c.logs(ctx)
    case "path":
        file, err := c.app.Projects.Path(ctx, g.Path.ID, g.Path.RelativePath, c.policy)
        if err != nil {
            return nil, err
        }
        return file, nil
    case "pull":
        v := g.Pull
        result, err := c.app.Projects.Pull(ctx, client.PullInput{
            ID: v.ID, Paths: v.Path, Into: v.Into,
            Checksum: v.Checksum, Policy: c.policy,
        }, c.progress)
        if result != nil {
            return *result, err
        }
        return nil, err
    case "clean":
        if !g.Clean.DryRun && !g.Clean.Yes && !c.interactiveInput() {
            if c.ui && !c.options.Interactive {
                return nil, fault.Invalid("--interactive", "invalid_value", "ui_terminal_required")
            }
            return nil, fault.Invalid("--yes", "missing_argument", "clean_confirmation_required")
        }
        preview, err := c.app.Projects.PrepareClean(ctx, client.CleanInput{
            IDs: g.Clean.IDs, PrepareRunner: !g.Clean.DryRun, Force: g.Clean.Force, Policy: c.policy,
        })
        if err != nil || g.Clean.DryRun {
            return preview, err
        }
        if !g.Clean.Yes {
            fmt.Fprintln(p.err, p.locale.Text("clean_scope", map[string]any{"Count": len(preview.Runs)}))
            printClean(p.err, preview, p.locale)
            yes, err := c.input.Confirm(ctx, p.locale.Text("clean_confirm"), "", false, p.locale.Text("yes"), p.locale.Text("no"))
            if err != nil {
                return preview, err
            }
            if !yes {
                return preview, fault.New("CLEAN_CANCELED", "clean_canceled", nil)
            }
        }
        return c.app.Projects.ExecuteClean(ctx, preview, c.policy)
    case "exec":
        return c.exec(ctx)
    case "ssh":
        if p.json {
            return nil, fault.New("BAD_CONFIG", "interactive_json", nil)
        }
        if !c.options.Interactive {
            return nil, fault.New("BAD_CONFIG", "interactive_terminal", nil)
        }
        return nil, c.app.Machines.SSH(ctx, g.Target, g.SSH.WorkdirOf, client.Streams{In: c.options.In, Out: p.out, Err: p.err}, c.progress)
    case "forward":
        if p.json {
            return nil, fault.New("BAD_CONFIG", "forward_json", nil)
        }
        return nil, c.app.Machines.Forward(ctx, deref(g.Target), g.Forward.Port, g.Forward.LocalPort, c.policy, p.err, c.progress)
    }
    if strings.HasPrefix(path, "cloud ") {
        return c.cloud(ctx, path)
    }
    if strings.HasPrefix(path, "queue ") {
        return c.queue(ctx, path)
    }
    return nil, fault.New("BAD_CONFIG", "invalid_command", nil)
}

func (c *invocation) progress(event client.Progress) {
    p := c.output
    if p.json {
        return
    }
    key := event.Stage + "_progress"
    switch event.Stage {
    case "sync":
        key = "sync_start"
    case "push_directory":
        fmt.Fprintln(p.err, p.locale.Text(event.Stage, map[string]any{"Path": event.Path}))
        return
    case "ssh_workdir":
        fmt.Fprintln(p.err, p.locale.Text("ssh_workdir_opening", map[string]any{"Path": event.Path}))
        return
    case "run_accepted":
        key = "run_accepted"
    case "forward":
        fmt.Fprintln(p.err, p.locale.Text("forward_opening", map[string]any{"Target": event.Target, "Value": fmt.Sprintf("127.0.0.1:%d -> 127.0.0.1:%d", event.Count, c.grammar.Forward.Port)}))
        return
    default:
        if strings.HasPrefix(event.Stage, "run_") {
            key = "run_progress_" + strings.TrimPrefix(event.Stage, "run_")
        }
    }
    fmt.Fprintln(p.err, p.locale.TextOrFallback(key, event.Stage, map[string]any{"Target": event.Target, "Count": event.Count, "ID": event.RunID}))
}

func (c *invocation) exec(ctx context.Context) (any, error) {
    args, err := commandArgs(c.grammar.Exec.Argv, true)
    if err != nil {
        return nil, err
    }
    p := c.output
    streams := client.Streams{In: c.options.In, Out: p.out, Err: p.err}
    if p.json {
        lock := &sync.Mutex{}
        encoder := json.NewEncoder(p.out)
        streams.Out = &execOutput{encoder: encoder, lock: lock, stream: "stdout", writeErr: &p.writeErr}
        streams.Err = &execOutput{encoder: encoder, lock: lock, stream: "stderr", writeErr: &p.writeErr}
    }
    result, err := c.app.Machines.Exec(ctx, client.ExecInput{
        Target: c.grammar.Target, WorkdirOf: c.grammar.Exec.WorkdirOf,
        CWD: c.grammar.Exec.CWD, Args: args, Policy: c.policy,
    }, streams)
    if !p.json {
        return nil, err
    }
    if err != nil && result.Target == "" && result.Status == "" {
        return nil, err
    }
    end := execResult{Type: "end", Target: result.Target, ExecResult: result.ExecResult}
    if err != nil {
        end.Type = "error"
        return end, err
    }
    return end, nil
}

func commandArgs(args []string, required bool) ([]string, error) {
    if len(args) > 0 && args[0] == "--" {
        args = args[1:]
    } else if len(args) > 0 {
        return nil, fault.Invalid("--", "missing_argument", "run_command")
    }
    if required && len(args) == 0 {
        return nil, fault.Invalid("command", "missing_argument", "exec_command")
    }
    return args, nil
}

func writeLog(out io.Writer, v execution.View) error {
    if v.Log == nil {
        return nil
    }
    n, err := io.WriteString(out, v.Log.Text)
    if err == nil && n != len(v.Log.Text) {
        return io.ErrShortWrite
    }
    return err
}

func deref[T any](p *T) (v T) {
    if p != nil {
        return *p
    }
    return v
}

// complete is for operations that have no meaningful partial public result.
func complete[T any](result T, err error) (any, error) {
    if err != nil {
        return nil, err
    }
    return result, nil
}
