package run

import (
    "context"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/queue"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

type queuedObservation struct {
    Remote
    record *wire.RunRecord
}

type queueObserverFunc struct {
    QueueObserver
    observe func() *queue.Request
}

func (f queueObserverFunc) ObserveQueue(context.Context, task.RunRef, bool) (*queue.Request, error) {
    return f.observe(), nil
}

func TestWaitCompletesWhenQueueDispatchFailedBeforeRunExisted(t *testing.T) {
    for _, reason := range []string{"START_FAILED", "HOST_REBOUND", ""} {
        t.Run("reason="+reason, func(t *testing.T) {
            service, input, _, _ := executionFixture(t)
            state := service.Index.(*local.Store)
            service.Observations = state
            now := time.Now().UTC()
            ref := task.RunRef{
                ID: "r_000000000000000000000001", ProjectID: input.Project.ID, Target: input.Target, Connection: input.Connection,
                RemoteDir: "/remote/project", Runner: "/remote/runner", QueueRequestID: "q_000000000000000000000001",
                Version: wire.Version, CreatedAt: now, Submission: "queued",
            }
            if err := state.SaveRun(t.Context(), ref); err != nil {
                t.Fatal(err)
            }
            admission := &queue.Request{
                ID: ref.QueueRequestID, RunID: ref.ID, State: "completed", ReasonCode: reason, UpdatedAt: now, AttemptedAt: &now,
            }
            if reason == "HOST_REBOUND" {
                admission.AttemptedAt = nil // Reset also completes reserved but unattempted donor work.
            }
            service.Queue = queueObserverFunc{observe: func() *queue.Request { return admission }}
            service.Remote = observeFuncRemote(func(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error) {
                return wire.Observation{}, &ssh.RemoteError{Code: "RUN_NOT_FOUND"}
            })
            if reason == "" {
                got, err := service.ObserveLifecycle(t.Context(), ref, 0, 0, true)
                if err == nil || got.QueryError != "RUN_NOT_FOUND" || wire.Terminal(got.Status) {
                    t.Fatalf("missing run with no failure reason was treated as terminal: %+v %v", got, err)
                }
                return
            }
            waited, err := service.Wait(t.Context(), []task.RunRef{ref}, time.Second, true, nil)
            if err != nil || waited.TimedOut || waited.Completed != 1 || waited.Pending != 0 {
                t.Fatalf("wait missed the terminal queue failure: %+v %v", waited, err)
            }
            result := waited.Runs[0]
            if result.Status != "failed" || result.Reason != reason || result.QueueState() != "completed" ||
                result.Submission != "queued" || result.CompletedAt == nil || !result.CompletedAt.Equal(now) || result.QueryError != "" {
                t.Fatalf("incorrect terminal projection: %+v", result)
            }
            history, err := state.RunObservation(ref.ProjectID, ref.ID)
            if err != nil || history.Last == nil || history.Last.Reason != reason || history.Failure != nil {
                t.Fatalf("queue rejection was not saved as an outcome: %+v %v", history, err)
            }
        })
    }
}

func TestObserveLifecycleDoesNotObserveRunWhileDispatching(t *testing.T) {
    for _, tc := range []struct {
        name   string
        wait   time.Duration
        settle bool
    }{
        {name: "snapshot"},
        {name: "expires_while_dispatching", wait: 30 * time.Millisecond},
        {name: "waits_for_submission", wait: 5 * time.Second, settle: true},
    } {
        t.Run(tc.name, func(t *testing.T) {
            service, input, _, _ := executionFixture(t)
            state := service.Index.(*local.Store)
            t.Cleanup(func() { state.Close() })
            service.Observations = state
            now := time.Now().UTC()
            ref := task.RunRef{
                ID: "r_000000000000000000000001", ProjectID: input.Project.ID, Target: input.Target, Connection: input.Connection,
                RemoteDir: "/remote/project", Runner: "/remote/runner", QueueRequestID: "q_000000000000000000000001",
                Version: wire.Version, CreatedAt: now, Submission: "queued",
            }
            if err := state.SaveRun(t.Context(), ref); err != nil {
                t.Fatal(err)
            }
            shows, observes := 0, 0
            service.Queue = queueObserverFunc{observe: func() *queue.Request {
                shows++
                state := "dispatching"
                if tc.settle && shows > 1 {
                    state = "submitted"
                }
                return &queue.Request{ID: ref.QueueRequestID, RunID: ref.ID, State: state, AttemptedAt: &now}
            }}
            service.Remote = observeFuncRemote(func(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
                observes++
                if !tc.settle || shows != 2 || req.WaitMillis <= 0 {
                    t.Fatalf("status RPC before dispatch settled or without a budget: shows=%d wait=%d", shows, req.WaitMillis)
                }
                req.QueueRequestID, req.AttemptedAt = ref.QueueRequestID, &now
                return wire.Observation{Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "running", SupervisorPID: 42}}, nil
            })
            got, err := service.ObserveLifecycle(t.Context(), ref, tc.wait, 0, true)
            if tc.settle {
                if err != nil || observes != 1 || got.Status != "running" || got.Submission != "submitted" {
                    t.Fatalf("live Run after dispatch: %+v %v", got, err)
                }
            } else if err != nil || shows != 1 || observes != 0 || got.Status != "queued" || got.QueueState() != "dispatching" || !got.ObservedAt.IsZero() {
                t.Fatalf("pending dispatch should be a queue snapshot: %+v %v", got, err)
            }
        })
    }
}

func (q queuedObservation) Observe(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error) {
    return wire.Observation{Record: q.record}, nil
}

func TestObserveConfirmsOnlyBoundQueuedAdmissionAndRealAttempt(t *testing.T) {
    for _, mode := range []string{"confirmed", "unknown_after_accept", "different_queue", "missing_attempt", "not_accepted", "prepared_without_queue", "direct_preparing", "save_failed"} {
        t.Run(mode, func(t *testing.T) {
            service, input, _, _ := executionFixture(t)
            state := service.Index.(*local.Store)
            service.Observations = state
            ref := task.RunRef{ID: "r_000000000000000000000001", ProjectID: input.Project.ID, Target: input.Target, Connection: input.Connection, RemoteDir: "/remote/project", Runner: "/remote/runner", Version: wire.Version, QueueRequestID: "q_000000000000000000000001", CreatedAt: time.Now().UTC(), Submission: "preparing"}
            if mode == "direct_preparing" {
                ref.QueueRequestID = ""
            }
            if err := state.SaveRun(context.Background(), ref); err != nil {
                t.Fatal(err)
            }
            attempted := time.Now().UTC().Add(-time.Minute)
            req := request(ref, 0, 100)
            req.QueueRequestID, req.AttemptedAt = ref.QueueRequestID, &attempted
            record := &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "running", Phase: "command", SupervisorPID: 123}
            switch mode {
            case "unknown_after_accept":
                record.Status = "unknown"
            case "different_queue":
                record.Request.QueueRequestID = "q_000000000000000000000002"
            case "missing_attempt":
                record.Request.AttemptedAt = nil
            case "not_accepted":
                record.Status, record.Phase, record.SupervisorPID = "preparing", "copying", 0
            case "prepared_without_queue":
                record.Status, record.Phase, record.SupervisorPID = "preparing", "prepared", 0
                record.Request.QueueRequestID, record.Request.AttemptedAt = "", nil
            case "save_failed":
                service.Index = &failIndex{RunIndex: state, failAt: 1}
            }
            service.Remote = queuedObservation{record: record}
            observed, err := service.Observe(context.Background(), ref, 0, 100, true)
            saved, saveErr := state.Run(ref.ProjectID, ref.ID)
            if saveErr != nil {
                t.Fatal(saveErr)
            }
            switch mode {
            case "confirmed", "unknown_after_accept":
                if err != nil || observed.Submission != "submitted" || saved.Submission != "submitted" || saved.AttemptedAt == nil || !saved.AttemptedAt.Equal(attempted) {
                    t.Fatal(observed, saved, err)
                }
            case "save_failed":
                history, historyErr := state.RunObservation(ref.ProjectID, ref.ID)
                if err == nil || observed.Submission != "submitted" || observed.Status != "running" || observed.StateError == "" || observed.QueryError != "" || historyErr != nil || history.Last == nil || history.Failure != nil || saved.Submission != "preparing" {
                    t.Fatal(observed, saved, history, err, historyErr)
                }
            default:
                if saved.Submission != "preparing" || saved.AttemptedAt != nil || observed.Submission != "preparing" {
                    t.Fatal("unverified admission promoted", observed, saved, err)
                }
                if mode == "prepared_without_queue" && (err != nil || observed.Phase != "prepared" || observed.QueryError != "") {
                    t.Fatal("prepared input falsely rejected", observed, err)
                }
            }
            changed := saved
            changed.QueueRequestID = "q_000000000000000000000003"
            if err := state.SaveRun(context.Background(), changed); err == nil {
                t.Fatal("frozen queue identity changed")
            }
        })
    }
}
