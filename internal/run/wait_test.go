package run

import (
    "context"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/wire"
)

func TestWaitFailFastCancelsOnlyObservationOnFailedOrLost(t *testing.T) {
    for _, status := range []string{"failed", "lost"} {
        t.Run(status, func(t *testing.T) {
            refs := historyRefs()[:2]
            slow := make(chan struct{})
            canceled := make(chan struct{})
            s := Service{Remote: observeFuncRemote(func(ctx context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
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
            })}
            var changes []View
            got, err := s.WaitWithOptions(t.Context(), refs, WaitOptions{FailFast: true, Timeout: 3 * time.Second, Batch: true}, func(v View) {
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
    refs := historyRefs()[:1]
    s := Service{Remote: observeFuncRemote(func(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
        return wire.Observation{Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "failed"}},
            &ssh.RemoteError{Code: "RUN_NOT_FOUND"}
    })}
    got, err := s.WaitWithOptions(t.Context(), refs, WaitOptions{FailFast: true, Timeout: 100 * time.Millisecond}, nil)
    if got.FailedFast || !got.TimedOut || got.Pending != 1 || got.QueryErrors != 1 || errorCode(err) != "WAIT_TIMEOUT" {
        t.Fatalf("query failure was treated as a confirmed failure: %+v %v", got, err)
    }
}
