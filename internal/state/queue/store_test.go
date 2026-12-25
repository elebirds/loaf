package queuestate

import (
    "context"
    "database/sql"
    "errors"
    "fmt"
    "path/filepath"
    "slices"
    "sync"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/queue"
    "github.com/elebirds/loaf/internal/testutil"
    "github.com/elebirds/loaf/internal/wire"
)

func newStore(t *testing.T) *Store {
    t.Helper()
    ctx := context.Background()
    s, err := Open(ctx, filepath.Join(t.TempDir(), "queue", "state.sqlite3"), Identity{Host: "host-user-1", Binding: "standard:instance-1"}, true)
    if err != nil {
        t.Fatal(err)
    }
    if _, err := s.ConfigureOptions(t.Context(), 1, nil, 1, nil); err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { s.Close() })
    return s
}

func enqueue(t *testing.T, s *Store, id, project string) Entry {
    t.Helper()
    now := time.Now().UTC()
    e, err := s.Enqueue(context.Background(), queue.Request{FormatVersion: 1, ProjectID: project, RunID: id, TargetID: s.TargetID, CreatedAt: now}, wire.Request{Version: "test", Root: "/remote/" + project, Args: []string{"python3", "train.py"}, Env: map[string]string{"SECRET": "private"}, Outputs: []string{"outputs"}})
    if err != nil {
        t.Fatal(err)
    }
    return e
}

func TestAdmissionFIFOSharedCapacityAndDurableEvents(t *testing.T) {
    ctx := context.Background()
    s := newStore(t)
    enqueue(t, s, "r_2", "project_2")
    enqueue(t, s, "r_1", "project_1")
    selected, err := s.Reserve(ctx)
    if err != nil || len(selected) != 1 || selected[0].Request.RunID != "r_2" {
        t.Fatalf("selected=%v error=%v", selected, err)
    }
    if again, err := s.Reserve(ctx); err != nil || len(again) != 0 {
        t.Fatalf("oversubscribed: %v %v", again, err)
    }
    if _, err := s.MarkAttempted(ctx, "r_2"); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Unconfirmed(ctx, "r_2", "QUEUE_DISPATCH_UNCONFIRMED"); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Unconfirmed(ctx, "r_2", "QUEUE_DISPATCH_UNCONFIRMED"); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Confirm(ctx, "r_2", true); err != nil {
        t.Fatal(err)
    }
    selected, err = s.Reserve(ctx)
    if err != nil || len(selected) != 1 || selected[0].Request.RunID != "r_1" {
        t.Fatalf("did not advance FIFO: %v %v", selected, err)
    }
}

func TestPriorityRanksOnlyWaitingRunsAcrossProjects(t *testing.T) {
    s := newStore(t)
    ctx := t.Context()
    enqueue(t, s, "running", "a")
    if _, err := s.Reserve(ctx); err != nil {
        t.Fatal(err)
    }
    for _, input := range []struct {
        id, project string
        priority    int
    }{
        {"low", "a", -1}, {"normal", "b", 0}, {"first", "b", 10}, {"second", "a", 10},
    } {
        r := queue.Request{FormatVersion: queue.Version, RunID: input.id, ProjectID: input.project, TargetID: s.TargetID, CreatedAt: time.Now().UTC(), Priority: input.priority}
        if _, err := s.Enqueue(ctx, r, wire.Request{Version: "test", Root: "/" + input.project}); err != nil {
            t.Fatal(err)
        }
    }
    if got, err := s.Reserve(ctx); err != nil || len(got) != 0 {
        t.Fatal("preempted an existing reservation", got, err)
    }
    list, more, err := s.List(ctx, 5)
    if err != nil || more || len(list) != 5 || list[0].Request.RunID != "running" {
        t.Fatal(list, more, err)
    }
    order := []string{"first", "second", "normal", "low"}
    for i, id := range order {
        r := list[i+1].Request
        e, err := s.Run(ctx, id)
        if err != nil || r.RunID != id || r.Position == nil || *r.Position != i+1 || e.Request.Position == nil || *e.Request.Position != i+1 {
            t.Fatal(id, r, e.Request, err)
        }
    }
    if err := s.CompleteByRunID(ctx, "running", "RUN_CLEANED"); err != nil {
        t.Fatal(err)
    }
    for _, id := range order {
        selected, err := s.Reserve(ctx)
        if err != nil || len(selected) != 1 || selected[0].Request.RunID != id {
            t.Fatal(id, selected, err)
        }
        if err := s.CompleteByRunID(ctx, id, "RUN_CLEANED"); err != nil {
            t.Fatal(err)
        }
    }
}

func TestReserveReadsOnlyOldestAvailableRequests(t *testing.T) {
    ctx := t.Context()
    s := newStore(t)
    if _, err := s.ConfigureOptions(ctx, 2, nil, 0, nil); err != nil {
        t.Fatal(err)
    }
    for _, id := range []string{"r_z_oldest", "r_gap", "r_a_next", "r_tail"} {
        enqueue(t, s, id, "project")
    }
    gap, err := s.Run(ctx, "r_gap")
    if err != nil {
        t.Fatal(err)
    }
    if _, err := s.Cancel(ctx, gap.Request, gap.Execution); err != nil {
        t.Fatal(err)
    }
    // The next batch's execution input must not be decoded in this transaction.
    if _, err := s.database.ExecContext(ctx, "UPDATE queue_requests SET execution=? WHERE run_id=?", []byte("not-json"), "r_tail"); err != nil {
        t.Fatal(err)
    }
    selected, err := s.Reserve(ctx)
    if err != nil || len(selected) != 2 {
        t.Fatalf("selected=%v, err=%v", selected, err)
    }
    for i, id := range []string{"r_z_oldest", "r_a_next"} {
        r := selected[i].Request
        if r.RunID != id || r.Sequence != uint64(1+2*i) || r.State != "dispatching" || r.SlotIndex == nil || *r.SlotIndex != i {
            t.Fatalf("reservation %d: %+v", i, r)
        }
    }
    status, err := s.Status(ctx)
    if err != nil || status.Reserved != 2 || status.Queued != 1 {
        t.Fatalf("wrong persisted capacity: %+v %v", status, err)
    }
}

func TestCanceledRequestRetainsNoStart(t *testing.T) {
    ctx := context.Background()
    s := newStore(t)
    prepared := enqueue(t, s, "r_cancel", "project_1")
    other := prepared.Execution
    other.Root = "/another"
    if _, err := s.Cancel(ctx, prepared.Request, other); err == nil || err.Error() != "QUEUE_IDENTITY_MISMATCH" {
        t.Fatalf("accepted a different binding: %v", err)
    }
    if got, err := s.Run(ctx, prepared.Request.RunID); err != nil || got.Request.State != "queued" {
        t.Fatal("wrong binding canceled work", got, err)
    }
    if _, err := s.Cancel(ctx, prepared.Request, prepared.Execution); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Enqueue(ctx, prepared.Request, prepared.Execution); err == nil {
        t.Fatal("canceled request readmitted")
    }
    if _, err := s.MarkAttempted(ctx, "r_cancel"); err == nil {
        t.Fatal("canceled request attempted")
    }
    existing, err := s.Run(ctx, prepared.Request.RunID)
    if err != nil || existing.Request.State != "canceled" {
        t.Fatalf("identity was replaced: %v %v", existing.Request, err)
    }
    changed := prepared.Execution
    changed.Args = []string{"different"}
    if _, err = s.Enqueue(ctx, prepared.Request, changed); err == nil {
        t.Fatal("frozen input replaced")
    }
}

func TestIdentityRefusesCloneAndSupportsAutoRebindAndGPUSlots(t *testing.T) {
    ctx := context.Background()
    s := newStore(t)
    path := s.Path
    if _, err := Open(ctx, path, Identity{Host: "other-host", Binding: "standard:instance-1"}, true); err == nil {
        t.Fatal("cloned host accepted without autoRebind")
    }
    if _, err := Open(ctx, path, Identity{Host: "host-user-1", Binding: "standard:instance-2"}, true); err == nil {
        t.Fatal("cloned cloud instance accepted without autoRebind")
    }
    alias, err := Open(ctx, path, Identity{Host: "host-user-1"}, false)
    if err != nil {
        t.Fatal(err)
    }
    defer alias.Close()
    if alias.TargetID != s.TargetID {
        t.Fatal("static alias split machine identity")
    }
    // Configure GPU slots and verify distinct CUDA_VISIBLE_DEVICES slices.
    gpus := []string{"0", "1", "2", "3", "4", "5"}
    if _, err := s.ConfigureOptions(ctx, 2, gpus, 2, nil); err != nil {
        t.Fatal(err)
    }
    enqueue(t, s, "r_gpu1", "project_1")
    enqueue(t, s, "r_gpu2", "project_1")
    selected, err := s.Reserve(ctx)
    if err != nil || len(selected) != 2 {
        t.Fatalf("selected=%v err=%v", selected, err)
    }
    if !slices.Equal(selected[0].Request.GPUIDs, []string{"0", "1"}) || !slices.Equal(selected[1].Request.GPUIDs, []string{"2", "3"}) {
        t.Fatalf("gpu allocation mismatch: %+v %+v", selected[0].Request.GPUIDs, selected[1].Request.GPUIDs)
    }
    // Changing GPUs or gpus-per-slot while active jobs are reserved must be rejected.
    if _, err := s.ConfigureOptions(ctx, 2, []string{"0", "1"}, 2, nil); err == nil || err.Error() != "QUEUE_CAPACITY_BUSY" {
        t.Fatalf("allowed GPU change while reserved: %v", err)
    }
    if _, err := s.ConfigureOptions(ctx, 2, gpus, 1, nil); err == nil || err.Error() != "QUEUE_CAPACITY_BUSY" {
        t.Fatalf("allowed gpusPerSlot change while reserved: %v", err)
    }
    // Unused GPUs make this increase possible without changing active slices.
    if _, err := s.ConfigureOptions(ctx, 3, gpus, 2, nil); err != nil {
        t.Fatalf("rejected compatible slot increase while reserved: %v", err)
    }
    // Read-only OpenAutoRebind must refuse host identity mismatch.
    if _, err := OpenAutoRebind(ctx, path, Identity{Host: "cloned-host", Binding: "standard:instance-2"}, false); err == nil || err.Error() != "QUEUE_IDENTITY_MISMATCH" {
        t.Fatalf("read-only OpenAutoRebind bypassed identity check: %v", err)
    }
    // Writable OpenAutoRebind must refuse rebinding while active jobs exist (requires explicit reset).
    if _, err := OpenAutoRebind(ctx, path, Identity{Host: "cloned-host", Binding: "standard:instance-2"}, true); err == nil || err.Error() != "QUEUE_IDENTITY_MISMATCH" {
        t.Fatalf("OpenAutoRebind rebound with active jobs: %v", err)
    }
    // Explicit OpenForReset + Reset clears stale reservations and adopts the new host identity.
    resetStore, err := OpenForReset(ctx, path, Identity{Host: "cloned-host", Binding: "standard:instance-2"})
    if err != nil {
        t.Fatal(err)
    }
    defer resetStore.Close()
    st, err := resetStore.Reset(ctx, Identity{Host: "cloned-host", Binding: "standard:instance-2"})
    if err != nil || st.Reserved != 0 {
        t.Fatalf("expected stale reservations cleared on reset: %+v err=%v", st, err)
    }
    // Once idle (reserved == 0), OpenAutoRebind cleanly adopts a new cloned host identity.
    rebound, err := OpenAutoRebind(ctx, path, Identity{Host: "cloned-host-2", Binding: "standard:instance-3"}, true)
    if err != nil {
        t.Fatal(err)
    }
    defer rebound.Close()
    verified, err := Open(ctx, path, Identity{Host: "cloned-host-2", Binding: "standard:instance-3"}, false)
    if err != nil {
        t.Fatalf("idle auto-rebind did not persist new identity: %v", err)
    }
    defer verified.Close()
}

func TestAutoRebindIfEmptyRejectsAllUnfinishedDonorWork(t *testing.T) {
    for _, state := range []string{"queued", "dispatching", "submitted", "unconfirmed"} {
        t.Run(state, func(t *testing.T) {
            ctx := t.Context()
            s := newStore(t)
            r := enqueue(t, s, "r_donor", "project").Request
            if state == "dispatching" || state == "submitted" || state == "unconfirmed" {
                if _, err := s.Reserve(ctx); err != nil {
                    t.Fatal(err)
                }
            }
            if state == "submitted" || state == "unconfirmed" {
                if _, err := s.MarkAttempted(ctx, r.RunID); err != nil {
                    t.Fatal(err)
                }
                var err error
                if state == "submitted" {
                    _, err = s.Confirm(ctx, r.RunID, false)
                } else {
                    _, err = s.Unconfirmed(ctx, r.RunID, "QUEUE_DISPATCH_UNCONFIRMED")
                }
                if err != nil {
                    t.Fatal(err)
                }
            }
            clone := Identity{Host: "clone-host", Binding: "standard:clone"}
            for _, rebind := range []struct {
                name string
                open func() (*Store, error)
            }{
                {"enable", func() (*Store, error) { return OpenAutoRebind(ctx, s.Path, clone, true) }},
            } {
                rebound, err := rebind.open()
                if rebound != nil {
                    rebound.Close()
                }
                if err == nil || err.Error() != "QUEUE_IDENTITY_MISMATCH" {
                    t.Fatalf("%s adopted %s work on clone: %v", rebind.name, state, err)
                }
            }
            donor, err := Open(ctx, s.Path, Identity{Host: "host-user-1", Binding: "standard:instance-1"}, false)
            if err != nil {
                t.Fatalf("refused rebind still changed owner: %v", err)
            }
            defer donor.Close()
            retained, err := donor.Run(ctx, r.RunID)
            if err != nil || retained.Request.State != state {
                t.Fatalf("donor work changed: %+v %v", retained.Request, err)
            }
            reset, err := OpenForReset(ctx, s.Path, clone)
            if err != nil {
                t.Fatal(err)
            }
            defer reset.Close()
            status, err := reset.Reset(ctx, clone)
            if err != nil || status.Reserved != 0 || status.Queued != 0 {
                t.Fatalf("reset did not clear donor work: %+v %v", status, err)
            }
            want := "completed"
            if state == "queued" {
                want = "canceled"
            }
            closed, err := reset.Run(ctx, r.RunID)
            if err != nil || closed.Request.State != want || closed.Request.ReasonCode != "HOST_REBOUND" ||
                closed.Request.SlotIndex != nil || len(closed.Request.GPUIDs) != 0 || !closed.Request.UpdatedAt.After(retained.Request.UpdatedAt) {
                t.Fatalf("reset left donor work unsettled: %+v %v", closed.Request, err)
            }
            if busy, err := reset.HasUnfinished(ctx); err != nil || busy {
                t.Fatalf("reset left unfinished work: %v %v", busy, err)
            }
        })
    }
}

func TestReserveAssignsDisjointGPUs(t *testing.T) {
    for _, tc := range []struct {
        name    string
        gpus    []string
        perSlot int
        want    [][]string
    }{
        {name: "one_gpu_each", gpus: []string{"2", "7"}, perSlot: 1, want: [][]string{{"2"}, {"7"}}},
        {name: "disjoint_multi_gpu", gpus: []string{"2", "7", "9", "12"}, perSlot: 2, want: [][]string{{"2", "7"}, {"9", "12"}}},
        {name: "cpu_slots", perSlot: 1, want: [][]string{nil, nil}},
    } {
        t.Run(tc.name, func(t *testing.T) {
            ctx := t.Context()
            s := newStore(t)
            if _, err := s.ConfigureOptions(ctx, len(tc.want), tc.gpus, tc.perSlot, nil); err != nil {
                t.Fatal(err)
            }
            for i := range tc.want {
                enqueue(t, s, fmt.Sprintf("r_gpu_%d", i), "project")
            }
            reserved, err := s.Reserve(ctx)
            if err != nil || len(reserved) != len(tc.want) {
                t.Fatalf("reserve: %v %v", reserved, err)
            }
            for slot, e := range reserved {
                if e.Request.SlotIndex == nil || *e.Request.SlotIndex != slot || !slices.Equal(e.Request.GPUIDs, tc.want[slot]) {
                    t.Fatalf("slot %d got %v, want %v", slot, e.Request.GPUIDs, tc.want[slot])
                }
            }
        })
    }
}

func TestConfigureOptionsRejectsOversubscribedMultiGPUSlots(t *testing.T) {
    ctx := t.Context()
    s := newStore(t)
    if _, err := s.ConfigureOptions(ctx, 2, []string{"0", "1", "2", "3"}, 2, nil); err != nil {
        t.Fatal(err)
    }
    for _, tc := range []struct {
        slots int
        pool  []string
        width int
    }{
        {2, []string{"0", "0"}, 1},
        {2, []string{"0"}, 1},
        {3, nil, 0},                     // growing slots alone would oversubscribe
        {2, nil, 3},                     // using the prior GPU pool
        {2, []string{"0", "1", "2"}, 0}, // using the prior width
        {1, []string{"0", "1"}, 3},      // one slot must also fit
    } {
        if _, err := s.ConfigureOptions(ctx, tc.slots, tc.pool, tc.width, nil); err == nil || err.Error() != "QUEUE_INVALID_SLOTS" {
            t.Fatalf("accepted %d slots, pool %v and width %d: %v", tc.slots, tc.pool, tc.width, err)
        }
    }
    status, err := s.Status(ctx)
    if err != nil || status.Slots != 2 || status.GPUsPerSlot != 2 || !slices.Equal(status.GPUs, []string{"0", "1", "2", "3"}) {
        t.Fatalf("invalid configuration changed live capacity: %+v %v", status, err)
    }
}

func TestTerminalConfirmAfterSupervisorCompletionIsIdempotent(t *testing.T) {
    ctx := t.Context()
    s := newStore(t)
    r := enqueue(t, s, "r_fast", "project").Request
    if _, err := s.Reserve(ctx); err != nil {
        t.Fatal(err)
    }
    if _, err := s.MarkAttempted(ctx, r.RunID); err != nil {
        t.Fatal(err)
    }
    if err := s.CompleteByRunID(ctx, r.RunID, "SUPERVISOR_LOST"); err != nil {
        t.Fatal(err)
    }
    before, err := s.Run(ctx, r.RunID)
    if err != nil {
        t.Fatal(err)
    }
    after, err := s.Confirm(ctx, r.RunID, true)
    if err != nil || after.Request.State != "completed" || after.Request.ReasonCode != before.Request.ReasonCode ||
        !after.Request.UpdatedAt.Equal(before.Request.UpdatedAt) || after.Request.SlotIndex != nil {
        t.Fatalf("Coordinator confirmation rewrote Supervisor completion: %+v %v", after.Request, err)
    }
}

func TestQueueDropsPrivateInputAfterHandoffOrTermination(t *testing.T) {
    for _, transition := range []string{"submitted", "confirm", "fail", "complete", "clean_unstarted", "cancel", "rebind"} {
        t.Run(transition, func(t *testing.T) {
            s := newStore(t)
            ctx := t.Context()
            q := queue.Request{FormatVersion: queue.Version, ProjectID: "project", RunID: "r_scrub", TargetID: s.TargetID, CreatedAt: time.Now().UTC()}
            spec := wire.Request{Version: "test", Root: "/project", Args: []string{"train"}, WebhookURL: "https://example.invalid", WebhookBearer: "private-token"}
            if _, err := s.Enqueue(ctx, q, spec); err != nil {
                t.Fatal(err)
            }
            terminal := "completed"
            if transition == "cancel" || transition == "clean_unstarted" {
                terminal = "canceled"
            } else {
                if _, err := s.Reserve(ctx); err != nil {
                    t.Fatal(err)
                }
                e, err := s.MarkAttempted(ctx, q.RunID)
                if err != nil || e.Execution.WebhookBearer != spec.WebhookBearer {
                    t.Fatalf("bearer was lost before dispatch: %v", err)
                }
            }
            var err error
            switch transition {
            case "submitted":
                terminal = "submitted"
                _, err = s.Confirm(ctx, q.RunID, false)
            case "confirm":
                _, err = s.Confirm(ctx, q.RunID, true)
            case "fail":
                _, err = s.Fail(ctx, q.RunID, "RUN_NOT_FOUND")
            case "complete", "clean_unstarted":
                err = s.CompleteByRunID(ctx, q.RunID, "RUN_CLEANED")
            case "cancel":
                _, err = s.Cancel(ctx, q, spec)
            case "rebind":
                _, err = s.Reset(ctx, Identity{Host: "clone"})
            }
            if err != nil {
                t.Fatal(err)
            }
            saved, err := s.Run(ctx, q.RunID)
            if err != nil || saved.Request.State != terminal || saved.Execution.WebhookBearer != "" ||
                saved.Execution.WebhookURL != "" || len(saved.Execution.Args) != 0 || saved.Execution.Root != spec.Root || saved.Execution.Version != spec.Version {
                t.Fatalf("expected only the binding after handoff: %+v %v", saved, err)
            }
            var removed bool
            if err := s.database.QueryRowContext(ctx, "SELECT execution IS NULL FROM queue_requests WHERE run_id=?", q.RunID).Scan(&removed); err != nil || !removed {
                t.Fatalf("launch payload remains in SQLite: %v", err)
            }
        })
    }
}

func TestCorruptGPUsJSONAndPermanentFailReleaseSlot(t *testing.T) {
    ctx := context.Background()
    s := newStore(t)
    enqueue(t, s, "r_fail", "project_1")
    if _, err := s.Reserve(ctx); err != nil {
        t.Fatal(err)
    }
    if _, err := s.MarkAttempted(ctx, "r_fail"); err != nil {
        t.Fatal(err)
    }
    failed, err := s.Fail(ctx, "r_fail", "RUN_CLEANED")
    if err != nil || failed.Request.State != "completed" || failed.Request.ReasonCode != "RUN_CLEANED" || failed.Request.SlotIndex != nil {
        t.Fatalf("Fail did not release slot: %+v err=%v", failed, err)
    }
    st, err := s.Status(ctx)
    if err != nil || st.Reserved != 0 {
        t.Fatalf("slot remained reserved after Fail: %+v err=%v", st, err)
    }

    // Corrupt gpus JSON must return QUEUE_BAD_SCHEMA instead of silently clearing GPUs.
    if _, err := s.database.Exec("UPDATE queue_owner SET gpus='not-json' WHERE singleton=1"); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Status(ctx); err == nil || err.Error() != "QUEUE_BAD_SCHEMA" {
        t.Fatalf("Status accepted corrupt gpus JSON: %v", err)
    }
    if _, err := s.ConfigureOptions(ctx, 1, nil, 0, nil); err == nil || err.Error() != "QUEUE_BAD_SCHEMA" {
        t.Fatalf("ConfigureOptions accepted corrupt gpus JSON: %v", err)
    }
    if _, err := s.Reserve(ctx); err == nil || err.Error() != "QUEUE_BAD_SCHEMA" {
        t.Fatalf("Reserve accepted corrupt gpus JSON: %v", err)
    }
}

func TestCancelAndReservationHaveOneWinner(t *testing.T) {
    ctx := context.Background()
    s := newStore(t)
    race := enqueue(t, s, "r_race", "project_1")
    other, err := Open(ctx, s.Path, Identity{Host: "host-user-1"}, true)
    if err != nil {
        t.Fatal(err)
    }
    defer other.Close()
    start := make(chan struct{})
    var wg sync.WaitGroup
    wg.Add(2)
    go func() { defer wg.Done(); <-start; s.Cancel(ctx, race.Request, race.Execution) }()
    go func() { defer wg.Done(); <-start; other.Reserve(ctx) }()
    close(start)
    wg.Wait()
    e, err := s.Run(ctx, "r_race")
    if err != nil {
        t.Fatal(err)
    }
    if e.Request.State != "canceled" && e.Request.State != "dispatching" {
        t.Fatalf("invalid race state: %s", e.Request.State)
    }
    if e.Request.State == "canceled" {
        if _, err := s.MarkAttempted(ctx, "r_race"); err == nil {
            t.Fatal("canceled race winner launched")
        }
    }
}

func TestQueueDatabasePrivateAndUnknownSchemaUnchanged(t *testing.T) {
    s := newStore(t)
    path := s.Path
    s.Close()
    testutil.Private(t, path, false)
    database, err := sql.Open("sqlite", path)
    if err != nil {
        t.Fatal(err)
    }
    if _, err = database.Exec("PRAGMA user_version=99"); err != nil {
        t.Fatal(err)
    }
    database.Close()
    if _, err = Open(context.Background(), path, Identity{Host: "host-user-1"}, true); err == nil {
        t.Fatal("unknown schema mutated")
    }
    database, _ = sql.Open("sqlite", path)
    defer database.Close()
    var version int
    database.QueryRow("PRAGMA user_version").Scan(&version)
    if version != 99 {
        t.Fatal("unknown schema overwritten")
    }
}

func TestRemoteWaitReleasesLedgerAndHonorsCancellation(t *testing.T) {
    s := newStore(t)
    ctx := t.Context()
    waiting := enqueue(t, s, "r_wait", "project")
    canceled, cancel := context.WithCancel(ctx)
    cancel()
    if err := s.WaitForDispatch(canceled, "r_wait", time.Minute); !errors.Is(err, context.Canceled) {
        t.Fatal(err)
    }
    done := make(chan error, 1)
    go func() { done <- s.WaitForDispatch(ctx, "r_wait", time.Minute) }()
    select {
    case err := <-done:
        t.Fatalf("returned while still queued: %v", err)
    case <-time.After(20 * time.Millisecond):
    }
    if _, err := s.Cancel(ctx, waiting.Request, waiting.Execution); err != nil {
        t.Fatal(err)
    }
    select {
    case err := <-done:
        if err != nil {
            t.Fatal(err)
        }
    case <-time.After(3 * time.Second):
        t.Fatal("cancel did not end remote wait")
    }
}

func TestQueueListOnlyCurrentWork(t *testing.T) {
    ctx := context.Background()
    s := newStore(t)
    for i := 0; i < 25; i++ {
        id := fmt.Sprintf("r_history_%02d", i)
        e := enqueue(t, s, id, "project")
        if _, err := s.Cancel(ctx, e.Request, e.Execution); err != nil {
            t.Fatal(err)
        }
    }
    enqueue(t, s, "r_active", "project")
    if _, err := s.Reserve(ctx); err != nil {
        t.Fatal(err)
    }
    for _, id := range []string{"r_second", "r_first"} {
        enqueue(t, s, id, "project")
    }
    entries, more, err := s.List(ctx, 3)
    if err != nil || more {
        t.Fatalf("coverage: more=%v error=%v", more, err)
    }
    ids := []string{}
    for _, e := range entries {
        ids = append(ids, e.Request.RunID)
        if e.Request.State != "queued" && e.Request.Position != nil {
            t.Fatalf("non-queued state received a rank: %+v", e.Request)
        }
    }
    if !slices.Equal(ids, []string{"r_active", "r_second", "r_first"}) {
        t.Fatalf("current work buried or FIFO order lost: %v", ids)
    }
    checkRank := func(e Entry, want int, err error) {
        t.Helper()
        if err != nil || e.Request.Position == nil || *e.Request.Position != want {
            t.Fatalf("rank for %s: %+v %v, want position %d", e.Request.RunID, e.Request, err, want)
        }
    }
    checkRank(entries[1], 1, nil)
    checkRank(entries[2], 2, nil)
    selected, err := s.Run(ctx, "r_first")
    checkRank(selected, 2, err)
    selected, err = s.Run(ctx, "r_first")
    checkRank(selected, 2, err)
    entries, more, err = s.List(ctx, 2)
    if err != nil || !more || len(entries) != 2 {
        t.Fatalf("exact coverage: count=%d more=%v error=%v", len(entries), more, err)
    }
    if _, _, err = s.List(ctx, 0); err == nil {
        t.Fatal("unbounded list accepted")
    }
    if _, err := s.Cancel(ctx, entries[1].Request, entries[1].Execution); err != nil {
        t.Fatal(err)
    }
    selected, err = s.Run(ctx, "r_first")
    checkRank(selected, 1, err)
}

func TestCancelBeforeEnqueueRetainsNoStartIdentity(t *testing.T) {
    s := newStore(t)
    ctx := context.Background()
    r := queue.Request{FormatVersion: 1, RunID: "r_never_prepared", ProjectID: "project", TargetID: s.TargetID, CreatedAt: time.Now().UTC()}
    e := wire.Request{Version: "test", Root: "/private/project"}
    canceled, err := s.Cancel(ctx, r, e)
    if err != nil || canceled.Request.State != "canceled" {
        t.Fatal(canceled, err)
    }
    again, err := s.Cancel(ctx, r, e)
    if err != nil || again.Request.RunID != r.RunID {
        t.Fatal(again, err)
    }
    if _, err = s.Enqueue(ctx, r, e); err == nil {
        t.Fatal("canceled input admitted")
    }
}
