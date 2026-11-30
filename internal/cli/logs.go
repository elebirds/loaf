package cli

import (
    "context"
    "errors"
    "fmt"

    "github.com/elebirds/loaf/internal/cli/prompt"
    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/wire"
)

func (c *invocation) logs(ctx context.Context) (any, error) {
    v, p := c.grammar.Logs, c.output
    in := client.LogsInput{ID: v.ID, Tail: v.Tail, Follow: v.Follow, Policy: c.policy}
    started, ended := false, false
    feedback := client.LogsFeedback{Emit: func(view execution.View, kind string) error {
        if p.json {
            return p.stream(struct {
                Type string         `json:"type"`
                Run  execution.View `json:"run"`
            }{kind, view})
        }
        if !started {
            started = true
            if _, err := fmt.Fprintln(p.err, p.locale.Text("ux_e_following", map[string]any{"ID": view.ID, "Target": view.Target, "Mode": p.locale.Text("ux_e_read_tail")})); err != nil {
                return err
            }
        }
        if err := writeLog(p.out, view); err != nil {
            return err
        }
        if kind == "end" {
            ended = true
        }
        return nil
    }}
    var result client.LogsResult
    err := c.input.WithNative(ctx, func() error {
        var callErr error
        result, callErr = c.app.Projects.Logs(ctx, in, feedback)
        if callErr == nil && !p.json && !in.Follow {
            if writeErr := writeLog(p.out, result.View); writeErr != nil {
                return writeErr
            }
            if result.View.Log != nil && result.View.Log.Truncated {
                _, callErr = fmt.Fprintln(p.err, p.locale.Text("logs_truncated"))
            }
        }
        return callErr
    })
    if v.Follow {
        if p.json {
            if err != nil {
                if result.View.ID == "" {
                    return nil, err
                }
                return struct {
                    Type string         `json:"type"`
                    Run  execution.View `json:"run"`
                }{"error", result.View}, err
            }
            return nil, nil
        }
        if err == nil {
            key := "ux_e_eof"
            if ended {
                key = "ux_e_follow_done"
            }
            err = errors.Join(printLine(p.err, p.locale.Text(key)), c.printLogOutcome(result.View))
        } else if !logCanceled(ctx, err) {
            err = errors.Join(err, c.printLogOutcome(result.View))
        }
        return nil, err
    }
    if p.json {
        return result.View, err
    }
    return nil, err
}

func logCanceled(ctx context.Context, err error) bool {
    if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, prompt.ErrCanceled) {
        return true
    }
    var f *fault.Error
    return errors.As(err, &f) && (f.Code == "OBSERVATION_CANCELED" || f.Code == "OPERATION_CANCELED")
}

func (c *invocation) printLogOutcome(v execution.View) error {
    p := c.output
    if wire.Terminal(v.Status) {
        text := p.locale.Text("ux_e_outcome", map[string]any{"ID": v.ID, "Outcome": localizedRunState(v.Status, p.locale)})
        if v.ExitCode != nil {
            text += " · " + p.locale.Text("run_exit", map[string]any{"Value": *v.ExitCode})
        }
        return printLine(p.err, text)
    }
    return nil
}

func printLine(w interface{ Write([]byte) (int, error) }, text string) error {
    _, err := fmt.Fprintln(w, text)
    return err
}
