package run

import (
    "context"
    "errors"
    "reflect"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

type cleanupRemote struct {
    Remote
    summary                          wire.RunSummary
    queries, arches, cleans, deploys int
    refuse, lost                     bool
}

func (r *cleanupRemote) Control(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (*wire.RunRecord, error) {
    r.queries++
    if req.Action != "status" {
        return nil, errors.New("unexpected mutation")
    }
    return &wire.RunRecord{FormatVersion: 1, Request: req, Status: r.summary.Status, Phase: r.summary.Phase, CreatedAt: r.summary.CreatedAt, CompletedAt: r.summary.CompletedAt, ExitCode: r.summary.ExitCode}, nil
}
func (r *cleanupRemote) RunnerArch(context.Context, config.Target, bool) (string, error) {
    r.arches++
    return "aarch64", nil
}
func (r *cleanupRemote) Clean(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (*wire.CleanupReceipt, error) {
    r.cleans++
    if r.refuse {
        return nil, &ssh.RemoteError{Code: "CLEAN_BUSY"}
    }
    if r.lost {
        return nil, errors.New("confirmation lost after deletion")
    }
    now := time.Now().UTC()
    return &wire.CleanupReceipt{FormatVersion: 1, Version: req.Version, Root: req.Root, ProjectID: req.ProjectID, RunID: req.RunID, Summary: r.summary, CleanedAt: &now}, nil
}

func cleanupFixture(t *testing.T) (CleanupService, task.RunRef, *cleanupRemote, *local.Store) {
    t.Helper()
    runs, input, _, _ := executionFixture(t)
    submitted, err := runs.Submit(context.Background(), input, nil)
    if err != nil {
        t.Fatal(err)
    }
    completed := submitted.Ref.CreatedAt.Add(time.Second)
    remote := &cleanupRemote{summary: wire.RunSummary{Status: "failed", Phase: "command", CreatedAt: submitted.Ref.CreatedAt, CompletedAt: &completed, ExitCode: new(7)}}
    runs.Remote = remote
    store := runs.Index.(*local.Store)
    service := CleanupService{Runs: &runs, Index: store, Remote: remote, Runner: func(context.Context, config.Target, string, bool) (string, error) {
        remote.deploys++
        return "/current/helper", nil
    }}
    return service, submitted.Ref, remote, store
}

func TestCleanupPreviewDoesNotDeployOrWriteAndRefusesUnconfirmed(t *testing.T) {
    service, ref, remote, store := cleanupFixture(t)
    before, err := store.Runs(ref.ProjectID)
    if err != nil {
        t.Fatal(err)
    }
    preview, err := service.Preview(context.Background(), ref, true, false, false)
    if err != nil || !preview.Eligible || preview.Cleaned || remote.queries != 1 || remote.arches != 0 || remote.deploys != 0 || remote.cleans != 0 {
        t.Fatal(preview, err, remote)
    }
    refs, _ := store.Runs(ref.ProjectID)
    if refs[0].Cleanup != nil {
        t.Fatal(refs)
    }
    after, _ := store.Runs(ref.ProjectID)
    if !reflect.DeepEqual(before, after) {
        t.Fatal("preview changed local state")
    }
    ref.Submission = "uncertain"
    _, err = service.Preview(context.Background(), ref, true, false, false)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "CLEAN_NOT_CONFIRMED" || remote.queries != 1 {
        t.Fatal(err, remote.queries)
    }
}

func TestCleanupLostConfirmationRetainsSameIDAndTerminalSummary(t *testing.T) {
    service, ref, remote, store := cleanupFixture(t)
    preview, err := service.Preview(context.Background(), ref, true, false, false)
    if err != nil {
        t.Fatal(err)
    }
    remote.lost = true
    result, err := service.Clean(context.Background(), preview, true)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "CLEAN_UNCONFIRMED" || result.Cleaned || !result.Run.CleanupPending || result.Run.WorkDir != "" || result.Run.Status != "failed" || *result.Run.ExitCode != 7 {
        t.Fatal(result, err)
    }
    latest, err := service.Runs.Index.Run(ref.ProjectID, ref.ID)
    if err != nil || latest.ID != ref.ID || latest.Cleanup == nil || latest.Cleanup.CleanedAt != nil {
        t.Fatal(latest, err)
    }
    // A stale submission save must not erase the pending recovery record.
    if err := store.SaveRun(context.Background(), ref); err != nil {
        t.Fatal(err)
    }
    remote.lost = false
    recovery, err := service.Preview(context.Background(), latest, true, false, false)
    if err != nil || remote.queries != 1 {
        t.Fatal(recovery, err, remote.queries)
    }
    done, err := service.Clean(context.Background(), recovery, true)
    if err != nil || !done.Cleaned || done.Run.Status != "failed" || done.Run.CleanedAt == nil {
        t.Fatal(done, err)
    }
    latest, _ = service.Runs.Index.Run(ref.ProjectID, ref.ID)
    observed, err := service.Runs.Observe(context.Background(), latest, time.Minute, 100, true)
    if err != nil || observed.CleanedAt == nil || observed.WorkDir != "" || observed.Status != "failed" || remote.queries != 1 {
        t.Fatal(observed, err)
    }
    for _, operation := range []func() error{
        func() error { _, err := service.Runs.Stop(context.Background(), latest, nil, true); return err },
        func() error { _, err := service.Runs.Follow(context.Background(), latest, 0, true, nil); return err },
    } {
        err := operation()
        if !errors.As(err, &f) || f.Code != "RUN_CLEANED" {
            t.Fatal(err)
        }
    }
    again, err := service.Clean(context.Background(), done, true)
    if err != nil || !again.Cleaned || remote.cleans != 2 {
        t.Fatal(again, err, remote.cleans)
    }
}

func TestPendingCleanupCannotConfirmNoStart(t *testing.T) {
    service, ref, remote, store := cleanupFixture(t)
    remote.summary = wire.RunSummary{Status: "starting", Phase: "prepared", CreatedAt: ref.CreatedAt}
    preview, err := service.Preview(t.Context(), ref, true, false, false)
    if err != nil {
        t.Fatal(err)
    }
    remote.lost = true
    pending, err := service.Clean(t.Context(), preview, true)
    if err == nil || !pending.Run.CleanupPending || pending.Run.Status != "unknown" {
        t.Fatal(pending, err)
    }
    saved, err := store.Run(ref.ProjectID, ref.ID)
    if err != nil || saved.Cleanup == nil || saved.Cleanup.NoStartAt != nil {
        t.Fatal(saved, err)
    }
}

func TestRejectedCleanupDoesNotHideAvailableRunData(t *testing.T) {
    service, ref, remote, store := cleanupFixture(t)
    preview, err := service.Preview(context.Background(), ref, true, false, false)
    if err != nil {
        t.Fatal(err)
    }
    remote.refuse = true
    _, err = service.Clean(context.Background(), preview, true)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "CLEAN_BUSY" {
        t.Fatal(err)
    }
    refs, err := store.Runs(ref.ProjectID)
    if err != nil || len(refs) != 1 || refs[0].Cleanup != nil {
        t.Fatal(refs, err)
    }
}

func TestSuccessfulObservationConfirmsOnlyAcceptedUncertainLocator(t *testing.T) {
    for _, tc := range []struct {
        status string
        err    error
        want   string
    }{
        {"failed", nil, "submitted"},
        {"unknown", nil, "uncertain"},
        {"failed", errors.New("query lost"), "uncertain"},
    } {
        t.Run(tc.want+tc.status, func(t *testing.T) {
            runs, input, _, remote := executionFixture(t)
            remote.lost, remote.unknown = true, true
            submitted, err := runs.Submit(context.Background(), input, nil)
            if err == nil || submitted.Ref.Submission != "uncertain" {
                t.Fatal(submitted, err)
            }
            ref := submitted.Ref
            runs.Remote = observedRun(tc.status, tc.err)
            _, err = runs.Observe(context.Background(), ref, 0, 0, true)
            if (err != nil) != (tc.err != nil) {
                t.Fatal(err)
            }
            latest, err := runs.Index.Run(ref.ProjectID, ref.ID)
            if err != nil || latest.Submission != tc.want || latest.ID != ref.ID {
                t.Fatal(latest, err)
            }
        })
    }
}

func TestRejectedRetryDoesNotEraseEarlierUnconfirmedCleanup(t *testing.T) {
    service, ref, remote, store := cleanupFixture(t)
    preview, err := service.Preview(context.Background(), ref, true, false, false)
    if err != nil {
        t.Fatal(err)
    }
    remote.lost = true
    if _, err := service.Clean(context.Background(), preview, true); err == nil {
        t.Fatal("lost confirmation was reported as success")
    }
    latest, _ := service.Runs.Index.Run(ref.ProjectID, ref.ID)
    preview, err = service.Preview(context.Background(), latest, true, false, false)
    if err != nil {
        t.Fatal(err)
    }
    remote.refuse = true
    _, err = service.Clean(context.Background(), preview, true)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "CLEAN_UNCONFIRMED" {
        t.Fatal(err)
    }
    refs, err := store.Runs(ref.ProjectID)
    if err != nil || refs[0].Cleanup == nil || refs[0].Cleanup.CleanedAt != nil {
        t.Fatal(refs, err)
    }
}

type failedCleanupSave struct {
    CleanupIndex
    calls int
}

func (s *failedCleanupSave) RecordCleanup(ctx context.Context, ref task.RunRef, cleanup *task.RunCleanup) error {
    s.calls++
    if s.calls == 2 {
        return errors.New("local storage unavailable")
    }
    return s.CleanupIndex.RecordCleanup(ctx, ref, cleanup)
}

func TestCleanupFinalSaveFailureKeepsPersistentUnconfirmedResult(t *testing.T) {
    service, ref, _, store := cleanupFixture(t)
    service.Index = &failedCleanupSave{CleanupIndex: store}
    preview, err := service.Preview(context.Background(), ref, true, false, false)
    if err != nil {
        t.Fatal(err)
    }
    result, err := service.Clean(context.Background(), preview, true)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "CLEAN_UNCONFIRMED" || result.Cleaned || result.Run.CleanedAt != nil || !result.Run.CleanupPending {
        t.Fatal(result, err)
    }
    latest, err := service.Runs.Index.Run(ref.ProjectID, ref.ID)
    if err != nil || latest.Cleanup == nil || latest.Cleanup.CleanedAt != nil {
        t.Fatal(latest, err)
    }
}

func TestCleanupPreviewRepairsOnlyWhenExplicitlyRequested(t *testing.T) {
    service, ref, _, store := cleanupFixture(t)
    repairs := 0
    service.Runs.Runner = func(_ context.Context, _ config.Target, arch string, _ bool) (string, error) {
        if arch != "" {
            t.Fatal(arch)
        }
        repairs++
        return "/verified/current/helper", nil
    }
    preview, err := service.Preview(context.Background(), ref, true, false, false)
    if err != nil || !preview.Eligible || repairs != 0 {
        t.Fatal(preview, err, repairs)
    }
    ready, err := service.Preview(context.Background(), ref, true, true, false)
    if err != nil || !ready.Eligible || repairs != 1 || ready.Ref.Runner != ref.Runner {
        t.Fatal(ready, err, repairs)
    }
    saved, err := store.Runs(ref.ProjectID)
    if err != nil || saved[0].Runner != ref.Runner || saved[0].Cleanup != nil {
        t.Fatal(saved, err)
    }
}

type forceCleanRemote struct {
    Remote
    archErr       error
    cleanErr      error
    cancelOnClean context.CancelFunc
}

func (r *forceCleanRemote) RunnerArch(context.Context, config.Target, bool) (string, error) {
    if r.archErr != nil {
        return "", r.archErr
    }
    return "aarch64", nil
}

func (r *forceCleanRemote) Clean(context.Context, config.Target, string, wire.Request, bool) (*wire.CleanupReceipt, error) {
    if r.cancelOnClean != nil {
        r.cancelOnClean()
    }
    return nil, r.cleanErr
}

func TestForceCleanFallsBackOnlyOnUnreachableTransportAndNeverOnRefusalsOrCancel(t *testing.T) {
    // Refusals and cancellation must NEVER fall back to recordForcedLocalClean.
    for _, tc := range []struct {
        name          string
        archErr       error
        cleanErr      error
        cancelBefore  bool
        cancelOnClean bool
        wantCode      string
    }{
        {name: "remote_clean_busy", cleanErr: &ssh.RemoteError{Code: "CLEAN_BUSY"}, wantCode: "CLEAN_BUSY"},
        {name: "remote_clean_unsafe", cleanErr: &ssh.RemoteError{Code: "CLEAN_UNSAFE"}, wantCode: "CLEAN_UNSAFE"},
        {name: "remote_version_mismatch", cleanErr: &ssh.RemoteError{Code: "VERSION_MISMATCH"}, wantCode: "VERSION_MISMATCH"},
        {name: "remote_project_mismatch", cleanErr: &ssh.RemoteError{Code: "PROJECT_MISMATCH"}, wantCode: "PROJECT_MISMATCH"},
        {name: "remote_bad_format", cleanErr: &ssh.RemoteError{Code: "BAD_FORMAT"}, wantCode: "BAD_FORMAT"},
        {name: "clean_canceled_fault", archErr: fault.New("CLEAN_CANCELED", "clean_canceled", nil), wantCode: "CLEAN_CANCELED"},
        {name: "context_canceled_before_clean", archErr: fault.New("SSH_FAILED", "ssh_failed", nil), cancelBefore: true, wantCode: "CLEAN_CANCELED"},
        {name: "context_canceled_during_clean", cleanErr: fault.New("SSH_FAILED", "ssh_failed", nil), cancelOnClean: true, wantCode: "CLEAN_UNCONFIRMED"},
    } {
        t.Run(tc.name, func(t *testing.T) {
            service, ref, _, store := cleanupFixture(t)
            ctx, cancel := context.WithCancel(context.Background())
            defer cancel()
            remote := &forceCleanRemote{archErr: tc.archErr, cleanErr: tc.cleanErr}
            if tc.cancelOnClean {
                remote.cancelOnClean = cancel
            }
            service.Remote = remote
            preview, err := service.Preview(context.Background(), ref, true, false, true)
            if err != nil || !preview.Eligible || !preview.Forced {
                t.Fatalf("preview=%+v err=%v", preview, err)
            }
            if tc.cancelBefore {
                cancel()
            }
            res, err := service.Clean(ctx, preview, true)
            var f *fault.Error
            if !errors.As(err, &f) || f.Code != tc.wantCode || res.Cleaned {
                t.Fatalf("got res=%+v err=%v want code %s", res, err, tc.wantCode)
            }
            saved, err := store.Run(ref.ProjectID, ref.ID)
            if err != nil {
                t.Fatal(err)
            }
            if saved.Cleanup != nil && saved.Cleanup.CleanedAt != nil {
                t.Fatalf("force clean wrongly marked run cleaned locally: %+v", saved.Cleanup)
            }
        })
    }

    // Genuine transport/unreachable error with live context falls back to local forced clean.
    for _, errVal := range []error{
        fault.New("SSH_FAILED", "ssh_failed", nil),
        fault.New("CLOUD_FAILED", "cloud_failed", nil),
    } {
        service, ref, _, store := cleanupFixture(t)
        service.Runs.Observations = store
        service.Remote = &forceCleanRemote{archErr: errVal}
        preview, err := service.Preview(context.Background(), ref, true, false, true)
        if err != nil {
            t.Fatal(err)
        }
        res, err := service.Clean(context.Background(), preview, true)
        if err != nil || !res.Cleaned || !res.Forced || res.Run.Status != "lost" || res.Run.Reason != "FORCE_CLEANED" {
            t.Fatalf("expected forced local clean on %v, got res=%+v err=%v", errVal, res, err)
        }
        saved, err := store.Run(ref.ProjectID, ref.ID)
        if err != nil || saved.Cleanup == nil || saved.Cleanup.CleanedAt == nil || !saved.Cleanup.Forced {
            t.Fatalf("forced local clean not persisted: %+v err=%v", saved, err)
        }
    }
}

func TestForceCleanUnreachableRetainsConfirmedTerminalObservation(t *testing.T) {
    for _, name := range []string{"completed", "observed", "cleaned"} {
        t.Run(name, func(t *testing.T) {
            ctx := context.Background()
            service, ref, _, store := cleanupFixture(t)
            service.Runs.Observations = store
            service.Remote = &forceCleanRemote{archErr: fault.New("SSH_FAILED", "ssh_failed", nil)}
            completed := ref.CreatedAt.Add(time.Second)
            observed := completed.Add(time.Second)
            last := &task.ObservedRun{
                Status: "succeeded", Phase: "command", ExitCode: new(0),
                CompletedAt: &completed, ObservedAt: observed,
            }
            wantTime := &completed
            if name != "completed" {
                last.Status, last.ExitCode, last.CompletedAt = "stopped", nil, nil
                last.Signal, last.Reason, last.StopGraceMillis = "terminated", "MAX_RUNTIME_EXCEEDED", new(int64(10000))
                wantTime = &observed
            }
            if name == "cleaned" {
                last.ObservedAt = time.Time{}
            }
            if err := store.SaveRunObservation(ctx, ref.ProjectID, ref.ID, task.RunObservation{Last: last}); err != nil {
                t.Fatal(err)
            }
            preview, err := service.Preview(ctx, ref, true, false, true)
            if err != nil {
                t.Fatal(err)
            }
            result, err := service.Clean(ctx, preview, true)
            if err != nil || !result.Cleaned || !result.Forced || result.Run.CleanedAt == nil {
                t.Fatalf("result=%+v err=%v", result, err)
            }
            if name == "cleaned" {
                wantTime = result.Run.CleanedAt
            }
            want := wire.RunSummary{
                Status: last.Status, Phase: last.Phase, CreatedAt: ref.CreatedAt, CompletedAt: wantTime,
                ExitCode: last.ExitCode, Signal: last.Signal, Reason: last.Reason, StopGraceMillis: last.StopGraceMillis,
            }
            saved, err := store.Run(ref.ProjectID, ref.ID)
            if err != nil || saved.Cleanup == nil || !saved.Cleanup.Forced || saved.Cleanup.CleanedAt == nil ||
                !reflect.DeepEqual(saved.Cleanup.Summary, want) || !reflect.DeepEqual(summaryView(result.Run), want) {
                t.Fatalf("saved=%+v result=%+v want=%+v err=%v", saved.Cleanup, result.Run, want, err)
            }
        })
    }
}
