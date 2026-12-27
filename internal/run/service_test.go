package run

import (
    "context"
    "encoding/json"
    "errors"
    "strings"
    "testing"
    "time"
    "unicode/utf8"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/db"
    "github.com/elebirds/loaf/internal/state/local"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

type localCheck struct{}

func (localCheck) Check(context.Context, config.Target, string, bool) (ssh.Report, error) {
    return ssh.Report{Arch: "aarch64", RemoteDir: "/remote/project"}, nil
}

type localSender struct {
    err   error
    input ssh.SyncInput
    calls int
}

func (s *localSender) Sync(_ context.Context, _ config.Target, _, _ string, input ssh.SyncInput, _ bool) (ssh.Transfer, error) {
    s.calls++
    s.input = input
    return ssh.Transfer{}, s.err
}

func (*localSender) Upload(context.Context, config.Target, string, string, ssh.UploadInput, bool) (ssh.Transfer, error) {
    panic("unexpected upload")
}

type localRemote struct {
    launches, queries int
    lost, unknown     bool
    request           wire.Request
    reject            string
}

func (r *localRemote) Control(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (*wire.RunRecord, error) {
    if req.Action == "launch" {
        r.launches++
        r.request = req
        if r.reject != "" {
            return nil, &ssh.RemoteError{Code: r.reject}
        }
        if r.lost {
            return nil, errors.New("lost confirmation")
        }
    } else {
        r.queries++
    }
    if r.unknown {
        return nil, errors.New("not reachable")
    }
    return &wire.RunRecord{FormatVersion: 1, Request: r.request, Status: "running", Phase: "command", SupervisorPID: 123}, nil
}
func (r *localRemote) Observe(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
    return wire.Observation{Record: &wire.RunRecord{FormatVersion: 1, Request: req, Status: "failed", Phase: "command"}}, nil
}
func (r *localRemote) Follow(context.Context, config.Target, string, wire.Request, bool, func(wire.LogEvent) error) error {
    return nil
}

func executionFixture(t *testing.T) (Service, SubmitInput, *localSender, *localRemote) {
    t.Helper()
    store := local.New(t.TempDir())
    project, err := store.Select(context.Background(), t.TempDir(), "")
    if err != nil {
        t.Fatal(err)
    }
    sender := &localSender{}
    remote := &localRemote{}
    service := Service{Index: store, Check: localCheck{}, Runner: func(context.Context, config.Target, string, bool) (string, error) { return "/remote/runner", nil }, Send: sender, Remote: remote}
    spec, err := ResolveExecution(config.ProjectFile{}, []string{"python", "a b.py", "$(not-shell)"})
    if err != nil {
        t.Fatal(err)
    }
    input := SubmitInput{Project: project, Target: "lab", Connection: config.Target{Destination: "lab", RemoteBase: "~/projects"}, Plan: sources.Plan{Root: t.TempDir(), Policy: config.SyncPolicy{}}, Execution: spec, Batch: true}
    return service, input, sender, remote
}

func TestRunPushUsesTheSubmissionTransfer(t *testing.T) {
    for _, push := range []bool{false, true} {
        service, input, sender, remote := executionFixture(t)
        input.Push = push
        result, err := service.Submit(t.Context(), input, nil)
        if err != nil || sender.calls != 1 || sender.input.Push != push || sender.input.RunID != result.ID || remote.launches != 1 {
            t.Fatal(push, err, sender, result)
        }
    }
}

func TestSubmissionRecoversSameIDWithoutReplayingAndHidesEnvironment(t *testing.T) {
    service, input, sender, remote := executionFixture(t)
    remote.lost = true
    input.Execution.Env = map[string]string{"PRIVATE_TOKEN": "not-public"}
    submitted, err := service.Submit(context.Background(), input, nil)
    if err != nil || remote.launches != 1 || remote.queries != 1 || submitted.ID != sender.input.RunID || remote.request.Args[1] != "a b.py" {
        t.Fatal(submitted, err, remote)
    }
    latest, err := service.Index.Run(input.Project.ID, submitted.ID)
    if err != nil || latest.ID != submitted.ID || latest.Submission != "submitted" {
        t.Fatal(latest, err)
    }
    encoded, _ := json.Marshal(submitted)
    if strings.Contains(string(encoded), "not-public") || strings.Contains(string(encoded), "PRIVATE_TOKEN") {
        t.Fatal(string(encoded))
    }
    // A proven sync failure cannot replace the previously submitted locator.
    syncFailure := fault.New("SYNC_FAILED", "sync_failed", nil)
    syncFailure.Hint = "sync_retry"
    sender.err = syncFailure
    preparation, err := service.Submit(context.Background(), input, nil)
    after, _ := service.Index.Run(input.Project.ID, submitted.ID)
    if err == nil || after.ID != latest.ID || remote.launches != 1 || preparation.Reason != "NOT_SUBMITTED" {
        t.Fatal(after, err, remote)
    }
    var f *fault.Error
    if !errors.As(err, &f) || f.Hint != "run_sync_retry" || syncFailure.Hint != "sync_retry" || fault.Stage(err) != "sync" || !errors.Is(err, syncFailure) {
        t.Fatal(err)
    }
    ref, err := service.Index.Run(input.Project.ID, preparation.ID)
    if err != nil {
        t.Fatal(err)
    }
    saved, err := service.Inspect(input.Project.Root, ref)
    if err != nil || preparation.ID == "" || saved.ID != preparation.ID || saved.Reason != "NOT_SUBMITTED" || saved.Submission != "not_submitted" || saved.Status != "unknown" {
        t.Fatal("lost preparation identity", preparation, saved, err)
    }
}

func TestSyncFailureOnlyReleasesKeyAfterCommit(t *testing.T) {
    for _, failSave := range []bool{true, false} {
        s, in, sender, remote := executionFixture(t)
        in.JobKey = "same"
        sender.err = errors.New("sync failed")
        if failSave {
            s.Index = failRunSave(s.Index, 2)
        }
        v, err := s.Submit(t.Context(), in, nil)
        if err == nil || v.Reason != "NOT_SUBMITTED" || (v.StateError != "") != failSave {
            t.Fatal(v, err)
        }
        sender.err = nil
        second, err := s.Submit(t.Context(), in, nil)
        if failSave {
            if errorCode(err) != "JOB_KEY_EXISTS" || second.ID != v.ID || remote.launches != 0 {
                t.Fatal(second, err)
            }
        } else if err != nil || second.ID == v.ID || remote.launches != 1 {
            t.Fatal(second, err)
        }
    }
}

func TestUncertainSubmissionRetainsIdentity(t *testing.T) {
    service, input, _, remote := executionFixture(t)
    old, err := service.Submit(context.Background(), input, nil)
    if err != nil {
        t.Fatal(err)
    }
    remote.lost = true
    remote.unknown = true
    current, err := service.Submit(context.Background(), input, nil)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "SUBMISSION_UNKNOWN" || current.ID == "" || current.ID == old.ID || remote.launches != 2 || remote.queries != 1 {
        t.Fatal(current, err, remote)
    }
    latest, err := service.Index.Run(input.Project.ID, current.ID)
    if err != nil || latest.ID != current.ID || latest.Submission != "uncertain" {
        t.Fatal(latest, err)
    }
}

func TestConfirmedSubmissionRejectionDoesNotReplaceAcceptedRun(t *testing.T) {
    service, input, _, remote := executionFixture(t)
    accepted, err := service.Submit(context.Background(), input, nil)
    if err != nil {
        t.Fatal(err)
    }
    remote.reject = "START_FAILED"
    rejected, err := service.Submit(context.Background(), input, nil)
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "START_FAILED" || rejected.ID == "" || rejected.ID == accepted.ID || remote.launches != 2 || remote.queries != 0 {
        t.Fatal(rejected, err, remote)
    }
    // Reopen SQLite: a confirmed rejection must retire the persisted attempt,
    // not merely return a preparation-shaped response to this caller.
    store := local.New(service.Index.(*local.Store).Dir)
    service.Index = store
    latest, err := service.Index.Run(input.Project.ID, accepted.ID)
    if err != nil || latest.ID != accepted.ID {
        t.Fatal(latest, err)
    }
    database, err := db.Open(context.Background(), store.Path, false)
    if err != nil {
        t.Fatal(err)
    }
    defer database.Close()
    var submission string
    var attempted *string
    if err := database.QueryRow("SELECT submission,attempted_at FROM runs WHERE id=?", rejected.ID).Scan(&submission, &attempted); err != nil {
        t.Fatal(err)
    }
    if submission != "preparing" || attempted != nil {
        t.Fatal(submission, attempted)
    }
}

func TestPersistenceFailureCannotStart(t *testing.T) {
    for _, failAt := range []int{1, 2} {
        service, input, sender, remote := executionFixture(t)
        service.Index = failRunSave(service.Index, failAt)
        result, err := service.Submit(context.Background(), input, nil)
        if err == nil || remote.launches != 0 || failAt == 1 && sender.calls != 0 {
            t.Fatal(failAt, err, sender, remote)
        }
        if refs, err := service.Index.Runs(input.Project.ID); err != nil || len(refs) != 0 {
            t.Fatal("promoted a preparation failure")
        }
        if failAt == 1 && result.ID != "" {
            t.Fatal("reported an identity that was not saved", result)
        }
        if failAt == 2 {
            saved, err := service.Index.Run(input.Project.ID, result.ID)
            if err != nil || result.ID == "" || result.Submission != "preparing" || result.StateError != "BAD_CONFIG" || saved.Submission != "preparing" {
                t.Fatal("failed intent save hid the prepared identity", result, saved, err)
            }
        }
    }
}

func TestBoundObservationWithIdenticalTimestamps(t *testing.T) {
    service, input, _, _ := executionFixture(t)
    one, err := service.Submit(context.Background(), input, nil)
    if err != nil {
        t.Fatal(err)
    }
    two, err := service.Submit(context.Background(), input, nil)
    if err != nil {
        t.Fatal(err)
    }
    ref := two.Ref
    ref.AttemptedAt = one.Ref.AttemptedAt
    if err := service.Index.SaveRun(context.Background(), ref); err != nil {
        t.Fatal(err)
    }
    actual, err := service.Index.Run(input.Project.ID, one.ID)
    if err != nil {
        t.Fatal(err)
    }
    result, err := service.Observe(context.Background(), actual, 0, 100, true)
    if err != nil || result.Target != "lab" || result.Status != "failed" {
        t.Fatal(result, err)
    }
    if request(actual, time.Nanosecond, nil).WaitMillis != 1 {
        t.Fatal("positive wait became an unbounded follow")
    }
}

func TestSubmitWithJobKeyPreservesJobKeyAndWebhookAllowInsecureHTTP(t *testing.T) {
    service, input, _, remote := executionFixture(t)
    store := service.Index.(*local.Store)
    input.Webhook.URL = "http://10.0.0.5/hook"
    input.Webhook.AllowInsecureHTTP = true
    input.JobKey = "train-exp-42"
    submitted, err := service.Submit(context.Background(), input, nil)
    if err != nil {
        t.Fatal(err)
    }
    if submitted.JobKey != "train-exp-42" || submitted.Ref.JobKey != "train-exp-42" {
        t.Fatalf("Submit dropped JobKey: %+v", submitted)
    }
    if !remote.request.WebhookAllowInsecureHTTP {
        t.Fatalf("Submit dropped WebhookAllowInsecureHTTP: %+v", remote.request)
    }
    saved, err := store.Run(input.Project.ID, submitted.ID)
    if err != nil || saved.JobKey != "train-exp-42" || saved.Submission != "submitted" {
        t.Fatalf("persisted RunRef lost JobKey: %+v err=%v", saved, err)
    }
    service.Observations = store
    if _, err := service.Observe(t.Context(), saved, 0, 0, true); err != nil {
        t.Fatal(err)
    }
    duplicate, err := service.Submit(t.Context(), input, nil)
    if errorCode(err) != "JOB_KEY_EXISTS" || duplicate.ID != saved.ID || duplicate.JobKey != input.JobKey || duplicate.Status != "failed" || remote.launches != 1 {
        t.Fatal(duplicate, err, remote.launches)
    }
}

func TestTrimTailBytesPreservesUTF8Boundaries(t *testing.T) {
    s := "你好世界"
    trimmed := trimTailBytes(s, 7)
    if !utf8.ValidString(trimmed) || trimmed != "世界" {
        t.Fatalf("got %q (valid=%v), want %q", trimmed, utf8.ValidString(trimmed), "世界")
    }
    if got := trimTailBytes(s, 0); got != "" {
        t.Fatalf("got %q, want empty", got)
    }
}

func TestFollowPromotesQueuedRunToSubmitted(t *testing.T) {
    service, input, _, _ := executionFixture(t)
    store := service.Index.(*local.Store)
    now := time.Now().UTC()
    ref := task.RunRef{
        ID:            "r_000000000000000000000099",
        ProjectID:     input.Project.ID,
        Target:        input.Target,
        Connection:    input.Connection,
        RemoteDir:     "/remote/project",
        Runner:        "/remote/runner",
        Version:       wire.Version,
        QueueTargetID: "queue-target",
        CreatedAt:     now,
        Submission:    "queued",
    }
    if err := store.SaveRun(context.Background(), ref); err != nil {
        t.Fatal(err)
    }
    attempted := now.Add(time.Second)
    req := request(ref, 0, nil)
    req.QueueTargetID = ref.QueueTargetID
    req.AttemptedAt = &attempted
    service.Remote = remoteStub{follow: followEvents([]wire.LogEvent{{
        Type:   "chunk",
        Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "running", Phase: "command", SupervisorPID: 456},
        Log:    wire.LogChunk{Text: "started\n"},
    }})}
    got, err := service.Follow(context.Background(), ref, 100, true, nil)
    if err != nil || got.Submission != "submitted" {
        t.Fatalf("Follow did not promote queued run: got=%+v err=%v", got, err)
    }
    saved, err := store.Run(ref.ProjectID, ref.ID)
    if err != nil || saved.Submission != "submitted" || saved.AttemptedAt == nil || !saved.AttemptedAt.Equal(attempted) {
        t.Fatalf("persisted queued run not promoted: %+v err=%v", saved, err)
    }
}

func TestFollowRetainsFailureTailAcrossChunksAndEmptyEnd(t *testing.T) {
    for _, tc := range []struct {
        status, before, after, want string
    }{
        {"failed", strings.Repeat("omit\n", 30) + strings.Repeat("keep\n", 30), strings.Repeat("last\n", 30), strings.Repeat("keep\n", 30) + strings.Repeat("last\n", 30)},
        {"lost", "outdated\n" + strings.Repeat("界", 12000), "host rebooted\n", strings.Repeat("界", (32*1024-len("host rebooted\n"))/len("界")) + "host rebooted\n"},
    } {
        t.Run(tc.status, func(t *testing.T) {
            service, input, _, _ := executionFixture(t)
            store := service.Index.(*local.Store)
            t.Cleanup(func() { store.Close() })
            service.Observations = store
            submitted, err := service.Submit(t.Context(), input, nil)
            if err != nil {
                t.Fatal(err)
            }
            started := &wire.RunRecord{
                FormatVersion: wire.FormatVersion, Request: request(submitted.Ref, 0, nil), Status: "running", Phase: "command", SupervisorPID: 123,
            }
            ended := *started
            ended.Status = tc.status
            service.Remote = remoteStub{follow: followEvents([]wire.LogEvent{
                {Type: "chunk", Record: started, Log: wire.LogChunk{Text: tc.before}},
                {Type: "chunk", Record: &ended, Log: wire.LogChunk{Text: tc.after}},
                {Type: "end", Record: &ended},
            })}
            got, err := service.Follow(t.Context(), submitted.Ref, 100, true, nil)
            if err != nil || got.Status != tc.status || got.Log != nil || got.LogTail != tc.want || !utf8.ValidString(got.LogTail) {
                t.Fatalf("follow %s: tail=%d bytes (want %d) err=%v", got.Status, len(got.LogTail), len(tc.want), err)
            }
            // No Remote is needed for the subsequent terminal status query.
            service.Remote = nil
            cached, err := service.ObserveCached(t.Context(), submitted.Ref, 0, true, false)
            if err != nil || cached.Status != tc.status || cached.LogTail != tc.want {
                t.Fatalf("status cache lost the streamed tail: status=%s, bytes=%d, err=%v", cached.Status, len(cached.LogTail), err)
            }
        })
    }
}

func TestObservedDurationAndSingleCappedFailureLog(t *testing.T) {
    s, input, _, _ := executionFixture(t)
    s.Observations = s.Index.(ObservationStore)
    started, err := s.Submit(t.Context(), input, nil)
    if err != nil || started.DurationMillis != nil {
        t.Fatalf("unobserved duration: %+v %v", started, err)
    }
    created := started.Ref.CreatedAt
    record := &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: request(started.Ref, 0, nil), Status: "running", SupervisorPID: 123, CreatedAt: created}
    log := strings.Repeat("old\n", 40) + strings.Repeat("new\n", 60)
    s.Remote = remoteStub{observe: func(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error) {
        return wire.Observation{Record: record, Log: wire.LogChunk{Text: log}}, nil
    }}
    v, err := s.Observe(t.Context(), started.Ref, 0, 1, true)
    if err != nil || v.DurationMillis == nil || *v.DurationMillis != v.ObservedAt.Sub(created).Milliseconds() {
        t.Fatalf("live duration: %+v %v", v, err)
    }
    saved, err := s.Inspect(input.Project.Root, started.Ref)
    if err != nil || saved.Status != "running" || !saved.ObservedAt.Equal(v.ObservedAt) {
        t.Fatal("offline status lost the dated observation", saved, err)
    }
    record.Status, record.CompletedAt = "failed", new(created.Add(20*time.Millisecond))
    if current, err := s.ObserveCached(t.Context(), started.Ref, 0, true, false); err != nil || current.Status != "failed" {
        t.Fatal("saved running state suppressed a fresh query", current, err)
    }
    v, err = s.Observe(t.Context(), started.Ref, 0, 100, true)
    if err != nil || v.DurationMillis == nil || *v.DurationMillis != 20 || v.Log == nil || v.LogTail != "" {
        t.Fatalf("explicit logs repeated failure tail or changed duration: %+v %v", v, err)
    }
    cached, err := s.ObserveCached(t.Context(), started.Ref, 0, true, false)
    if err != nil || cached.LogTail != strings.Repeat("new\n", 60) || cached.Log != nil || cached.DurationMillis == nil || *cached.DurationMillis != 20 {
        t.Fatalf("cached projection: duration=%v log bytes=%d err=%v", cached.DurationMillis, len(cached.LogTail), err)
    }
    log = strings.Repeat("界", 12000)
    record.CompletedAt = new(created.Add(-time.Second))
    v, err = s.Observe(t.Context(), started.Ref, 0, 0, true)
    if err != nil || v.Log != nil || len(v.LogTail) > 32*1024 || !utf8.ValidString(v.LogTail) || v.DurationMillis == nil || *v.DurationMillis != 0 {
        t.Fatalf("clock skew or cap: duration=%v log bytes=%d err=%v", v.DurationMillis, len(v.LogTail), err)
    }
}
