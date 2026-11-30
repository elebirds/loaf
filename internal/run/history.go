package run

import (
    "context"
    "encoding/json"
    "errors"
    "slices"
    "sync"
    "time"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

// HistoryFilters narrows saved submission attempts before querying their bound
// machines. Status filtering happens after observation and never expands a scan.
type HistoryFilters struct {
    Statuses []string   `json:"statuses,omitempty"`
    Target   string     `json:"target,omitempty"`
    Since    *time.Time `json:"since,omitempty"`
    Until    *time.Time `json:"until,omitempty"`
    Name     string     `json:"name,omitempty"`
    Tags     []string   `json:"tags,omitempty"`
    Refresh  bool       `json:"refresh,omitempty"`
}

// Validate rejects unknown statuses and inverted, inclusive submission boundaries.
func (f HistoryFilters) Validate() error {
    if _, err := task.NormalizeRunMetadata(task.RunMetadata{Name: f.Name, Tags: f.Tags}); err != nil {
        return err
    }
    for _, status := range f.Statuses {
        switch status {
        case "queued", "starting", "running", "succeeded", "failed", "stopped", "lost", "unknown":
        default:
            return fault.Invalid("--status", "invalid_value", "ps_invalid_status")
        }
    }
    if f.Since != nil && f.Until != nil && f.Since.After(*f.Until) {
        return fault.Invalid("--since/--until", "conflicting_arguments", "ps_invalid_range")
    }
    return nil
}

// History is one bounded current-project observation.
type History struct {
    Runs        []View         `json:"runs"`
    Total       int            `json:"total"`
    Truncated   bool           `json:"truncated"`
    Eligible    int            `json:"eligible"`
    Examined    int            `json:"examined"`
    Limit       int            `json:"limit"`
    Matched     int            `json:"matched"`
    Unresolved  int            `json:"unresolved"`
    StateErrors int            `json:"state_errors"`
    Filters     HistoryFilters `json:"filters"`
    Source      string         `json:"source,omitempty"`
}

// History queries at most limit locally eligible entries and shares a 20-second
// list budget. Already confirmed terminal runs use local cache unless Refresh is set.
func (s Service) History(ctx context.Context, projectID string, filters HistoryFilters, limit int, batch bool) (History, error) {
    return s.history(ctx, projectID, filters, limit, batch, false)
}

// LocalHistory lists saved facts without SSH, credentials, or runner deployment.
func (s Service) LocalHistory(ctx context.Context, projectID string, filters HistoryFilters, limit int) (History, error) {
    return s.history(ctx, projectID, filters, limit, true, true)
}

func (s Service) history(ctx context.Context, projectID string, filters HistoryFilters, limit int, batch, local bool) (History, error) {
    result := History{Runs: []View{}, Limit: limit, Filters: filters}
    if err := filters.Validate(); err != nil {
        return result, err
    }
    if local && len(filters.Statuses) != 0 {
        return result, fault.Invalid("--local/--status", "conflicting_arguments", "ps_local_status")
    }
    if local {
        result.Source = "local"
    }
    if limit < 1 || limit > 1000 {
        return result, fault.Invalid("--limit", "out_of_range", "ps_invalid_limit")
    }
    refs, err := s.Index.Runs(projectID)
    if err != nil {
        return result, err
    }
    result.Total = len(refs)
    eligible := make([]task.RunRef, 0, len(refs))
    for _, ref := range refs {
        if filters.Target != "" && ref.Target != filters.Target {
            continue
        }
        ts := refTimestamp(ref)
        if filters.Since != nil && ts.Before(*filters.Since) || filters.Until != nil && ts.After(*filters.Until) {
            continue
        }
        ref, err = s.describe(ref)
        if err != nil {
            return result, err
        }
        if filters.Name != "" && ref.Name != filters.Name {
            continue
        }
        matched := true
        for _, tag := range filters.Tags {
            if !slices.Contains(ref.Tags, tag) {
                matched = false
                break
            }
        }
        if !matched {
            continue
        }
        eligible = append(eligible, ref)
    }
    result.Eligible = len(eligible)
    queryCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
    defer cancel()
    candidates := eligible[:min(len(eligible), limit)]
    if local {
        for _, ref := range candidates {
            v, err := s.localView(ref)
            if err != nil {
                return result, err
            }
            result.Runs = append(result.Runs, v)
        }
        result.Examined, result.Matched = len(candidates), len(candidates)
        result.Truncated = len(candidates) < result.Eligible
        return result, nil
    }
    observations := s.observeHistory(queryCtx, candidates, batch, filters.Refresh)
    failed := false
    for _, item := range observations {
        if !item.examined {
            failed = true
            continue
        }
        observed, err := item.view, item.err
        result.Examined++
        if observed.StateError != "" {
            result.StateErrors++
        }
        if err != nil {
            if observed.QueryError == "" && observed.StateError == "" {
                observed.QueryError = errorCode(err)
            }
        }
        if observed.QueryError != "" {
            failed = true
            result.Unresolved++
            result.Runs = append(result.Runs, observed)
            continue
        }
        if !filters.matchesStatus(observed.Status) {
            if observed.StateError != "" {
                result.Runs = append(result.Runs, observed)
            }
            continue
        }
        result.Matched++
        result.Runs = append(result.Runs, observed)
    }
    result.Truncated = result.Examined < result.Eligible
    if failed {
        return result, fault.New("QUERY_PARTIAL", "run_query_partial", nil)
    }
    if result.StateErrors > 0 {
        return result, fault.New("STATE_PARTIAL", "run_state_partial", nil)
    }
    return result, nil
}

func (f HistoryFilters) matchesStatus(status string) bool {
    if len(f.Statuses) == 0 {
        return true
    }
    for _, allowed := range f.Statuses {
        if status == allowed {
            return true
        }
    }
    return false
}

type historyObservation struct {
    view        View
    err         error
    examined    bool
    interrupted bool
}

func (s Service) observeHistory(ctx context.Context, refs []task.RunRef, batch, refresh bool) []historyObservation {
    return s.observeBounded(ctx, refs, batch, refresh, 0, func(ctx context.Context, ref task.RunRef, wait time.Duration, tail int, batch bool) (View, error) {
        return s.ObserveCached(ctx, ref, wait, tail, batch, refresh)
    })
}

func (s Service) observeBounded(ctx context.Context, refs []task.RunRef, batch, refresh bool, perRun time.Duration, observe func(context.Context, task.RunRef, time.Duration, int, bool) (View, error)) []historyObservation {
    observations := make([]historyObservation, len(refs))
    if len(refs) == 0 {
        return observations
    }
    // Fast-path: group non-queued, non-cleaned direct runs by target+root for batch RPC if Remote supports it.
    var remainingIdx []int
    batchRemote, hasBatch := s.Remote.(BatchRemote)
    type batchKey struct {
        target, connection, runner, remoteDir, projectID, version string
    }
    groups := map[batchKey][]int{}
    for i, ref := range refs {
        if hasBatch && ref.Cleanup == nil && ref.QueueRequestID == "" && ref.Submission == "submitted" {
            // Check cached terminal first when caller allows cached reads; Wait and --refresh always query live.
            if !refresh && perRun == 0 {
                if cached, ok := s.cachedTerminalView(ref); ok {
                    observations[i] = historyObservation{view: cached, examined: true}
                    continue
                }
            }
            connBytes, err := json.Marshal(ref.Connection)
            if err != nil {
                remainingIdx = append(remainingIdx, i)
                continue
            }
            key := batchKey{ref.Target, string(connBytes), ref.Runner, ref.RemoteDir, ref.ProjectID, ref.Version}
            groups[key] = append(groups[key], i)
        } else {
            remainingIdx = append(remainingIdx, i)
        }
    }
    if hasBatch && len(groups) > 0 {
        for _, idxs := range groups {
            if len(idxs) < 2 {
                remainingIdx = append(remainingIdx, idxs...)
                continue
            }
            first := refs[idxs[0]]
            prepared, err := s.prepareRef(ctx, first, batch)
            if err != nil {
                for _, idx := range idxs {
                    ref := refs[idx]
                    v := view(ref, nil)
                    v.QueryError = errorCode(err)
                    var stateErr error
                    if ctx.Err() == nil {
                        if remErr := s.remember(ctx, ref, v, err); remErr != nil {
                            stateErr = recordStateError(&v, remErr)
                        }
                    }
                    observations[idx] = historyObservation{view: v, err: errors.Join(err, stateErr), examined: true, interrupted: ctx.Err() != nil}
                }
                continue
            }
            ids := make([]string, len(idxs))
            for k, idx := range idxs {
                ids[k] = refs[idx].ID
            }
            req := wire.Request{
                FormatVersion: wire.FormatVersion,
                Version:       first.Version,
                Action:        "status-batch",
                Root:          first.RemoteDir,
                ProjectID:     first.ProjectID,
                RunIDs:        ids,
                Tail:          DefaultFailureLogTailLines,
            }
            records, tails, err := batchRemote.StatusBatch(ctx, first.Connection, prepared.Runner, req, batch)
            if err != nil {
                queryErr := err
                if ctx.Err() == nil {
                    queryErr = remoteFault(err)
                }
                for _, idx := range idxs {
                    ref := refs[idx]
                    v := view(ref, nil)
                    v.QueryError = errorCode(queryErr)
                    var stateErr error
                    if ctx.Err() == nil {
                        if remErr := s.remember(ctx, ref, v, queryErr); remErr != nil {
                            stateErr = recordStateError(&v, remErr)
                        }
                    }
                    observations[idx] = historyObservation{view: v, err: errors.Join(queryErr, stateErr), examined: true, interrupted: ctx.Err() != nil}
                }
                continue
            }
            now := time.Now().UTC()
            for _, idx := range idxs {
                ref := refs[idx]
                rec := records[ref.ID]
                if rec == nil {
                    qErr := fault.New("RUN_NOT_FOUND", "run_not_found", nil)
                    v := view(ref, nil)
                    v.QueryError = errorCode(qErr)
                    var stateErr error
                    if remErr := s.remember(ctx, ref, v, qErr); remErr != nil {
                        stateErr = recordStateError(&v, remErr)
                    }
                    observations[idx] = historyObservation{view: v, err: errors.Join(qErr, stateErr), examined: true}
                    continue
                }
                if !matching(ref, rec) {
                    qErr := fault.New("BAD_RESPONSE", "run_query", nil)
                    v := view(ref, nil)
                    v.QueryError = errorCode(qErr)
                    var stateErr error
                    if remErr := s.remember(ctx, ref, v, qErr); remErr != nil {
                        stateErr = recordStateError(&v, remErr)
                    }
                    observations[idx] = historyObservation{view: v, err: errors.Join(qErr, stateErr), examined: true}
                    continue
                }
                v := view(ref, rec)
                v.ObservedAt = now
                if (v.Status == "failed" || v.Status == "lost") && tails[ref.ID] != "" {
                    v.LogTail = trimTailBytes(tails[ref.ID], 32*1024)
                }
                var stateErr error
                if remErr := s.remember(ctx, ref, v, nil); remErr != nil {
                    stateErr = recordStateError(&v, remErr)
                }
                observations[idx] = historyObservation{view: v, err: stateErr, examined: true}
            }
        }
    }
    if len(remainingIdx) == 0 {
        return observations
    }
    jobs := make(chan int)
    var workers sync.WaitGroup
    count := 4
    if !batch {
        count = 1
    }
    for i := 0; i < min(count, len(remainingIdx)); i++ {
        workers.Add(1)
        go func() {
            defer workers.Done()
            for idx := range jobs {
                if ctx.Err() != nil {
                    return
                }
                query, cancel := context.WithCancel(ctx)
                if perRun > 0 {
                    cancel()
                    query, cancel = context.WithTimeout(ctx, perRun)
                }
                observed, err := observe(query, refs[idx], 0, 0, batch)
                cancel()
                observed.Log = nil
                observations[idx] = historyObservation{view: observed, err: err, examined: true, interrupted: err != nil && ctx.Err() != nil}
            }
        }()
    }
    order, rest := []int{}, []int{}
    seen := map[string]bool{}
    for _, idx := range remainingIdx {
        ref := refs[idx]
        if seen[ref.Target] {
            rest = append(rest, idx)
        } else {
            seen[ref.Target] = true
            order = append(order, idx)
        }
    }
    order = append(order, rest...)
submit:
    for _, idx := range order {
        select {
        case jobs <- idx:
        case <-ctx.Done():
            break submit
        }
    }
    close(jobs)
    workers.Wait()
    return observations
}
