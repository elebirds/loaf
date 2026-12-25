package cli

import (
    "context"
    "fmt"
    "io"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/i18n"
    "github.com/elebirds/loaf/internal/queue"
)

func (c *invocation) queue(ctx context.Context, path string) (any, error) {
    if c.app == nil || c.app.Queue == nil {
        return nil, fault.New("QUEUE_UNAVAILABLE", "queue_operation_failed", map[string]any{"Code": "QUEUE_UNAVAILABLE"})
    }
    g := c.grammar
    switch path {
    case "queue list":
        return c.app.Queue.List(ctx, client.QueueListInput{
            Target: g.Target,
            Limit:  g.Queue.List.Limit,
            Policy: c.policy,
        })
    case "queue enable":
        v := g.Queue.Enable
        return c.app.Queue.Enable(ctx, client.QueueEnableInput{
            Target:       g.Target,
            Slots:        v.Slots,
            GPUs:         v.GPUs.Values,
            GPUsPerSlot:  v.GPUsPerSlot,
            IdleShutdown: v.IdleShutdown,
            Policy:       c.policy,
        })
    case "queue disable":
        return c.app.Queue.Disable(ctx, g.Target, c.policy)
    case "queue pause":
        return c.app.Queue.SetPaused(ctx, client.QueuePauseInput{
            Target: g.Target,
            Paused: true,
            Policy: c.policy,
        })
    case "queue resume":
        return c.app.Queue.SetPaused(ctx, client.QueuePauseInput{
            Target: g.Target,
            Paused: false,
            Policy: c.policy,
        })
    case "queue reset":
        return c.app.Queue.Reset(ctx, client.QueueResetInput{
            Target: g.Target,
            Policy: c.policy,
        })
    default:
        return nil, fault.New("BAD_CONFIG", "invalid_command", nil)
    }
}

func printQueue(out io.Writer, data any, l *i18n.Localizer) (bool, error) {
    r, ok := data.(queue.Result)
    if !ok {
        return false, nil
    }
    if r.Status != nil {
        s := r.Status
        state := l.Text("queue_active")
        if s.Slots == 0 {
            state = l.Text("queue_disabled")
        } else if s.Paused {
            state = l.Text("queue_paused")
        }
        fmt.Fprintln(out, l.Text("queue_status", map[string]any{
            "Target": r.Target,
            "Count":  s.Reserved,
            "Total":  s.Slots,
            "Queued": s.Queued,
            "State":  state,
        }))
        if !s.Paused && !s.CoordinatorRunning && (s.Queued > 0 || s.Reserved > 0) {
            fmt.Fprintln(out, l.Text("queue_resume_hint"))
        }
        if len(s.GPUs) > 0 || s.GPUsPerSlot > 0 {
            perSlot := s.GPUsPerSlot
            if perSlot <= 0 {
                perSlot = 1
            }
            fmt.Fprintln(out, l.Text("queue_gpu_slots", map[string]any{
                "Value": strings.Join(s.GPUs, ","),
                "Count": perSlot,
            }))
        }
        if s.IdleShutdownMillis > 0 {
            d := time.Duration(s.IdleShutdownMillis) * time.Millisecond
            fmt.Fprintln(out, l.Text("queue_idle_shutdown", map[string]any{"Value": d.String()}))
        }
    }
    for _, req := range r.Requests {
        printQueueRequest(out, req, l)
    }
    if r.Request != nil {
        printQueueRequest(out, *r.Request, l)
    }
    if r.Status != nil && len(r.Requests) == 0 && r.Request == nil && r.Status.Queued == 0 && r.Status.Reserved == 0 {
        fmt.Fprintln(out, l.Text("queue_empty"))
    }
    if r.HasMore {
        fmt.Fprintln(out, l.Text("queue_truncated"))
    }
    return true, nil
}

func printQueueRequest(out io.Writer, req queue.Request, l *i18n.Localizer) {
    project := req.ProjectName
    if project == "" || !displayableCommandWord(project) {
        project = req.ProjectID
    }
    fmt.Fprintf(out, "%s  %s", req.RunID, project)
    if req.JobKey != "" {
        fmt.Fprintf(out, "  %s", req.JobKey)
    }
    fmt.Fprintf(out, "  %s", localizedQueueState(req.State, l))
    printQueueOrder(out, req, l)
    if len(req.GPUIDs) > 0 {
        fmt.Fprintf(out, "  GPU=%s", strings.Join(req.GPUIDs, ","))
    }
    if req.ReasonCode != "" {
        fmt.Fprintf(out, "  %s", req.ReasonCode)
    }
    fmt.Fprintln(out)
}

func printQueueOrder(out io.Writer, req queue.Request, l *i18n.Localizer) {
    if req.Priority != 0 {
        fmt.Fprintf(out, "  %s", l.Text("queue_priority", map[string]any{"Value": req.Priority}))
    }
    if req.Position != nil {
        fmt.Fprintf(out, "  %s", l.Text("queue_position", map[string]any{"Value": *req.Position}))
    }
}

func localizedQueueState(state string, l *i18n.Localizer) string {
    if state == "" {
        return ""
    }
    return l.TextOrFallback("queue_state_"+state, state)
}
