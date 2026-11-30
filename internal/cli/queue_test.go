package cli

import (
    "context"
    "encoding/json"
    "reflect"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/queue"
)

type fakeQueue struct {
    enabled client.QueueEnableInput
    listed  client.QueueListInput
    paused  client.QueuePauseInput
    reset   client.QueueResetInput
    result  queue.Result
    err     error
}

func (q *fakeQueue) Enable(_ context.Context, in client.QueueEnableInput) (queue.Result, error) {
    q.enabled = in
    if q.err != nil {
        return queue.Result{}, q.err
    }
    if q.result.Status != nil {
        return q.result, nil
    }
    var idleMs int64
    if in.IdleShutdown != nil {
        idleMs = in.IdleShutdown.Milliseconds()
    }
    return queue.Result{Status: &queue.Status{
        TargetID:           "lab",
        Slots:              in.Slots,
        GPUs:               in.GPUs,
        GPUsPerSlot:        in.GPUsPerSlot,
        IdleShutdownMillis: idleMs,
    }}, nil
}

func (q *fakeQueue) List(_ context.Context, in client.QueueListInput) (queue.Result, error) {
    q.listed = in
    if q.err != nil {
        return queue.Result{}, q.err
    }
    if q.result.Status != nil || len(q.result.Requests) > 0 {
        return q.result, nil
    }
    return queue.Result{Status: &queue.Status{TargetID: "lab", Slots: 1}}, nil
}

func (q *fakeQueue) SetPaused(_ context.Context, in client.QueuePauseInput) (queue.Result, error) {
    q.paused = in
    if q.err != nil {
        return queue.Result{}, q.err
    }
    return queue.Result{Status: &queue.Status{TargetID: "lab", Slots: 1, Paused: in.Paused}}, nil
}

func (q *fakeQueue) Reset(_ context.Context, in client.QueueResetInput) (queue.Result, error) {
    q.reset = in
    if q.err != nil {
        return queue.Result{}, q.err
    }
    return queue.Result{Status: &queue.Status{TargetID: "lab", Slots: 1}}, nil
}

func TestQueueCommandsWireFlagsAndRender(t *testing.T) {
    o := fixture(t)
    q := &fakeQueue{}
    o.Queue = q

    code, out, stderr := run(t, o, "queue", "enable", "--target", "gpu", "--slots", "2", "--gpus", "0,1,2,3", "--gpus-per-slot", "2", "--idle-shutdown", "15m", "--webhook", "https://example.com/hook", "--json")
    if code != 0 || stderr != "" {
        t.Fatal(code, out, stderr)
    }
    if q.enabled.Target == nil || *q.enabled.Target != "gpu" || q.enabled.Slots != 2 || !reflect.DeepEqual(q.enabled.GPUs, []string{"0", "1", "2", "3"}) || q.enabled.GPUsPerSlot != 2 || q.enabled.IdleShutdown == nil || *q.enabled.IdleShutdown != 15*time.Minute || q.enabled.Webhook == nil || *q.enabled.Webhook != "https://example.com/hook" {
        t.Fatalf("unexpected enable input: %+v", q.enabled)
    }
    code, out, stderr = run(t, o, "queue", "enable", "--target", "gpu", "--slots", "2", "--idle-shutdown", "0s", "--json")
    if code != 0 || stderr != "" || q.enabled.IdleShutdown == nil || *q.enabled.IdleShutdown != 0 {
        t.Fatalf("explicit --idle-shutdown 0s must be preserved: code=%d out=%s err=%s got=%+v", code, out, stderr, q.enabled)
    }
    var env struct {
        OK   bool         `json:"ok"`
        Data queue.Result `json:"data"`
    }
    if err := json.Unmarshal([]byte(out), &env); err != nil || !env.OK || env.Data.Status == nil || env.Data.Status.Slots != 2 {
        t.Fatal(out, err)
    }

    for _, lang := range []string{"en", "zh-Hans"} {
        q.result = queue.Result{
            Status: &queue.Status{TargetID: "gpu", Slots: 2, GPUs: []string{"0", "1"}, GPUsPerSlot: 1, IdleShutdownMillis: (15 * time.Minute).Milliseconds(), Reserved: 1, Queued: 1},
            Requests: []queue.Request{
                {ID: "q_1", RunID: "r_1", State: "submitted", Name: "exp1", GPUIDs: []string{"0"}},
                {ID: "q_2", RunID: "r_2", State: "queued", Name: "exp2"},
            },
        }
        code, out, stderr = run(t, o, "--lang", lang, "queue", "list", "--limit", "50")
        if code != 0 || stderr != "" || !strings.Contains(out, "q_1") || !strings.Contains(out, "GPU=0") || !strings.Contains(out, "15m0s") || q.listed.Limit != 50 {
            t.Fatal(lang, code, out, stderr, q.listed)
        }
    }

    q.result = queue.Result{}
    code, out, stderr = run(t, o, "queue", "pause", "--target", "gpu", "--json")
    if code != 0 || stderr != "" || !q.paused.Paused || q.paused.Target == nil || *q.paused.Target != "gpu" {
        t.Fatal(code, out, stderr, q.paused)
    }
    code, out, stderr = run(t, o, "queue", "resume", "--target", "gpu", "--json")
    if code != 0 || stderr != "" || q.paused.Paused {
        t.Fatal(code, out, stderr, q.paused)
    }
    code, out, stderr = run(t, o, "queue", "reset", "--target", "gpu", "--json")
    if code != 0 || stderr != "" || q.reset.Target == nil || *q.reset.Target != "gpu" {
        t.Fatal(code, out, stderr, q.reset)
    }
}
