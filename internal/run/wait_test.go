package run

import (
    "context"
    "testing"
    "testing/synctest"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/queue"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

func waitRef() task.RunRef {
    attempted := time.Now().UTC()
    return task.RunRef{ID: "run-0", ProjectID: "project", Target: "lab", Connection: config.Target{Destination: "saved-connection"},
        CreatedAt: attempted, AttemptedAt: &attempted, RemoteDir: "/remote/project", Runner: "/runner", Version: wire.Version}
}

func TestWaitWithoutDeadlineSurvivesLongRuns(t *testing.T) {
    synctest.Test(t, func(t *testing.T) {
        start := time.Now()
        calls := 0
        s := Service{Remote: remoteStub{observe: func(ctx context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
            calls++
            if req.WaitMillis != (5 * time.Minute).Milliseconds() {
                t.Fatal("unexpected status request duration", req.WaitMillis)
            }
            time.Sleep(5 * time.Minute)
            status := "running"
            if time.Since(start) > 30*time.Minute {
                status = "succeeded"
            }
            return wire.Observation{Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: status, SupervisorPID: 123}}, ctx.Err()
        }}}
        result, err := s.Wait(t.Context(), waitRef(), WaitOptions{})
        if err != nil || result.TimedOut == nil || *result.TimedOut || result.Log != nil || result.Status != "succeeded" || calls != 7 {
            t.Fatal(result, err, calls)
        }
    })
}

func TestQueuedWaitUsesOneRemoteWaitForCancellation(t *testing.T) {
    synctest.Test(t, func(t *testing.T) {
        start, calls := time.Now(), 0
        ref := waitRef()
        ref.Submission, ref.QueueTargetID, ref.AttemptedAt = "queued", "queue", nil
        s := Service{Queue: queueObserverStub{observe: func(_ context.Context, _ task.RunRef, wait time.Duration, _ bool) (*queue.Request, error) {
            calls++
            if wait != 66*time.Second {
                t.Fatalf("wrong remote budget %s", wait)
            }
            time.Sleep(time.Minute)
            return &queue.Request{RunID: ref.ID, State: "canceled"}, nil
        }}}
        result, err := s.Wait(t.Context(), ref, WaitOptions{Timeout: 66 * time.Second})
        if err != nil || !result.QueueCanceled() || calls != 1 || time.Since(start) > 65*time.Second {
            t.Fatal(result, err, calls, time.Since(start))
        }
    })
}

func TestWaitReturnsQueryFailureWithoutWaitingForTimeout(t *testing.T) {
    synctest.Test(t, func(t *testing.T) {
        s := Service{Remote: remoteStub{observe: func(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
            return wire.Observation{Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "failed"}},
                &ssh.RemoteError{Code: "RUN_NOT_FOUND"}
        }}}
        got, err := s.Wait(t.Context(), waitRef(), WaitOptions{})
        if got.TimedOut == nil || *got.TimedOut || got.QueryError == "" || err == nil {
            t.Fatalf("query failure was treated as a confirmed failure: %+v %v", got, err)
        }
    })
}

func TestCanceledWaitNeverLaunches(t *testing.T) {
    remote := observedRun("running", context.Canceled)
    s := Service{Remote: remote}
    ctx, cancel := context.WithCancel(t.Context())
    cancel()
    _, err := s.Wait(ctx, waitRef(), WaitOptions{})
    if errorCode(err) != "OBSERVATION_CANCELED" {
        t.Fatal(err)
    }
}

func TestWaitAllowsOrdinarySSHConnectionAllowance(t *testing.T) {
    synctest.Test(t, func(t *testing.T) {
        service := Service{Remote: remoteStub{observe: func(ctx context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
            timer := time.NewTimer(2100 * time.Millisecond)
            defer timer.Stop()
            select {
            case <-ctx.Done():
                return wire.Observation{}, ctx.Err()
            case <-timer.C:
                return wire.Observation{Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "succeeded"}}, nil
            }
        }}}
        result, err := service.Wait(t.Context(), waitRef(), WaitOptions{Timeout: 4 * time.Second, Batch: true})
        if err != nil || result.Status != "succeeded" {
            t.Fatal(result, err)
        }
    })
}
