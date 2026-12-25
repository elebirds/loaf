package run

import (
    "context"
    "errors"
    "sync"
    "testing"
    "testing/synctest"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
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
        result, err := s.Wait(t.Context(), historyRefs()[:1], WaitOptions{}, nil)
        if err != nil || result.TimedOut || result.Completed != 1 || calls != 7 {
            t.Fatal(result, err, calls)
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
        got, err := s.Wait(t.Context(), refs, WaitOptions{}, nil)
        if got.TimedOut || got.Pending != 1 || got.QueryErrors != 1 || err == nil {
            t.Fatalf("query failure was treated as a confirmed failure: %+v %v", got, err)
        }
    })
}

func TestWaitFrozenSelectionPartialCoverageAndCancellation(t *testing.T) {
    synctest.Test(t, func(t *testing.T) {
        refs := historyRefs()[:3]
        remote := &historyRemote{status: map[string]string{"run-0": "succeeded", "run-1": "failed"}, fail: "run-2"}
        s := Service{Index: historyIndex{refs}, Remote: remote}
        lookup := func(id string) (task.RunRef, error) { return s.Index.Run("project", id) }
        frozen, err := SelectAttempts([]string{"run-0", "run-1", "run-2"}, lookup)
        if err != nil {
            t.Fatal(err)
        }
        result, err := s.Wait(t.Context(), frozen, WaitOptions{Timeout: 25 * time.Millisecond, Batch: true}, nil)
        var f *fault.Error
        if !errors.As(err, &f) || f.Code != "QUERY_PARTIAL" || result.Completed != 2 || result.Pending != 1 || result.Examined != 3 || result.QueryErrors != 1 || result.TimedOut {
            t.Fatal(result, err)
        }
        ctx, cancel := context.WithCancel(t.Context())
        cancel()
        _, err = s.Wait(ctx, frozen, WaitOptions{Timeout: time.Minute, Batch: true}, nil)
        if !errors.As(err, &f) || f.Code != "OBSERVATION_CANCELED" {
            t.Fatal(err)
        }
        for _, ids := range [][]string{{}, {"run-0", "run-0"}, {"missing"}} {
            if _, err := SelectAttempts(ids, lookup); err == nil {
                t.Fatal(ids)
            }
        }
        if remote.launches != 0 {
            t.Fatal("wait launched a task")
        }
    })
}

func TestWaitBudgetInterruptionPreservesCompletedObservations(t *testing.T) {
    synctest.Test(t, func(t *testing.T) {
        refs := historyRefs()[:2]
        var mu sync.Mutex
        calls := map[string]int{}
        service := Service{Remote: remoteStub{observe: func(ctx context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
            mu.Lock()
            calls[req.RunID]++
            n := calls[req.RunID]
            mu.Unlock()
            if n > 1 {
                <-ctx.Done()
                return wire.Observation{}, ctx.Err()
            }
            return wire.Observation{Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "running", SupervisorPID: 123}}, nil
        }}}
        result, err := service.Wait(t.Context(), refs, WaitOptions{Timeout: 2100 * time.Millisecond, Batch: true}, nil)
        if errorCode(err) != "WAIT_TIMEOUT" || !result.TimedOut || result.Examined != 2 || result.Interrupted != 2 || result.QueryErrors != 0 || result.Runs[0].Status != "running" || result.Runs[0].QueryError != "" || result.Runs[0].ObservedAt.IsZero() || !result.Runs[0].QueryInterrupted || result.Runs[1].QueryError != "" {
            t.Fatal(result, err)
        }
    })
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
        result, err := service.Wait(t.Context(), refs, WaitOptions{Timeout: 4 * time.Second, Batch: true}, nil)
        if err != nil || result.Completed != 1 {
            t.Fatal(result, err)
        }
    })
}
