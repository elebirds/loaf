package cli

import (
    "context"
    "encoding/json"
    "reflect"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/queue"
)

type fakeQueue struct {
    enabled client.QueueEnableInput
    listed  client.QueueListInput
    paused  client.QueuePauseInput
    reset   client.QueueResetInput
    mode    client.RunModeResult
    result  queue.Result
    err     error
}

func (q *fakeQueue) Enable(_ context.Context, in client.QueueEnableInput) (client.QueueEnableResult, error) {
    q.enabled = in
    result := client.QueueEnableResult{Result: q.result, RunModeResult: q.mode}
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
    result.Status = &queue.Status{
        TargetID:           "lab",
        Slots:              in.Slots,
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
    if q.enabled.Target == nil || *q.enabled.Target != "gpu" || q.enabled.Slots != 2 || !reflect.DeepEqual(q.enabled.GPUs, []string{"0", "1", "2", "3"}) || q.enabled.GPUsPerSlot == nil || *q.enabled.GPUsPerSlot != 2 || q.enabled.IdleShutdown == nil || *q.enabled.IdleShutdown != 15*time.Minute || q.enabled.Webhook == nil || *q.enabled.Webhook != "https://example.com/hook" {
        t.Fatalf("unexpected enable input: %+v", q.enabled)
    }
    code, out, stderr = run(t, o, "queue", "enable", "--target", "gpu", "--slots", "2", "--idle-shutdown", "0s", "--json")
    if code != 0 || stderr != "" || q.enabled.IdleShutdown == nil || *q.enabled.IdleShutdown != 0 || q.enabled.GPUsPerSlot != nil || q.enabled.Webhook != nil {
        t.Fatalf("explicit 0s and omitted GPU width/webhook must stay distinct: code=%d out=%s err=%s got=%+v", code, out, stderr, q.enabled)
    }
    var env struct {
        OK   bool         `json:"ok"`
        Data queue.Result `json:"data"`
    }
    if err := json.Unmarshal([]byte(out), &env); err != nil || !env.OK || env.Data.Status == nil || env.Data.Status.Slots != 2 {
        t.Fatal(out, err)
    }
    code, out, stderr = run(t, o, "queue", "enable", "--target", "gpu", "--webhook", "", "--gpus-per-slot", "0", "--json")
    if code != 0 || stderr != "" || q.enabled.Webhook == nil || *q.enabled.Webhook != "" || q.enabled.GPUsPerSlot == nil || *q.enabled.GPUsPerSlot != 0 {
        t.Fatalf("parser hid explicit empty/zero from the queue workflow: %d %s %s %+v", code, out, stderr, q.enabled)
    }

    for _, lang := range []string{"en", "zh-Hans"} {
        q.result = queue.Result{
            Status: &queue.Status{TargetID: "gpu", Slots: 2, GPUs: []string{"0", "1"}, GPUsPerSlot: 1, IdleShutdownMillis: (15 * time.Minute).Milliseconds(), Reserved: 1, Queued: 1},
            Requests: []queue.Request{
                {ID: "q_1", RunID: "r_1", State: "submitted", Name: "exp1", GPUIDs: []string{"0"}},
                {ID: "q_2", RunID: "r_2", State: "queued", Name: "exp2", Position: new(1), Ahead: new(0)},
            },
        }
        code, out, stderr = run(t, o, "--lang", lang, "queue", "list", "--limit", "50")
        position := map[string]string{"en": "pos=#1", "zh-Hans": "第 1 位"}[lang]
        if code != 0 || stderr != "" || !strings.Contains(out, "q_1") || !strings.Contains(out, "GPU=0") || !strings.Contains(out, "15m0s") || !strings.Contains(out, position) || q.listed.Limit != 50 {
            t.Fatal(lang, code, out, stderr, q.listed)
        }
    }
    code, out, stderr = run(t, o, "queue", "list", "--json")
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &env) != nil || len(env.Data.Requests) != 2 ||
        env.Data.Requests[0].Position != nil || env.Data.Requests[1].Ahead == nil || *env.Data.Requests[1].Ahead != 0 ||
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

func TestQueueEnableSuggestsLocalDefaultOnlyForDirectAlias(t *testing.T) {
    o := fixture(t)
    q := &fakeQueue{mode: client.RunModeResult{Target: "my-gpu", RunMode: config.RunDirect}}
    o.Queue = q
    want := []string{"loaf", "machine", "set", "my-gpu", "--run-mode", "queue"}
    for lang, phrase := range map[string]string{"en": "direct execution", "zh-Hans": "默认直跑"} {
        code, out, stderr := run(t, o, "--lang", lang, "queue", "enable", "--slots", "1")
        if code != 0 || stderr != "" || !strings.Contains(out, phrase) || !strings.Contains(out, strings.Join(want, " ")) {
            t.Fatal(lang, code, out, stderr)
        }
    }
    code, out, stderr := run(t, o, "queue", "enable", "--slots", "1", "--json")
    var env struct {
        Data    queue.Result `json:"data"`
        Actions []nextAction `json:"next_actions"`
    }
    if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &env) != nil || env.Data.Status == nil || len(env.Actions) != 1 {
        t.Fatal(code, out, stderr)
    }
    action := env.Actions[0]
    if !reflect.DeepEqual(action.Command, want) || action.Kind != "set_queue_default" || !action.RequiresConfirmation {
        t.Fatal(action)
    }
    assertPublicNextAction(t, action)
    q.mode.RunMode = config.RunQueue
    code, out, _ = run(t, o, "queue", "enable", "--slots", "1", "--json")
    if code != 0 || strings.Contains(out, "set_queue_default") {
        t.Fatal(code, out)
    }
    q.mode.RunMode = config.RunDirect
    q.err = fault.New("QUEUE_UNAVAILABLE", "queue_operation_failed", nil)
    code, out, _ = run(t, o, "queue", "enable", "--slots", "1", "--json")
    if code == 0 || strings.Contains(out, "set_queue_default") {
        t.Fatal(code, out)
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
        if code != 1 || diagnostic != "" || json.Unmarshal([]byte(out), &result) != nil || result.Error.Code != "QUEUE_NOT_ENABLED" || result.Error.Stage != "queue" || !strings.Contains(result.Error.Message, "loaf queue enable --slots N") || !strings.Contains(result.Error.Message, "loaf run") || q.enabled.Slots != 0 {
            t.Fatal(code, out, diagnostic, q.enabled)
        }
        code, out, diagnostic = run(t, o, "queue", "list", "--lang", language)
        if code != 1 || !strings.Contains(diagnostic, result.Error.Message) || strings.Contains(diagnostic, "saved request") || strings.Contains(diagnostic, "已保存的请求") || q.enabled.Slots != 0 {
            t.Fatal(code, out, diagnostic, q.enabled)
        }
    }
}
