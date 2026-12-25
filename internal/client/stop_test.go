package client

import (
    "testing"
)

func TestStopCancelsOnlyTheSelectedQueuedRun(t *testing.T) {
    q, remote, _, _, _ := queueClientFixture(t)
    var ids []string
    for _, tag := range []string{"sweep", "sweep", "sweep"} {
        result, err := q.Projects.Run(t.Context(), RunInput{Tags: []string{tag}}, RunFeedback{})
        if err != nil || result.Run == nil {
            t.Fatal(result, err)
        }
        ids = append(ids, result.Run.ID)
    }
    got, err := q.Projects.Stop(t.Context(), StopInput{ID: ids[1]}, nil)
    if err != nil || got.ID != ids[1] || !got.QueueCanceled() {
        t.Fatalf("explicit stop: %+v %v", got, err)
    }
    for i, want := range []string{"queued", "canceled", "queued"} {
        entry, err := remote.store.Run(t.Context(), ids[i])
        if err != nil || entry.Request.State != want || entry.Request.AttemptedAt != nil {
            t.Fatalf("queue row %d: %+v %v", i, entry.Request, err)
        }
    }
}
