package queuestate

import (
    "context"
    "database/sql"
    "fmt"
    "github.com/elebirds/loaf/internal/testutil"
    "path/filepath"
    "slices"
    "sync"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/queue"
)

func newStore(t *testing.T) *Store {
    t.Helper()
    ctx := context.Background()
    s, err := Open(ctx, filepath.Join(t.TempDir(), "queue", "state.sqlite3"), Identity{Host: "host-user-1", Binding: "standard:instance-1"}, true)
    if err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { s.Close() })
    return s
}

func prepare(t *testing.T, s *Store, id, project string) Entry {
    t.Helper()
    now := time.Now().UTC()
    e, err := s.Prepare(context.Background(), queue.Request{FormatVersion: 1, ID: id, ProjectID: project, RunID: "r_" + id, TargetID: s.TargetID, CreatedAt: now}, queue.Execution{Version: "test", Root: "/remote/" + project, Args: []string{"python3", "train.py"}, Env: map[string]string{"SECRET": "private"}, Outputs: []string{"outputs"}})
    if err != nil {
        t.Fatal(err)
    }
    return e
}

func TestAdmissionFIFOSharedCapacityAndDurableEvents(t *testing.T) {
    ctx := context.Background()
    s := newStore(t)
    prepare(t, s, "q_1", "project_1")
    prepare(t, s, "q_2", "project_2")
    if _, err := s.Admit(ctx, "q_2"); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Admit(ctx, "q_1"); err != nil {
        t.Fatal(err)
    }
    selected, err := s.Reserve(ctx, queue.FIFO{})
    if err != nil || len(selected) != 1 || selected[0].Request.ID != "q_2" {
        t.Fatalf("selected=%v error=%v", selected, err)
    }
    if again, err := s.Reserve(ctx, queue.FIFO{}); err != nil || len(again) != 0 {
        t.Fatalf("oversubscribed: %v %v", again, err)
    }
    if _, err := s.MarkAttempted(ctx, "q_2"); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Unconfirmed(ctx, "q_2", "QUEUE_DISPATCH_UNCONFIRMED"); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Unconfirmed(ctx, "q_2", "QUEUE_DISPATCH_UNCONFIRMED"); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Confirm(ctx, "q_2", true); err != nil {
        t.Fatal(err)
    }
    selected, err = s.Reserve(ctx, queue.FIFO{})
    if err != nil || len(selected) != 1 || selected[0].Request.ID != "q_1" {
        t.Fatalf("did not advance FIFO: %v %v", selected, err)
    }
}

func TestCanceledRequestRetainsNoStartAndPrivateFrozenInput(t *testing.T) {
    ctx := context.Background()
    s := newStore(t)
    prepared := prepare(t, s, "q_cancel", "project_1")
    if _, err := s.Cancel(ctx, "q_cancel"); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Admit(ctx, "q_cancel"); err == nil {
        t.Fatal("canceled request readmitted")
    }
    if _, err := s.MarkAttempted(ctx, "q_cancel"); err == nil {
        t.Fatal("canceled request attempted")
    }
    existing, err := s.Prepare(ctx, prepared.Request, prepared.Execution)
    if err != nil || existing.Request.State != "canceled" {
        t.Fatalf("identity was replaced: %v %v", existing.Request, err)
    }
    changed := prepared.Execution
    changed.Args = []string{"different"}
    if _, err = s.Prepare(ctx, prepared.Request, changed); err == nil {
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
    if _, err := s.ConfigureOptions(ctx, 2, []string{"0", "1", "2", "3"}, 2, nil); err != nil {
        t.Fatal(err)
    }
    prepare(t, s, "q_gpu1", "project_1")
    prepare(t, s, "q_gpu2", "project_1")
    _, _ = s.Admit(ctx, "q_gpu1")
    _, _ = s.Admit(ctx, "q_gpu2")
    selected, err := s.Reserve(ctx, queue.FIFO{})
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
    if _, err := s.ConfigureOptions(ctx, 2, []string{"0", "1", "2", "3"}, 1, nil); err == nil || err.Error() != "QUEUE_CAPACITY_BUSY" {
        t.Fatalf("allowed gpusPerSlot change while reserved: %v", err)
    }
    // Same GPU config while increasing slots is still allowed.
    if _, err := s.ConfigureOptions(ctx, 3, []string{"0", "1", "2", "3"}, 2, nil); err != nil {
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
    if _, err := Open(ctx, path, Identity{Host: "cloned-host-2", Binding: "standard:instance-3"}, false); err != nil {
        t.Fatalf("idle auto-rebind did not persist new identity: %v", err)
    }
}

func TestCorruptGPUsJSONAndPermanentFailReleaseSlot(t *testing.T) {
    ctx := context.Background()
    s := newStore(t)
    prepare(t, s, "q_fail", "project_1")
    if _, err := s.Admit(ctx, "q_fail"); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Reserve(ctx, queue.FIFO{}); err != nil {
        t.Fatal(err)
    }
    if _, err := s.MarkAttempted(ctx, "q_fail"); err != nil {
        t.Fatal(err)
    }
    failed, err := s.Fail(ctx, "q_fail", "RUN_CLEANED")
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
    if _, err := s.Reserve(ctx, queue.FIFO{}); err == nil || err.Error() != "QUEUE_BAD_SCHEMA" {
        t.Fatalf("Reserve accepted corrupt gpus JSON: %v", err)
    }
}

func TestCancelAndReservationHaveOneWinner(t *testing.T) {
    ctx := context.Background()
    s := newStore(t)
    prepare(t, s, "q_race", "project_1")
    s.Admit(ctx, "q_race")
    other, err := Open(ctx, s.Path, Identity{Host: "host-user-1"}, true)
    if err != nil {
        t.Fatal(err)
    }
    defer other.Close()
    start := make(chan struct{})
    var wg sync.WaitGroup
    wg.Add(2)
    go func() { defer wg.Done(); <-start; s.Cancel(ctx, "q_race") }()
    go func() { defer wg.Done(); <-start; other.Reserve(ctx, queue.FIFO{}) }()
    close(start)
    wg.Wait()
    e, err := s.Entry(ctx, "q_race")
    if err != nil {
        t.Fatal(err)
    }
    if e.Request.State != "canceled" && e.Request.State != "dispatching" {
        t.Fatalf("invalid race state: %s", e.Request.State)
    }
    if e.Request.State == "canceled" {
        if _, err := s.MarkAttempted(ctx, "q_race"); err == nil {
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

func TestQueueListKeepsCurrentWorkAheadOfBoundedHistory(t *testing.T) {
    ctx := context.Background()
    s := newStore(t)
    for i := 0; i < 25; i++ {
        id := fmt.Sprintf("q_history_%02d", i)
        prepare(t, s, id, "project")
        if _, err := s.Admit(ctx, id); err != nil {
            t.Fatal(err)
        }
        if _, err := s.Cancel(ctx, id); err != nil {
            t.Fatal(err)
        }
    }
    prepare(t, s, "q_active", "project")
    if _, err := s.Admit(ctx, "q_active"); err != nil {
        t.Fatal(err)
    }
    if _, err := s.Reserve(ctx, queue.FIFO{}); err != nil {
        t.Fatal(err)
    }
    for _, id := range []string{"q_second", "q_first"} {
        prepare(t, s, id, "project")
        if _, err := s.Admit(ctx, id); err != nil {
            t.Fatal(err)
        }
    }
    prepare(t, s, "q_preparing", "project")
    entries, more, err := s.List(ctx, 4)
    if err != nil || !more {
        t.Fatalf("coverage: more=%v error=%v", more, err)
    }
    ids := []string{}
    for _, e := range entries {
        ids = append(ids, e.Request.ID)
    }
    if !slices.Equal(ids, []string{"q_active", "q_second", "q_first", "q_preparing"}) {
        t.Fatalf("current work buried or FIFO order lost: %v", ids)
    }
    entries, more, err = s.List(ctx, 29)
    if err != nil || more || len(entries) != 29 {
        t.Fatalf("exact coverage: count=%d more=%v error=%v", len(entries), more, err)
    }
    if _, _, err = s.List(ctx, 0); err == nil {
        t.Fatal("unbounded list accepted")
    }
}

func TestCancelBeforePrepareRetainsNoStartIdentity(t *testing.T) {
    s := newStore(t)
    ctx := context.Background()
    r := queue.Request{FormatVersion: 1, ID: "q_never_prepared", RunID: "r_never_prepared", ProjectID: "project", TargetID: s.TargetID, CreatedAt: time.Now().UTC()}
    e := queue.Execution{Version: "test", Root: "/private/project"}
    canceled, err := s.CancelUnprepared(ctx, r, e)
    if err != nil || canceled.Request.State != "canceled" {
        t.Fatal(canceled, err)
    }
    again, err := s.CancelUnprepared(ctx, r, e)
    if err != nil || again.Request.ID != r.ID {
        t.Fatal(again, err)
    }
    delayed, err := s.Prepare(ctx, r, e)
    if err != nil || delayed.Request.State != "canceled" {
        t.Fatal("delayed prepare lost cancellation", delayed, err)
    }
    if _, err = s.Admit(ctx, r.ID); err == nil {
        t.Fatal("canceled input admitted")
    }
}
