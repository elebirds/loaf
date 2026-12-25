package client

import (
    "context"
    "github.com/elebirds/loaf/internal/state/local"
    "os"
    "slices"
    "testing"
)

func TestUXHQueuePreviewStaysOffline(t *testing.T) {
    q, remote, _, _, _ := queueClientFixture(t)
    q.Remote, q.Projects.Runs = nil, nil
    q.Projects.State = local.New(t.TempDir())
    args := []string{"printf", "space here", "$(literal)", ""}
    yes := true
    input := RunInput{Target: new("lab"), Queue: &yes, DryRun: true, Args: args, Name: "trial", Tags: []string{"seed 1", "baseline", "seed 1"}}
    result, err := q.Projects.Run(context.Background(), input, RunFeedback{})
    if err != nil || result.Preview == nil || result.Run != nil || len(*remote.order) != 0 {
        t.Fatal(result, err)
    }
    if !slices.Equal(result.Preview.Args, args) || !slices.Equal(result.Preview.Metadata.Tags, []string{"baseline", "seed 1"}) {
        t.Fatal(result.Preview)
    }
    if _, err := os.Stat(q.Projects.State.Path); !os.IsNotExist(err) {
        t.Fatal("preview wrote state", err)
    }
}

func TestUXHQueueStaticAliasesShareOneLedger(t *testing.T) {
    q, remote, _, _, _ := queueClientFixture(t)
    ctx := context.Background()
    q.Projects.Settings.Targets["same-machine"] = q.Projects.Settings.Targets["lab"]
    submitted, err := submitQueuedForTest(ctx, q, RunInput{})
    if err != nil {
        t.Fatal(err)
    }
    a, err := q.List(ctx, QueueListInput{Target: new("lab"), Limit: 1})
    if err != nil {
        t.Fatal(err)
    }
    b, err := q.List(ctx, QueueListInput{Target: new("same-machine"), Limit: 1})
    if err != nil || a.Status.TargetID != b.Status.TargetID || a.Requests[0].ID != submitted.Run.Queue.ID || b.Requests[0].ID != submitted.Run.Queue.ID {
        t.Fatal(a, b, err)
    }
    if remote.targets[len(remote.targets)-1] != remote.targets[len(remote.targets)-2] {
        t.Fatal("aliases queried different machine bindings")
    }
}
