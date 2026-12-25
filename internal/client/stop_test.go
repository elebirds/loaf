package client

import (
    "context"
    "errors"
    "slices"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

type batchStopRemote struct {
    execution.Remote
    t        *testing.T
    controls []string
    failedID string
}

func (r *batchStopRemote) Control(_ context.Context, target config.Target, _ string, req wire.Request, _ bool) (*wire.RunRecord, error) {
    r.controls = append(r.controls, req.RunID)
    if req.Action != "stop" || target.Destination != "original" || req.GraceMillis == nil || *req.GraceMillis != 0 {
        r.t.Fatalf("stop lost bound target or explicit zero grace: target=%+v request=%+v", target, req)
    }
    if req.RunID == r.failedID {
        return nil, &ssh.RemoteError{Code: "STOP_UNCONFIRMED"}
    }
    return &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "running", SupervisorPID: 12}, nil
}

func (r *batchStopRemote) Observe(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
    return wire.Observation{Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "stopped", Reason: "USER_STOPPED"}}, nil
}

func TestStopManyValidatesAllIDsAndKeepsIndependentOutcomes(t *testing.T) {
    c, refs, _ := pullPlanFixture(t)
    t.Cleanup(func() { c.State.Close() })
    c.Runs.Observations = c.State
    terminal := refs[0]
    pending := refs[1]
    failed := pending
    failed.ID = "r_000000000000000000000003"
    if err := c.State.SaveRun(t.Context(), failed); err != nil {
        t.Fatal(err)
    }
    if err := c.State.SaveRunObservation(t.Context(), terminal.ProjectID, terminal.ID, task.RunObservation{
        Last: &task.ObservedRun{Status: "succeeded", ObservedAt: time.Now().UTC()},
    }); err != nil {
        t.Fatal(err)
    }
    remote := &batchStopRemote{t: t, failedID: failed.ID}
    c.Runs.Remote = remote
    _, err := c.StopMany(t.Context(), StopInput{IDs: []string{pending.ID, "missing"}}, nil)
    if err == nil || len(remote.controls) != 0 {
        t.Fatalf("invalid selection sent a stop: %v %v", remote.controls, err)
    }
    _, err = c.StopMany(t.Context(), StopInput{IDs: []string{pending.ID, pending.ID}}, nil)
    if err == nil || len(remote.controls) != 0 {
        t.Fatalf("duplicate IDs sent a stop: %v %v", remote.controls, err)
    }
    got, err := c.StopMany(t.Context(), StopInput{IDs: []string{terminal.ID, failed.ID, pending.ID}, Grace: new("0s")}, nil)
    var f *fault.Error
    res := got.Batch
    if res == nil || res.Selected != 3 || res.Stopped != 1 || res.AlreadyTerminal != 1 || res.Failed != 1 ||
        !errors.As(err, &f) || f.Code != "STOP_UNCONFIRMED" || !slices.Equal(remote.controls, []string{failed.ID, pending.ID}) {
        t.Fatalf("wrong batch: %+v controls=%v err=%v", res, remote.controls, err)
    }
    for i, want := range []struct{ id, outcome string }{
        {terminal.ID, "already_terminal"}, {failed.ID, "failed"}, {pending.ID, "stopped"},
    } {
        if row := res.Runs[i]; row.Result.ID != want.id || row.Outcome != want.outcome || (row.Error != nil) != (want.outcome == "failed") {
            t.Fatalf("row %d: %+v, want %+v", i, row, want)
        }
    }
}

func TestStopManyCancelsOnlyExplicitQueuedRuns(t *testing.T) {
    q, remote, _, _, _ := queueClientFixture(t)
    var ids, runs []string
    for _, tag := range []string{"sweep", "sweep", "sweep"} {
        result, err := q.Projects.Run(t.Context(), RunInput{Queue: new(true), Tags: []string{tag}}, RunFeedback{})
        if err != nil || result.Run == nil {
            t.Fatal(result, err)
        }
        ids = append(ids, result.Run.QueueRequestID)
        runs = append(runs, result.Run.ID)
    }
    got, err := q.Projects.StopMany(t.Context(), StopInput{IDs: []string{runs[0], runs[2]}}, nil)
    if err != nil || got.Batch == nil || got.Batch.Stopped != 2 || got.Batch.Selected != 2 {
        t.Fatalf("explicit stop: %+v %v", got.Batch, err)
    }
    for i, want := range []string{"canceled", "queued", "canceled"} {
        entry, err := remote.store.Entry(t.Context(), ids[i])
        if err != nil || entry.Request.State != want || entry.Request.AttemptedAt != nil {
            t.Fatalf("queue row %d: %+v %v", i, entry.Request, err)
        }
    }
}
