package local

import (
    "context"
    "slices"
    "testing"
    "time"
)

func TestEqualAttemptTimesHaveStableOrder(t *testing.T) {
    store := testStore(t)
    stamp := time.Date(2026, 10, 23, 1, 0, 0, 0, time.UTC)
    for n := 11; n >= 0; n-- {
        ref := reference(n)
        ref.Submission = "submitted"
        ref.AttemptedAt = &stamp
        if err := store.SaveRun(context.Background(), ref); err != nil {
            t.Fatal(err)
        }
    }
    for range 32 {
        refs, err := store.Runs(reference(0).ProjectID)
        if err != nil || len(refs) != 12 {
            t.Fatal(refs, err)
        }
        for n, ref := range refs {
            if ref.ID != reference(n).ID {
                t.Fatal("unstable tie order", refs)
            }
        }
    }
}

func TestRunTagsAndKeyAreImmutable(t *testing.T) {
    store := testStore(t)
    ref := reference(1)
    ref.JobKey, ref.Tags = "experiment", []string{"sweep"}
    if err := store.SaveRun(t.Context(), ref); err != nil {
        t.Fatal(err)
    }
    ref.JobKey = "new"
    if err := store.SaveRun(t.Context(), ref); err == nil {
        t.Fatal("changed frozen job key")
    }
    ref.JobKey, ref.Tags = "experiment", nil
    if err := store.SaveRun(t.Context(), ref); err == nil {
        t.Fatal("changed frozen tags")
    }
    saved, err := store.FindJob(t.Context(), ref.ProjectID, "experiment")
    if err != nil || saved.ID != ref.ID || !slices.Equal(saved.Tags, []string{"sweep"}) {
        t.Fatal(saved, err)
    }
}
