package cli

import (
    "context"
    "encoding/json"
    "reflect"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/fault"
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
    result := q.result
    if q.err != nil || q.result.Status != nil {
        return result, q.err
    }
    var idleMs int64
    if in.IdleShutdown != nil {
        idleMs = in.IdleShutdown.Milliseconds()
    }
    perSlot := 0
    if in.GPUsPerSlot != nil {
        perSlot = *in.GPUsPerSlot
    }
    slots := 1
    if in.Slots != nil {
        slots = *in.Slots
    }
    result.Status = &queue.Status{
        TargetID:           "lab",
        Slots:              slots,
        GPUs:               in.GPUs,
        GPUsPerSlot:        perSlot,
        IdleShutdownMillis: idleMs,
    }
    return result, nil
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

func (q *fakeQueue) Disable(context.Context, *string, client.CallPolicy) (queue.Result, error) {
    return q.result, q.err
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

    code, out, stderr := run(t, o, "queue", "enable", "--target", "gpu", "--slots", "2", "--gpus", "0,1,2,3", "--gpus-per-slot", "2", "--idle-shutdown", "15m", "--json")
    if code != 0 || stderr != "" {
        t.Fatal(code, out, stderr)
    }
    if q.enabled.Target == nil || *q.enabled.Target != "gpu" || q.enabled.Slots == nil || *q.enabled.Slots != 2 || !reflect.DeepEqual(q.enabled.GPUs, []string{"0", "1", "2", "3"}) || q.enabled.GPUsPerSlot == nil || *q.enabled.GPUsPerSlot != 2 || q.enabled.IdleShutdown == nil || *q.enabled.IdleShutdown != 15*time.Minute {
        t.Fatalf("unexpected enable input: %+v", q.enabled)
    }
    code, out, stderr = run(t, o, "queue", "enable", "--target", "gpu", "--slots", "2", "--idle-shutdown", "0s", "--json")
    if code != 0 || stderr != "" || q.enabled.IdleShutdown == nil || *q.enabled.IdleShutdown != 0 || q.enabled.GPUsPerSlot != nil {
        t.Fatalf("explicit 0s and omitted GPU width must stay distinct: code=%d out=%s err=%s got=%+v", code, out, stderr, q.enabled)
    }
    var env struct {
        OK   bool         `json:"ok"`
        Data queue.Result `json:"data"`
    }
    if err := json.Unmarshal([]byte(out), &env); err != nil || !env.OK || env.Data.Status == nil || env.Data.Status.Slots != 2 {
        t.Fatal(out, err)
    }
    code, out, stderr = run(t, o, "queue", "enable", "--target", "gpu", "--gpus-per-slot", "0", "--json")
    if code != 0 || stderr != "" || q.enabled.GPUsPerSlot == nil || *q.enabled.GPUsPerSlot != 0 {
        t.Fatalf("parser hid explicit zero from the queue workflow: %d %s %s %+v", code, out, stderr, q.enabled)
    }

    for _, lang := range []string{"en", "zh-Hans"} {
        q.result = queue.Result{
            Target: "machine-alias",
            Status: &queue.Status{TargetID: "gpu", Slots: 2, GPUs: []string{"0", "1"}, GPUsPerSlot: 1, IdleShutdownMillis: (15 * time.Minute).Milliseconds(), Reserved: 1, Queued: 1},
            Requests: []queue.Request{
                {RunID: "r_1", ProjectName: "Molmo", JobKey: "flight", State: "submitted", GPUIDs: []string{"0"}},
                {RunID: "r_2", ProjectID: "my_project", Priority: 10, State: "queued", Position: new(1)},
            },
        }
        code, out, stderr = run(t, o, "--lang", lang, "queue", "list", "--limit", "50")
        position := map[string]string{"en": "pos=#1", "zh-Hans": "第 1 位"}[lang]
        if code != 0 || stderr != "" || !strings.Contains(out, "machine-alias") || !strings.Contains(out, "r_1  Molmo  flight") || !strings.Contains(out, "=10") || !strings.Contains(out, "my_project") || !strings.Contains(out, "queue resume") || !strings.Contains(out, "GPU=0") || !strings.Contains(out, "15m0s") || !strings.Contains(out, position) || q.listed.Limit != 50 {
            t.Fatal(lang, code, out, stderr, q.listed)
        }
    }
    code, out, stderr = run(t, o, "queue", "list", "--json")
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &env) != nil || len(env.Data.Requests) != 2 ||
        env.Data.Requests[0].Position != nil ||
        env.Data.Requests[1].Position == nil || *env.Data.Requests[1].Position != 1 {
        t.Fatal(code, out, stderr)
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

func TestQueueEnableLeavesOmittedCapacityToRemote(t *testing.T) {
    o := fixture(t)
    q := &fakeQueue{}
    o.Queue = q
    code, out, stderr := run(t, o, "queue", "enable", "--json")
    if code != 0 || stderr != "" || q.enabled.Slots != nil || strings.Contains(out, "set_queue_default") || strings.Contains(out, "run_mode") {
        t.Fatal(code, out, stderr)
    }
}

func TestDisabledQueueExplainsExplicitEnablement(t *testing.T) {
    for _, language := range []string{"en", "zh-Hans"} {
        o := fixture(t)
        q := &fakeQueue{err: fault.At(fault.New("QUEUE_NOT_ENABLED", "queue_not_enabled", nil), "queue")}
        o.Queue = q
        code, out, diagnostic := run(t, o, "queue", "list", "--lang", language, "--json")
        var result struct {
            Error errorView `json:"error"`
        }
        if code != 1 || diagnostic != "" || json.Unmarshal([]byte(out), &result) != nil || result.Error.Code != "QUEUE_NOT_ENABLED" || result.Error.Stage != "queue" || !strings.Contains(result.Error.Message, "loaf queue enable --slots N") || !strings.Contains(result.Error.Message, "loaf run") || q.enabled.Slots != nil {
            t.Fatal(code, out, diagnostic, q.enabled)
        }
        code, out, diagnostic = run(t, o, "queue", "list", "--lang", language)
        if code != 1 || !strings.Contains(diagnostic, result.Error.Message) || strings.Contains(diagnostic, "saved request") || strings.Contains(diagnostic, "已保存的请求") || q.enabled.Slots != nil {
            t.Fatal(code, out, diagnostic, q.enabled)
        }
    }
}
