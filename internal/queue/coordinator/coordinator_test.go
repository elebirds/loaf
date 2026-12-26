package coordinator

import (
    "context"
    "path/filepath"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/queue"
    queuestate "github.com/elebirds/loaf/internal/state/queue"
    "github.com/elebirds/loaf/internal/wire"
)

type runs struct {
    launches         []string
    outcome          map[string]Outcome
    loseConfirmation bool
}

func (r *runs) Launch(_ context.Context, e queuestate.Entry) Outcome {
    r.launches = append(r.launches, e.Request.RunID)
    if r.loseConfirmation {
        return Outcome{}
    }
    return Outcome{Accepted: true}
}
func (r *runs) Observe(_ context.Context, e queuestate.Entry) Outcome {
    return r.outcome[e.Request.RunID]
}

func TestRestartNeverReplaysAttemptedLaunchAndRetainsCapacity(t *testing.T) {
    ctx := context.Background()
    path := filepath.Join(t.TempDir(), "queue", "state.sqlite3")
    identity := queuestate.Identity{Host: "host-uid"}
    s, err := queuestate.Open(ctx, path, identity, true)
    if err != nil {
        t.Fatal(err)
    }
    if _, err := s.ConfigureOptions(t.Context(), 1, nil, 0, nil); err != nil {
        t.Fatal(err)
    }
    for _, id := range []string{"r_1", "r_2"} {
        now := time.Now().UTC()
        _, err = s.Enqueue(ctx, queue.Request{FormatVersion: 1, RunID: id, ProjectID: "project", TargetID: s.TargetID, CreatedAt: now}, wire.Request{Version: "test", Root: "/tmp/project", Args: []string{"command"}})
        if err != nil {
            t.Fatal(err)
        }
    }
    adapter := &runs{loseConfirmation: true, outcome: map[string]Outcome{}}
    c := Coordinator{Store: s, Runs: adapter}
    if err = c.Tick(ctx); err != nil {
        t.Fatal(err)
    }
    pending, err := s.Run(ctx, "r_1")
    if err != nil || pending.Request.State != "unconfirmed" || pending.Request.ReasonCode != "QUEUE_DISPATCH_UNCONFIRMED" {
        t.Fatalf("uncertain dispatch: %+v %v", pending, err)
    }
    s.Close()
    s, err = queuestate.Open(ctx, path, identity, true)
    if err != nil {
        t.Fatal(err)
    }
    defer s.Close()
    c.Store = s
    if err = c.Tick(ctx); err != nil {
        t.Fatal(err)
    }
    if len(adapter.launches) != 1 {
        t.Fatalf("uncertain launch replayed: %v", adapter.launches)
    }
    status, _ := s.Status(ctx)
    if status.Reserved != 1 || status.Queued != 1 {
        t.Fatalf("uncertainty released slot: %+v", status)
    }
    adapter.loseConfirmation = false
    adapter.outcome["r_1"] = Outcome{Accepted: true, Terminal: true}
    if err = c.Tick(ctx); err != nil {
        t.Fatal(err)
    }
    if len(adapter.launches) != 2 || adapter.launches[1] != "r_2" {
        t.Fatalf("did not dispatch successor after verified terminal: %v", adapter.launches)
    }
}

func TestObservationFailureDoesNotRevokeConfirmedAdmission(t *testing.T) {
    ctx := context.Background()
    s, err := queuestate.Open(ctx, filepath.Join(t.TempDir(), "queue", "state.sqlite3"), queuestate.Identity{Host: "host"}, true)
    if err != nil {
        t.Fatal(err)
    }
    defer s.Close()
    if _, err := s.ConfigureOptions(t.Context(), 1, nil, 0, nil); err != nil {
        t.Fatal(err)
    }
    for _, id := range []string{"r_1", "r_2"} {
        now := time.Now().UTC()
        _, err = s.Enqueue(ctx, queue.Request{FormatVersion: 1, RunID: id, ProjectID: "project", TargetID: s.TargetID, CreatedAt: now}, wire.Request{Version: "test", Root: "/tmp/project", Args: []string{"command"}})
        if err != nil {
            t.Fatal(err)
        }
    }
    adapter := &runs{outcome: map[string]Outcome{}}
    c := Coordinator{Store: s, Runs: adapter}
    if err = c.Tick(ctx); err != nil {
        t.Fatal(err)
    }
    accepted, err := s.Run(ctx, "r_1")
    if err != nil || accepted.Request.State != "submitted" {
        t.Fatalf("missing confirmed admission: %+v %v", accepted, err)
    }
    // A later unreachable/unknown observation must hold capacity and request
    // attention without rewriting the already-confirmed dispatch as uncertain.
    if err = c.Tick(ctx); err != nil {
        t.Fatal(err)
    }
    observed, err := s.Run(ctx, "r_1")
    status, _ := s.Status(ctx)
    if err != nil || observed.Request.State != "submitted" || observed.Request.ReasonCode != "QUEUE_EXECUTION_UNCONFIRMED" || status.Reserved != 1 || status.Queued != 1 || len(adapter.launches) != 1 || !observed.Request.AttemptedAt.Equal(*accepted.Request.AttemptedAt) {
        t.Fatalf("confirmed fact lost: %+v %+v %v", observed, status, err)
    }
}

type failingLaunchRuns struct {
    launches      []string
    launchOutcome map[string]Outcome
    obsOutcome    map[string]Outcome
}

func (r *failingLaunchRuns) Launch(_ context.Context, e queuestate.Entry) Outcome {
    r.launches = append(r.launches, e.Request.RunID)
    if out, ok := r.launchOutcome[e.Request.RunID]; ok {
        return out
    }
    return Outcome{Accepted: true}
}

func (r *failingLaunchRuns) Observe(_ context.Context, e queuestate.Entry) Outcome {
    if out, ok := r.obsOutcome[e.Request.RunID]; ok {
        return out
    }
    return Outcome{Accepted: true}
}

func TestPermanentRejectionReleasesSlotForNextQueuedJob(t *testing.T) {
    ctx := context.Background()
    s, err := queuestate.Open(ctx, filepath.Join(t.TempDir(), "queue", "state.sqlite3"), queuestate.Identity{Host: "host"}, true)
    if err != nil {
        t.Fatal(err)
    }
    defer s.Close()
    if _, err := s.ConfigureOptions(t.Context(), 1, nil, 0, nil); err != nil {
        t.Fatal(err)
    }
    for _, id := range []string{"r_1", "r_2", "r_3"} {
        now := time.Now().UTC()
        _, err = s.Enqueue(ctx, queue.Request{FormatVersion: 1, RunID: id, ProjectID: "project", TargetID: s.TargetID, CreatedAt: now}, wire.Request{Version: "test", Root: "/tmp/project", Args: []string{"command"}})
        if err != nil {
            t.Fatal(err)
        }
    }
    adapter := &failingLaunchRuns{
        launchOutcome: map[string]Outcome{
            "r_1": {Terminal: true, Code: "RUN_CLEANED"},
        },
        obsOutcome: map[string]Outcome{
            "r_2": {Terminal: true, Code: "RUN_NOT_FOUND"},
        },
    }
    c := Coordinator{Store: s, Runs: adapter}
    // Tick 1: r_1 fails permanently on Launch -> slot released immediately.
    if err = c.Tick(ctx); err != nil {
        t.Fatal(err)
    }
    e1, err := s.Run(ctx, "r_1")
    if err != nil || e1.Request.State != "completed" || e1.Request.ReasonCode != "RUN_CLEANED" {
        t.Fatalf("r_1 not released: %+v err=%v", e1, err)
    }
    // Tick 2: r_2 is dispatched and accepted.
    if err = c.Tick(ctx); err != nil {
        t.Fatal(err)
    }
    if len(adapter.launches) != 2 || adapter.launches[1] != "r_2" {
        t.Fatalf("r_2 was not dispatched after r_1 permanent rejection: %v", adapter.launches)
    }
    // Tick 3: r_2 observes permanent RUN_NOT_FOUND -> slot released and r_3 dispatched.
    if err = c.Tick(ctx); err != nil {
        t.Fatal(err)
    }
    e2, err := s.Run(ctx, "r_2")
    if err != nil || e2.Request.State != "completed" || e2.Request.ReasonCode != "RUN_NOT_FOUND" {
        t.Fatalf("r_2 not released on permanent observe error: %+v err=%v", e2, err)
    }
    if len(adapter.launches) != 3 || adapter.launches[2] != "r_3" {
        t.Fatalf("r_3 was not dispatched: %v", adapter.launches)
    }
}
