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
        result, err := s.Wait(t.Context(), historyRefs()[0], WaitOptions{})
        if err != nil || result.TimedOut || result.Log != nil || result.Status != "succeeded" || calls != 7 {
            t.Fatal(result, err, calls)
        }
    })
}

func TestQueuedWaitBacksOffAndStillObservesCancellation(t *testing.T) {
    synctest.Test(t, func(t *testing.T) {
        start, calls := time.Now(), 0
        ref := historyRefs()[0]
        ref.Submission, ref.QueueTargetID, ref.AttemptedAt = "queued", "queue", nil
        s := Service{Queue: queueObserverStub{observe: func(context.Context, task.RunRef, bool) (*queue.Request, error) {
            calls++
            state := "queued"
            if time.Since(start) >= time.Minute {
                state = "canceled"
            }
            return &queue.Request{RunID: ref.ID, State: state}, nil
        }}}
        result, err := s.Wait(t.Context(), ref, WaitOptions{Timeout: 66 * time.Second})
        if err != nil || !result.QueueCanceled() || calls > 16 || time.Since(start) > 65*time.Second {
            t.Fatal(result, err, calls, time.Since(start))
        }
    })
}

func TestWaitReturnsQueryFailureWithoutWaitingForTimeout(t *testing.T) {
    synctest.Test(t, func(t *testing.T) {
        refs := historyRefs()[:1]
        s := Service{Remote: remoteStub{observe: func(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
            return wire.Observation{Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "failed"}},
                &ssh.RemoteError{Code: "RUN_NOT_FOUND"}
        }}}
        got, err := s.Wait(t.Context(), refs[0], WaitOptions{})
        if got.TimedOut || got.QueryError == "" || err == nil {
            t.Fatalf("query failure was treated as a confirmed failure: %+v %v", got, err)
        }
    })
}

func TestCanceledWaitNeverLaunches(t *testing.T) {
    refs := historyRefs()[:3]
    remote := &historyRemote{}
    s := Service{Index: historyIndex{refs}, Remote: remote}
    ctx, cancel := context.WithCancel(t.Context())
    cancel()
    _, err := s.Wait(ctx, refs[0], WaitOptions{})
    if errorCode(err) != "OBSERVATION_CANCELED" || remote.launches != 0 {
        t.Fatal(err, remote.launches)
    }
    lookup := func(id string) (task.RunRef, error) { return s.Index.Run("project", id) }
    for _, ids := range [][]string{{}, {"run-0", "run-0"}, {"missing"}} {
        if _, err := SelectAttempts(ids, lookup); err == nil {
            t.Fatal(ids)
        }
    }
}

func TestWaitAllowsOrdinarySSHConnectionAllowance(t *testing.T) {
    synctest.Test(t, func(t *testing.T) {
        refs := historyRefs()[:1]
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
        result, err := service.Wait(t.Context(), refs[0], WaitOptions{Timeout: 4 * time.Second, Batch: true})
        if err != nil || result.Status != "succeeded" {
            t.Fatal(result, err)
        }
    })
}
