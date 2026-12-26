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

func TestWaitCompletesWhenQueueDispatchFailedBeforeRunExisted(t *testing.T) {
    for _, reason := range []string{"START_FAILED", "HOST_REBOUND", ""} {
        t.Run("reason="+reason, func(t *testing.T) {
            service, input, _, _ := executionFixture(t)
            state := service.Index.(*local.Store)
            service.Observations = state
            now := time.Now().UTC()
            ref := task.RunRef{
                ID: "r_000000000000000000000001", ProjectID: input.Project.ID, Target: input.Target, Connection: input.Connection,
                RemoteDir: "/remote/project", Runner: "/remote/runner", QueueTargetID: "queue-target",
                Version: wire.Version, CreatedAt: now, Submission: "queued",
            }
            if err := state.SaveRun(t.Context(), ref); err != nil {
                t.Fatal(err)
            }
            admission := &queue.Request{
                TargetID: ref.QueueTargetID, RunID: ref.ID, State: "completed", ReasonCode: reason, UpdatedAt: now, AttemptedAt: &now,
            }
            if reason == "HOST_REBOUND" {
                admission.AttemptedAt = nil // Reset also completes reserved but unattempted donor work.
            }
            service.Queue = queueObserverStub{observe: func(context.Context, task.RunRef, time.Duration, bool) (*queue.Request, error) { return admission, nil }}
            service.Remote = remoteStub{observe: func(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error) {
                return wire.Observation{}, &ssh.RemoteError{Code: "RUN_NOT_FOUND"}
            }}
            if reason == "" {
                got, err := service.ObserveLifecycle(t.Context(), ref, 0, 0, true)
                if err == nil || got.QueryError != "RUN_NOT_FOUND" || wire.Terminal(got.Status) {
                    t.Fatalf("missing run with no failure reason was treated as terminal: %+v %v", got, err)
                }
                return
            }
            result, err := service.Wait(t.Context(), ref, WaitOptions{Timeout: time.Second, Batch: true})
            if err != nil || result.TimedOut == nil || *result.TimedOut {
                t.Fatalf("wait missed the terminal queue failure: %+v %v", result, err)
            }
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

func TestDispatchFailureCannotReplaceExecutionOrProveAnUncertainLaunch(t *testing.T) {
    ref := waitRef()
    q := &queue.Request{State: "completed", ReasonCode: "HOST_REBOUND"}
    r := &wire.RunRecord{Status: "starting", Phase: "prepared"}
    if got := observedView(ref, r, q); got.Status != "failed" || got.Reason != q.ReasonCode {
        t.Fatal(got)
    }
    r.Status, r.Phase, r.Reason = "lost", "command", "HOST_REBOOTED"
    if got := observedView(ref, r, q); got.Status != "lost" || got.Reason != r.Reason {
        t.Fatal(got)
    }
    q.State = "unconfirmed"
    r.Status, r.Phase = "starting", "prepared"
    if got := observedView(ref, r, q); got.Status != "unknown" {
        t.Fatal(got)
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
                RemoteDir: "/remote/project", Runner: "/remote/runner", QueueTargetID: "queue-target",
                Version: wire.Version, CreatedAt: now, Submission: "queued",
            }
            if err := state.SaveRun(t.Context(), ref); err != nil {
                t.Fatal(err)
            }
            shows, observes := 0, 0
            service.Queue = queueObserverStub{observe: func(context.Context, task.RunRef, time.Duration, bool) (*queue.Request, error) {
                shows++
                state := "dispatching"
                if tc.settle {
                    state = "submitted"
                }
                return &queue.Request{TargetID: ref.QueueTargetID, RunID: ref.ID, State: state, AttemptedAt: &now}, nil
            }}
            service.Remote = remoteStub{observe: func(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
                observes++
                if !tc.settle || shows != 1 || req.WaitMillis <= 0 {
                    t.Fatalf("status RPC before dispatch settled or without a budget: shows=%d wait=%d", shows, req.WaitMillis)
                }
                req.QueueTargetID, req.AttemptedAt = ref.QueueTargetID, &now
                return wire.Observation{Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "running", SupervisorPID: 42}}, nil
            }}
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

func TestObserveConfirmsOnlyBoundQueuedAdmissionAndRealAttempt(t *testing.T) {
    for _, mode := range []string{"confirmed", "unknown_after_accept", "different_queue", "missing_attempt", "not_accepted", "prepared_without_queue", "direct_preparing", "save_failed"} {
        t.Run(mode, func(t *testing.T) {
            service, input, _, _ := executionFixture(t)
            state := service.Index.(*local.Store)
            service.Observations = state
            ref := task.RunRef{ID: "r_000000000000000000000001", ProjectID: input.Project.ID, Target: input.Target, Connection: input.Connection, RemoteDir: "/remote/project", Runner: "/remote/runner", Version: wire.Version, QueueTargetID: "queue-target", CreatedAt: time.Now().UTC(), Submission: "preparing"}
            if mode == "direct_preparing" {
                ref.QueueTargetID = ""
            }
            if err := state.SaveRun(context.Background(), ref); err != nil {
                t.Fatal(err)
            }
            attempted := time.Now().UTC().Add(-time.Minute)
            req := request(ref, 0, nil)
            req.QueueTargetID, req.AttemptedAt = ref.QueueTargetID, &attempted
            record := &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "running", Phase: "command", SupervisorPID: 123}
            switch mode {
            case "unknown_after_accept":
                record.Status = "unknown"
            case "different_queue":
                record.Request.QueueTargetID = "q_000000000000000000000002"
            case "missing_attempt":
                record.Request.AttemptedAt = nil
            case "not_accepted":
                record.Status, record.Phase, record.SupervisorPID = "preparing", "copying", 0
            case "prepared_without_queue":
                record.Status, record.Phase, record.SupervisorPID = "preparing", "prepared", 0
                record.Request.QueueTargetID, record.Request.AttemptedAt = "", nil
            case "save_failed":
                service.Index = failRunSave(state, 1)
            }
            service.Remote = remoteStub{observe: func(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error) {
                return wire.Observation{Record: record}, nil
            }}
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
            changed.QueueTargetID = "q_000000000000000000000003"
            if err := state.SaveRun(context.Background(), changed); err == nil {
                t.Fatal("frozen queue identity changed")
            }
        })
    }
}
