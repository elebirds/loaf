package main

import (
    "context"
    "sync/atomic"
    "testing"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    execution "github.com/elebirds/loaf/internal/run"
)

type fakeArchAndVerify struct {
    archCalls   atomic.Int32
    verifyCalls atomic.Int32
}

func (f *fakeArchAndVerify) RunnerArch(_ context.Context, _ config.Target, _ bool) (string, error) {
    f.archCalls.Add(1)
    return "x86_64", nil
}

func (f *fakeArchAndVerify) VerifyRunner(_ context.Context, target config.Target, arch string, _ bool) (execution.RunnerInfo, error) {
    f.verifyCalls.Add(1)
    return execution.RunnerInfo{Path: "/remote/loaf-runner-" + target.Destination + "-" + arch}, nil
}

func TestCachedRunnerPrepareVerifiesOncePerTargetAndArch(t *testing.T) {
    fake := &fakeArchAndVerify{}
    prepare := cachedRunnerPrepareWith(fake.RunnerArch, fake.VerifyRunner)

    ctx := context.Background()
    t1 := config.Target{Destination: "root@host-a", Args: []string{"-p", "2222"}}
    t2 := config.Target{Destination: "root@host-b"}
    c1 := config.Target{Cloud: &cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Account: "main", Product: "standard", ID: "inst-1"}}}
    c2 := config.Target{Cloud: &cloud.Binding{Ref: cloud.Ref{Provider: "autodl", Account: "main", Product: "standard", ID: "inst-2"}}}

    // Explicit arch first, then empty arch -> both hit cache without calling RunnerArch or re-verifying.
    p1, err := prepare(ctx, t1, "x86_64", true)
    if err != nil || p1 != "/remote/loaf-runner-root@host-a-x86_64" {
        t.Fatalf("first prepare: %q %v", p1, err)
    }
    p2, err := prepare(ctx, t1, "", true)
    if err != nil || p2 != p1 {
        t.Fatalf("second prepare: %q %v", p2, err)
    }
    p3, err := prepare(ctx, t1, "x86_64", false)
    if err != nil || p3 != p1 {
        t.Fatalf("third prepare: %q %v", p3, err)
    }
    if fake.archCalls.Load() != 0 || fake.verifyCalls.Load() != 1 {
        t.Fatalf("expected 0 arch calls and 1 verify call for t1, got arch=%d verify=%d", fake.archCalls.Load(), fake.verifyCalls.Load())
    }

    // Empty arch first -> calls RunnerArch once + Verify once, then cached.
    if _, err := prepare(ctx, t2, "", true); err != nil {
        t.Fatal(err)
    }
    if _, err := prepare(ctx, t2, "", true); err != nil {
        t.Fatal(err)
    }
    if fake.archCalls.Load() != 1 || fake.verifyCalls.Load() != 2 {
        t.Fatalf("expected 1 arch call and 2 verify calls after t2, got arch=%d verify=%d", fake.archCalls.Load(), fake.verifyCalls.Load())
    }

    // Distinct cloud instances must not share cache entries.
    if _, err := prepare(ctx, c1, "x86_64", true); err != nil {
        t.Fatal(err)
    }
    if _, err := prepare(ctx, c2, "x86_64", true); err != nil {
        t.Fatal(err)
    }
    if _, err := prepare(ctx, c1, "", true); err != nil {
        t.Fatal(err)
    }
    if fake.verifyCalls.Load() != 4 {
        t.Fatalf("expected 4 total verify calls across 4 distinct targets, got %d", fake.verifyCalls.Load())
    }
}
