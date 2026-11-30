package run

import (
    "context"
    "errors"
    "fmt"
    "slices"
    "sync"
    "sync/atomic"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/queue"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

type historyIndex struct{ refs []task.RunRef }

func (i historyIndex) Runs(string) ([]task.RunRef, error)         { return i.refs, nil }
func (i historyIndex) SaveRun(context.Context, task.RunRef) error { return nil }
func (i historyIndex) Run(project, id string) (task.RunRef, error) {
    for _, ref := range i.refs {
        if ref.ProjectID == project && ref.ID == id {
            return ref, nil
        }
    }
    return task.RunRef{}, fault.New("RUN_NOT_FOUND", "run_not_found", nil)
}

type historyRemote struct {
    localRemote
    mu     sync.Mutex
    status map[string]string
    seen   []string
    fail   string
    cancel context.CancelFunc
}

func (r *historyRemote) Observe(_ context.Context, target config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
    r.mu.Lock()
    r.seen = append(r.seen, req.RunID)
    r.mu.Unlock()
    if target.Destination != "saved-connection" {
        return wire.Observation{}, errors.New("redirected saved connection")
    }
    if req.RunID == r.fail {
        return wire.Observation{}, fault.New("SSH_FAILED", "ssh_failed", nil)
    }
    if r.cancel != nil {
        r.cancel()
    }
    return wire.Observation{Record: &wire.RunRecord{FormatVersion: 1, Request: req, Status: r.status[req.RunID], SupervisorPID: 123}}, nil
}
func historyRefs() []task.RunRef {
    refs := []task.RunRef{}
    now := time.Date(2026, 10, 21, 0, 0, 0, 0, time.UTC)
    for i := 0; i < 6; i++ {
        attempted := now.Add(-time.Duration(i) * time.Hour)
        refs = append(refs, task.RunRef{ID: fmt.Sprintf("run-%d", i), ProjectID: "project", Target: "lab", Connection: config.Target{Destination: "saved-connection"}, CreatedAt: now.Add(-48 * time.Hour), AttemptedAt: &attempted, RemoteDir: "/remote/project", Runner: "/runner", Version: wire.Version})
    }
    return refs
}

func TestHistoryLocalFiltersPrecedeBoundedStatusQueries(t *testing.T) {
    refs := historyRefs()
    refs[0].Target = "other"
    remote := &historyRemote{status: map[string]string{"run-1": "running", "run-2": "running", "run-3": "failed", "run-4": "failed"}}
    service := Service{Index: historyIndex{refs}, Remote: remote}
    result, err := service.History(context.Background(), "project", HistoryFilters{Target: "lab", Since: refs[4].AttemptedAt, Until: refs[1].AttemptedAt, Statuses: []string{"failed"}}, 2, true)
    slices.Sort(remote.seen)
    if err != nil || result.Total != 6 || result.Eligible != 4 || result.Examined != 2 || result.Matched != 0 || result.Unresolved != 0 || !result.Truncated || len(result.Runs) != 0 || len(remote.seen) != 2 || remote.seen[0] != "run-1" || remote.seen[1] != "run-2" {
        t.Fatal(result, err, remote.seen)
    }
    // A larger explicit bound reaches matching older entries, not a hidden
    // second scan behind a small limit. Inclusive timestamps select both ends.
    result, err = service.History(context.Background(), "project", result.Filters, 4, true)
    if err != nil || result.Examined != 4 || result.Matched != 2 || result.Truncated || len(result.Runs) != 2 || result.Runs[1].ID != "run-4" {
        t.Fatal(result, err)
    }
}

func TestHistoryRetainsUnresolvedRowsWithStatusFilter(t *testing.T) {
    refs := historyRefs()[:3]
    remote := &historyRemote{status: map[string]string{"run-1": "failed", "run-2": "succeeded"}, fail: "run-0"}
    service := Service{Index: historyIndex{refs}, Remote: remote}
    result, err := service.History(context.Background(), "project", HistoryFilters{Statuses: []string{"failed"}}, 20, true)
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "QUERY_PARTIAL" || result.Matched != 1 || result.Unresolved != 1 || result.Examined != 3 || result.Truncated || len(result.Runs) != 2 || result.Runs[0].Status != "unknown" || result.Runs[0].QueryError != "SSH_FAILED" || result.Runs[1].Status != "failed" {
        t.Fatal(result, err)
    }
    remote.fail = ""
    remote.status["run-0"] = "unknown"
    result, err = service.History(context.Background(), "project", HistoryFilters{Statuses: []string{"unknown", "succeeded"}}, 20, true)
    if err != nil || result.Matched != 2 || result.Unresolved != 0 || len(result.Runs) != 2 {
        t.Fatal(result, err)
    }
}

func TestHistoryCancellationPreservesCompletedObservations(t *testing.T) {
    ctx, cancel := context.WithCancel(context.Background())
    defer cancel()
    remote := &historyRemote{status: map[string]string{"run-0": "running", "run-1": "running", "run-2": "running", "run-3": "running"}, cancel: cancel}
    service := Service{Index: historyIndex{historyRefs()}, Remote: remote}
    result, err := service.History(ctx, "project", HistoryFilters{}, 20, true)
    var failure *fault.Error
    if !errors.As(err, &failure) || failure.Code != "QUERY_PARTIAL" || result.Examined < 1 || result.Examined > 4 || !result.Truncated || len(remote.seen) != result.Examined || len(result.Runs) != result.Examined {
        t.Fatal(result, err, remote.seen)
    }
}

func TestHistoryRejectsInvalidFiltersBeforeQueries(t *testing.T) {
    refs := historyRefs()
    remote := &historyRemote{}
    service := Service{Index: historyIndex{refs}, Remote: remote}
    for _, filter := range []HistoryFilters{{Statuses: []string{"complete"}}, {Statuses: []string{""}}, {Since: refs[0].AttemptedAt, Until: refs[1].AttemptedAt}} {
        if _, err := service.History(context.Background(), "project", filter, 20, true); err == nil {
            t.Fatal("accepted filters", filter)
        }
    }
    if _, err := service.History(context.Background(), "project", HistoryFilters{}, 0, true); err == nil {
        t.Fatal("accepted unbounded zero")
    }
    if len(remote.seen) != 0 {
        t.Fatal(remote.seen)
    }
}

type blockingHistoryRemote struct {
    localRemote
    entered chan struct{}
    release chan struct{}
    batches chan bool
}

func (r blockingHistoryRemote) Observe(ctx context.Context, _ config.Target, _ string, req wire.Request, batch bool) (wire.Observation, error) {
    r.batches <- batch
    r.entered <- struct{}{}
    select {
    case <-r.release:
    case <-ctx.Done():
        return wire.Observation{}, ctx.Err()
    }
    return wire.Observation{Record: &wire.RunRecord{FormatVersion: 1, Request: req, Status: "running", SupervisorPID: 123}}, nil
}

func TestHistorySerializesInteractiveAuthentication(t *testing.T) {
    for _, batch := range []bool{false, true} {
        t.Run(fmt.Sprint(batch), func(t *testing.T) {
            ctx, cancel := context.WithCancel(context.Background())
            defer cancel()
            remote := blockingHistoryRemote{entered: make(chan struct{}, 6), release: make(chan struct{}), batches: make(chan bool, 6)}
            service := Service{Index: historyIndex{historyRefs()}, Remote: &remote}
            done := make(chan struct{})
            var result History
            go func() { defer close(done); result, _ = service.History(ctx, "project", HistoryFilters{}, 20, batch) }()
            workers := 1
            if batch {
                workers = 4
            }
            for i := 0; i < workers; i++ {
                select {
                case <-remote.entered:
                case <-time.After(3 * time.Second):
                    t.Fatal("worker did not reach observation")
                }
            }
            // Cancellation leaves admitted requests blocked until their context
            // closes and prevents additional workers from starting afterward.
            cancel()
            <-done
            if result.Examined != workers || len(remote.batches) != workers || !result.Truncated {
                t.Fatal(result, len(remote.batches))
            }
            for len(remote.batches) > 0 {
                if got := <-remote.batches; got != batch {
                    t.Fatal("changed SSH authentication mode", got, batch)
                }
            }
        })
    }
}

type slowTargetRemote struct {
    localRemote
    fastID string
    cancel context.CancelFunc
}

func (r *slowTargetRemote) Observe(ctx context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
    if req.RunID != r.fastID {
        <-ctx.Done()
        return wire.Observation{}, ctx.Err()
    }
    r.cancel()
    return wire.Observation{Record: &wire.RunRecord{FormatVersion: 1, Request: req, Status: "succeeded", SupervisorPID: 123}}, nil
}

func TestHistoryDoesNotLetSlowAliasMonopolizeWorkers(t *testing.T) {
    ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
    defer cancel()
    refs := historyRefs()[:5]
    refs[4].Target = "available"
    remote := &slowTargetRemote{fastID: refs[4].ID, cancel: cancel}
    service := Service{Index: historyIndex{refs}, Remote: remote}
    result, err := service.History(ctx, "project", HistoryFilters{}, 5, true)
    if err == nil || result.Matched != 1 {
        t.Fatal(result, err)
    }
    found := false
    for _, observed := range result.Runs {
        if observed.ID == refs[4].ID && observed.Status == "succeeded" && observed.QueryError == "" {
            found = true
        }
    }
    if !found {
        t.Fatal("available machine was hidden behind slow alias entries", result)
    }
}

type batchHistoryRemote struct {
    localRemote
    mu           sync.Mutex
    batchCalls   int
    batchTargets []string
    observeCalls int
    batchErr     error
}

func (r *batchHistoryRemote) StatusBatch(_ context.Context, target config.Target, _ string, req wire.Request, _ bool) (map[string]*wire.RunRecord, map[string]string, error) {
    r.mu.Lock()
    r.batchCalls++
    r.batchTargets = append(r.batchTargets, target.Destination)
    r.mu.Unlock()
    if r.batchErr != nil {
        return nil, nil, r.batchErr
    }
    records := make(map[string]*wire.RunRecord, len(req.RunIDs))
    for _, id := range req.RunIDs {
        reqCopy := req
        reqCopy.RunID = id
        records[id] = &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: reqCopy, Status: "running", Phase: "command", SupervisorPID: 123}
    }
    return records, nil, nil
}

func (r *batchHistoryRemote) Observe(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
    r.mu.Lock()
    r.observeCalls++
    r.mu.Unlock()
    return wire.Observation{Record: &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "running", Phase: "command", SupervisorPID: 123}}, nil
}

func TestHistoryBatchNoPerRunFallbackSeparatesConnectionsAndPropagatesStateErrors(t *testing.T) {
    // 1. StatusBatch failure must NOT fan out into N individual Observe calls.
    refs := historyRefs()[:3]
    for i := range refs {
        refs[i].Submission = "submitted"
    }
    remote := &batchHistoryRemote{batchErr: fault.New("SSH_FAILED", "ssh_failed", nil)}
    service := Service{Index: historyIndex{refs}, Remote: remote}
    res, err := service.History(context.Background(), "project", HistoryFilters{}, 20, true)
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "QUERY_PARTIAL" || remote.batchCalls != 1 || remote.observeCalls != 0 || res.Unresolved != 3 {
        t.Fatalf("batch failure fell back per-run: batch=%d observe=%d res=%+v err=%v", remote.batchCalls, remote.observeCalls, res, err)
    }

    // 2. Runs with the same target alias but different Connection must NOT share a batch.
    refsSplit := historyRefs()[:4]
    for i := range refsSplit {
        refsSplit[i].Submission = "submitted"
    }
    refsSplit[0].Connection.Destination = "host-a"
    refsSplit[1].Connection.Destination = "host-a"
    refsSplit[2].Connection.Destination = "host-b"
    refsSplit[3].Connection.Destination = "host-b"
    remote2 := &batchHistoryRemote{}
    service2 := Service{Index: historyIndex{refsSplit}, Remote: remote2}
    res2, err := service2.History(context.Background(), "project", HistoryFilters{}, 20, true)
    if err != nil || remote2.batchCalls != 2 || res2.Matched != 4 {
        t.Fatalf("same alias different connections were merged: calls=%d targets=%v res=%+v err=%v", remote2.batchCalls, remote2.batchTargets, res2, err)
    }

    // 3. Observation persistence error in batch mode must propagate via StateError / STATE_PARTIAL.
    remote3 := &batchHistoryRemote{}
    service3 := Service{Index: historyIndex{refs}, Remote: remote3, Observations: failingObservations{}}
    res3, err := service3.History(context.Background(), "project", HistoryFilters{}, 20, true)
    if !errors.As(err, &f) || f.Code != "STATE_PARTIAL" || res3.StateErrors != 3 {
        t.Fatalf("batch remember error swallowed: res=%+v err=%v", res3, err)
    }
}

type statusRecordsRemote struct {
    Remote
    records map[string]*wire.RunRecord
    ids     []string
}

func (r *statusRecordsRemote) StatusBatch(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (map[string]*wire.RunRecord, map[string]string, error) {
    r.ids = slices.Clone(req.RunIDs)
    return r.records, nil, nil
}

type historyQueue struct {
    QueueObserver
    listed []task.RunRef
    shows  atomic.Int32
    found  map[string]queue.Request
}

func (q *historyQueue) ListQueue(_ context.Context, refs []task.RunRef, _ bool) (map[string]queue.Request, error) {
    q.listed = append(q.listed, refs...)
    return q.found, nil
}

func (q *historyQueue) ObserveQueue(_ context.Context, ref task.RunRef, _ bool) (*queue.Request, error) {
    q.shows.Add(1)
    return &queue.Request{ID: ref.QueueRequestID, RunID: ref.ID, ProjectID: ref.ProjectID, State: "queued"}, nil
}

func TestHistoryBatchesDispatchedQueuedAndUndispatchedAdmissions(t *testing.T) {
    refs := historyRefs()[:6]
    for i := range refs {
        refs[i].Submission, refs[i].QueueRequestID = "queued", fmt.Sprintf("queue-%d", i)
    }
    refs[0].Submission = "submitted"
    now := time.Now().UTC()
    records := map[string]*wire.RunRecord{
        refs[0].ID: {FormatVersion: wire.FormatVersion, Request: request(refs[0], 0, 0), Status: "running", SupervisorPID: 123},
        refs[1].ID: {FormatVersion: wire.FormatVersion, Request: request(refs[1], 0, 0), Status: "running", SupervisorPID: 123},
        refs[2].ID: {FormatVersion: wire.FormatVersion, Request: request(refs[2], 0, 0), Status: "preparing", Phase: "prepared"},
    }
    records[refs[0].ID].Request.QueueRequestID = refs[0].QueueRequestID
    records[refs[1].ID].Request.QueueRequestID = refs[1].QueueRequestID
    records[refs[1].ID].Request.AttemptedAt = &now
    pending := func(i int, state, reason string) queue.Request {
        ref := refs[i]
        return queue.Request{ID: ref.QueueRequestID, RunID: ref.ID, ProjectID: ref.ProjectID, State: state, ReasonCode: reason, UpdatedAt: now}
    }
    remote := &statusRecordsRemote{records: records}
    admissions := &historyQueue{found: map[string]queue.Request{
        refs[2].ID: pending(2, "queued", ""),
        refs[3].ID: pending(3, "canceled", ""),
        refs[4].ID: pending(4, "completed", "START_FAILED"),
        // The final missing row must fall back to its bound show, once.
    }}
    s := Service{Index: historyIndex{refs}, Remote: remote, Queue: admissions}
    result, err := s.History(t.Context(), "project", HistoryFilters{}, len(refs), true)
    if err != nil || result.Examined != len(refs) || len(remote.ids) != len(refs) || len(admissions.listed) != 4 || admissions.shows.Load() != 1 {
        t.Fatalf("status batch=%v queue list=%d queue shows=%d history=%+v err=%v", remote.ids, len(admissions.listed), admissions.shows.Load(), result, err)
    }
    for i, status := range []string{"running", "running", "queued", "stopped", "failed", "queued"} {
        if got := result.Runs[i]; got.ID != refs[i].ID || got.Status != status || got.QueryError != "" {
            t.Fatalf("row %d: %+v", i, got)
        }
    }
    if result.Runs[1].Submission != "submitted" || result.Runs[1].Ref.AttemptedAt == nil || result.Runs[4].Reason != "START_FAILED" {
        t.Fatal("batch did not preserve dispatch or rejection facts", result.Runs)
    }
}
