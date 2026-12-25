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

func TestWaitFailFastCancelsOnlyObservationOnFailedOrLost(t *testing.T) {
    for _, status := range []string{"failed", "lost"} {
        t.Run(status, func(t *testing.T) {
            refs := historyRefs()[:2]
            slow := make(chan struct{})
            canceled := make(chan struct{})
            s := Service{Remote: remoteStub{observe: func(ctx context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
                if req.RunID == refs[1].ID {
                    close(slow)
                    <-ctx.Done()
                    close(canceled)
                    return wire.Observation{}, ctx.Err()
                }
                select {
                case <-slow:
                case <-ctx.Done():
                    return wire.Observation{}, ctx.Err()
                }
                return wire.Observation{Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: status}}, nil
            }}}
            var changes []View
            got, err := s.Wait(t.Context(), refs, WaitOptions{FailFast: true, Timeout: 3 * time.Second, Batch: true}, func(v View) {
                changes = append(changes, v)
            })
            if err != nil || !got.FailedFast || got.TimedOut || got.Completed != 1 || got.Pending != 1 || got.Unexamined != 1 ||
                got.QueryErrors != 0 || got.Runs[0].Status != status || got.Runs[1].Status != "unknown" ||
                len(changes) != 1 || changes[0].ID != refs[0].ID {
                t.Fatalf("fail-fast: %+v changes=%+v err=%v", got, changes, err)
            }
            select {
            case <-canceled:
            default:
                t.Fatal("did not cancel unrelated in-flight read")
            }
        })
    }
}

func TestWaitFailFastDoesNotTrustAQueryFailure(t *testing.T) {
    synctest.Test(t, func(t *testing.T) {
        refs := historyRefs()[:1]
        s := Service{Remote: remoteStub{observe: func(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
            return wire.Observation{Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "failed"}},
                &ssh.RemoteError{Code: "RUN_NOT_FOUND"}
        }}}
        got, err := s.Wait(t.Context(), refs, WaitOptions{FailFast: true, Timeout: 100 * time.Millisecond}, nil)
        if got.FailedFast || !got.TimedOut || got.Pending != 1 || got.QueryErrors != 1 || errorCode(err) != "WAIT_TIMEOUT" {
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
        if !errors.As(err, &f) || f.Code != "WAIT_TIMEOUT" || result.Completed != 2 || result.Pending != 1 || result.Examined != 3 || result.QueryErrors != 1 || !result.TimedOut {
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
            if req.RunID == refs[1].ID {
                return wire.Observation{}, fault.New("SSH_FAILED", "ssh_failed", nil)
            }
            return wire.Observation{Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "running", SupervisorPID: 123}}, nil
        }}}
        result, err := service.Wait(t.Context(), refs, WaitOptions{Timeout: 2100 * time.Millisecond, Batch: true}, nil)
        if errorCode(err) != "WAIT_TIMEOUT" || !result.TimedOut || result.Examined != 2 || result.Interrupted != 2 || result.QueryErrors != 1 || result.Runs[0].Status != "running" || result.Runs[0].QueryError != "" || result.Runs[0].ObservedAt.IsZero() || !result.Runs[0].QueryInterrupted || result.Runs[1].QueryError != "SSH_FAILED" {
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
