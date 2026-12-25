// Package coordinator dispatches reserved queue entries with single-attempt execution.
// It does not supervise processes or interpret workload semantics.
package coordinator

import (
    "cmp"
    "context"
    "time"

    queuestate "github.com/elebirds/loaf/internal/state/queue"
)

// Outcome contains only verified execution facts for the fixed Run.
type Outcome struct {
    Accepted bool
    Terminal bool
    Code     string
}

// Runs is owned by this dispatch consumer; an adapter reuses the Run supervisor.
type Runs interface {
    Launch(context.Context, queuestate.Entry) Outcome
    Observe(context.Context, queuestate.Entry) Outcome
}

// Coordinator has one OS lifetime owner. Its transactions never span Runs calls.
type Coordinator struct {
    Store *queuestate.Store
    Runs  Runs
}

// IdleShutdownReady rechecks the policy and all unfinished admissions after the
// remote caller has excluded new project activity. Zero means keep running.
func (c Coordinator) IdleShutdownReady(ctx context.Context, idle time.Duration) (time.Duration, error) {
    status, err := c.Store.Status(ctx)
    threshold := time.Duration(status.IdleShutdownMillis) * time.Millisecond
    if err != nil || status.Paused || threshold <= 0 || idle < threshold {
        return 0, err
    }
    unfinished, err := c.Store.HasUnfinished(ctx)
    if err != nil || unfinished {
        return 0, err
    }
    return threshold, nil
}

// Tick reconciles existing reservations before admitting new work.
// A persisted attempted launch is observed only, never replayed.
func (c Coordinator) Tick(ctx context.Context) error {
    active, err := c.Store.Active(ctx)
    if err != nil {
        return err
    }
    for _, e := range active {
        if err = ctx.Err(); err != nil {
            return err
        }
        if !e.Attempted {
            err = c.launch(ctx, e)
        } else {
            err = c.recordOutcome(ctx, e.Request.RunID, c.Runs.Observe(ctx, e), "QUEUE_EXECUTION_UNCONFIRMED")
        }
        if err != nil {
            return err
        }
    }
    if err = ctx.Err(); err != nil {
        return err
    }
    selected, err := c.Store.Reserve(ctx)
    if err != nil {
        return err
    }
    for _, e := range selected {
        if err = ctx.Err(); err != nil {
            return err
        }
        if err = c.launch(ctx, e); err != nil {
            return err
        }
    }
    return nil
}

func (c Coordinator) launch(ctx context.Context, e queuestate.Entry) error {
    if err := ctx.Err(); err != nil {
        return err
    }
    attempted, err := c.Store.MarkAttempted(ctx, e.Request.RunID)
    if err != nil {
        return err
    }
    return c.recordOutcome(ctx, e.Request.RunID, c.Runs.Launch(ctx, attempted), "QUEUE_DISPATCH_UNCONFIRMED")
}

func (c Coordinator) recordOutcome(ctx context.Context, id string, outcome Outcome, unconfirmedCode string) error {
    switch {
    case outcome.Accepted:
        _, err := c.Store.Confirm(ctx, id, outcome.Terminal)
        return err
    case outcome.Terminal:
        _, err := c.Store.Fail(ctx, id, cmp.Or(outcome.Code, "QUEUE_RUN_FAILED"))
        return err
    default:
        // Keep the reservation until execution reaches a verified outcome.
        _, err := c.Store.Unconfirmed(ctx, id, cmp.Or(outcome.Code, unconfirmedCode))
        return err
    }
}
