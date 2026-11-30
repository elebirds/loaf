package run

import (
    "context"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/queue"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

// A missing callback fails the test if the workflow makes an unexpected call.
type remoteStub struct {
    control     func(context.Context, config.Target, string, wire.Request, bool) (*wire.RunRecord, error)
    observe     func(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error)
    statusBatch func(context.Context, config.Target, string, wire.Request, bool) (map[string]*wire.RunRecord, map[string]string, error)
    follow      func(context.Context, config.Target, string, wire.Request, bool, func(wire.LogEvent) error) error
}

func (r remoteStub) Control(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (*wire.RunRecord, error) {
    return r.control(ctx, target, runner, req, batch)
}

func (r remoteStub) Observe(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (wire.Observation, error) {
    return r.observe(ctx, target, runner, req, batch)
}

func (r remoteStub) StatusBatch(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (map[string]*wire.RunRecord, map[string]string, error) {
    return r.statusBatch(ctx, target, runner, req, batch)
}

func (r remoteStub) Follow(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool, emit func(wire.LogEvent) error) error {
    return r.follow(ctx, target, runner, req, batch, emit)
}

func observedRun(status string, err error) remoteStub {
    return remoteStub{observe: func(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
        completed := time.Now().UTC()
        return wire.Observation{Record: &wire.RunRecord{
            FormatVersion: wire.FormatVersion, Request: req, Status: status, Phase: "command",
            CreatedAt: completed.Add(-time.Second), CompletedAt: &completed, ExitCode: new(7), SupervisorPID: 123,
        }}, err
    }}
}

func followEvents(events []wire.LogEvent) func(context.Context, config.Target, string, wire.Request, bool, func(wire.LogEvent) error) error {
    return func(_ context.Context, _ config.Target, _ string, _ wire.Request, _ bool, emit func(wire.LogEvent) error) error {
        for _, event := range events {
            if err := emit(event); err != nil {
                return err
            }
        }
        return nil
    }
}

type queueObserverStub struct {
    observe func(context.Context, task.RunRef, bool) (*queue.Request, error)
    list    func(context.Context, []task.RunRef, bool) (map[string]queue.Request, error)
    cancel  func(context.Context, task.RunRef, bool) (*queue.Request, error)
}

func (q queueObserverStub) ObserveQueue(ctx context.Context, ref task.RunRef, batch bool) (*queue.Request, error) {
    return q.observe(ctx, ref, batch)
}

func (q queueObserverStub) ListQueue(ctx context.Context, refs []task.RunRef, batch bool) (map[string]queue.Request, error) {
    return q.list(ctx, refs, batch)
}

func (q queueObserverStub) CancelQueuedRun(ctx context.Context, ref task.RunRef, batch bool) (*queue.Request, error) {
    return q.cancel(ctx, ref, batch)
}

type runIndexStub struct {
    RunIndex
    save func(context.Context, task.RunRef) error
}

func (i runIndexStub) SaveRun(ctx context.Context, ref task.RunRef) error {
    return i.save(ctx, ref)
}

func failRunSave(index RunIndex, at int) runIndexStub {
    saves := 0
    return runIndexStub{RunIndex: index, save: func(ctx context.Context, ref task.RunRef) error {
        saves++
        if saves == at {
            return fault.New("BAD_CONFIG", "run_state", nil)
        }
        return index.SaveRun(ctx, ref)
    }}
}
