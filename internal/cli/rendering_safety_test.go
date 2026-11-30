package cli

import (
    "bytes"
    "encoding/json"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/i18n"
    "github.com/elebirds/loaf/internal/queue"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
)

func TestHumanRenderingHandlesNewAndUnknownEnumsWithoutPanic(t *testing.T) {
    for _, lang := range []string{"en", "zh-Hans"} {
        l, err := i18n.New(lang, nil)
        if err != nil {
            t.Fatal(err)
        }
        for _, reason := range []string{"QUEUE_CANCELED", "FORCE_CLEANED", "SUPERVISOR_TERMINATED", "FUTURE_UNKNOWN_REASON"} {
            view := execution.View{
                ID: "r_enum", Target: "lab", Status: "stopped", Submission: "submitted",
                Phase: "future_phase", Reason: reason,
                Queue: &queue.Request{ID: "q_1", RunID: "r_enum", State: "future_queue_state"},
            }
            out := &bytes.Buffer{}
            printRun(out, view, l)
            if !strings.Contains(out.String(), "r_enum") {
                t.Fatalf("%s printRun(%s): %q", lang, reason, out.String())
            }
            if reason == "FUTURE_UNKNOWN_REASON" && !strings.Contains(out.String(), reason) {
                t.Fatalf("%s printRun unknown reason fallback missing: %q", lang, out.String())
            }
            rowOut := &bytes.Buffer{}
            printRunRow(rowOut, view, l)
            if !strings.Contains(rowOut.String(), "r_enum") {
                t.Fatalf("%s printRunRow(%s): %q", lang, reason, rowOut.String())
            }
        }
        // Unknown status with queue request must use localizedQueueState without panicking.
        qOut := &bytes.Buffer{}
        printRun(qOut, execution.View{
            ID: "r_q", Target: "lab", Status: "unknown",
            Queue: &queue.Request{ID: "q_2", RunID: "r_q", State: "future_queue_state"},
        }, l)
        if !strings.Contains(qOut.String(), "future_queue_state") {
            t.Fatalf("%s unknown queue state fallback missing: %q", lang, qOut.String())
        }

        // Trace stages including machine-health, status-batch, and an unknown future stage.
        traceOut := &bytes.Buffer{}
        printTrace(traceOut, ssh.TraceReport{
            TotalMillis: 42,
            Stages: []ssh.TraceStage{
                {Stage: "machine-health", ElapsedMillis: 10, Outcome: "ok"},
                {Stage: "status-batch", ElapsedMillis: 12, Outcome: "ok"},
                {Stage: "future-stage", ElapsedMillis: 20, Outcome: "future-outcome", Reason: "future-reason"},
            },
        }, l)
        if !strings.Contains(traceOut.String(), "future-stage") || !strings.Contains(traceOut.String(), "future-reason") {
            t.Fatalf("%s printTrace missing fallbacks: %q", lang, traceOut.String())
        }

        // Presenter error stage rendering for machine-health, status-batch, and unknown stage.
        for _, stage := range []string{"machine-health", "status-batch", "future-stage"} {
            out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
            p := &presenter{locale: l, out: out, err: errOut, command: "status"}
            code := p.finish(nil, fault.At(fault.New("SSH_FAILED", "ssh_failed", nil), stage))
            if code != 1 || errOut.Len() == 0 {
                t.Fatalf("%s finish stage=%s: code=%d err=%q", lang, stage, code, errOut.String())
            }
        }

        // Cloud feedback failure kinds including newly added and unknown future kinds.
        for _, kind := range []string{"canceled", "private_master_exit", "remote_prerequisite", "runner", "future_failure_kind"} {
            errOut := &bytes.Buffer{}
            fb := &cloudFeedback{
                call: &invocation{output: &presenter{locale: l, err: errOut, command: "cloud bind"}},
                mode: "plain",
            }
            if err := fb.emit(cloud.Event{Type: "future_stage", At: time.Now().UTC(), FailureKind: kind}); err != nil {
                t.Fatalf("%s cloudFeedback.emit(%s): %v", lang, kind, err)
            }
            if kind == "future_failure_kind" && !strings.Contains(errOut.String(), kind) {
                t.Fatalf("%s cloudFeedback fallback missing: %q", lang, errOut.String())
            }
        }
    }
}

func TestInteractiveNonTTYEmitsTerminalRequired(t *testing.T) {
    o, _ := uxFixture(t)
    o.Interactive = false
    for _, args := range [][]string{
        {"clean", "r_missing", "-i"},
        {"cloud", "acquire", "gpu", "-i"},
        {"cloud", "profile", "remove", "train", "-i"},
        {"cloud", "start", "inst-1", "-i"},
        {"cloud", "stop", "inst-1", "-i"},
        {"cloud", "release", "inst-1", "-i"},
        {"cloud", "reconcile", "c_1", "--no-instance", "-i"},
    } {
        code, out, stderr := run(t, o, args...)
        if code != 2 || out != "" || !strings.Contains(stderr, "--interactive") {
            t.Fatalf("%v: expected ui_terminal_required (exit 2), got code=%d out=%q err=%q", args, code, out, stderr)
        }
    }
}

func TestStreamingJSONEarlyErrorsOmitZeroStructs(t *testing.T) {
    o := fixture(t)
    o.Runs = &execution.Service{Index: o.State}
    for _, args := range [][]string{
        {"logs", "r_missing", "-f", "--json"},
        {"exec", "--target", "missing", "--json", "--", "true"},
    } {
        code, out, stderr := run(t, o, args...)
        if code == 0 || stderr != "" {
            t.Fatalf("%v: code=%d out=%q err=%q", args, code, out, stderr)
        }
        var frame struct {
            OK    bool           `json:"ok"`
            Data  map[string]any `json:"data"`
            Error *errorView     `json:"error"`
        }
        if err := json.Unmarshal([]byte(out), &frame); err != nil || frame.OK || frame.Error == nil {
            t.Fatalf("%v: invalid frame %q (%v)", args, out, err)
        }
        if len(frame.Data) != 1 || frame.Data["type"] != "error" {
            t.Fatalf("%v: expected clean {type:error}, got %v", args, frame.Data)
        }
    }
}

func TestSchemaDefaultsAndAllowLargeFalseParsing(t *testing.T) {
    for _, argv := range [][]string{
        {"sync", "--allow-large=false"},
        {"run", "--allow-large=false", "--", "true"},
    } {
        m := &grammar{}
        p, err := newParser(m)
        if err != nil {
            t.Fatal(err)
        }
        if _, err := parse(p, m, argv, bootstrap(p.Model, argv)); err != nil {
            t.Fatalf("%v: %v", argv, err)
        }
        if argv[0] == "sync" && (m.Sync.AllowLarge == nil || *m.Sync.AllowLarge) {
            t.Fatalf("sync --allow-large=false parsed as %v", m.Sync.AllowLarge)
        }
        if argv[0] == "run" && (m.Run.AllowLarge == nil || *m.Run.AllowLarge) {
            t.Fatalf("run --allow-large=false parsed as %v", m.Run.AllowLarge)
        }
    }
    m := &grammar{}
    p, err := newParser(m)
    if err != nil {
        t.Fatal(err)
    }
    if _, err := parse(p, m, []string{"queue", "enable"}, bootstrap(p.Model, []string{"queue", "enable"})); err != nil {
        t.Fatal(err)
    }
    if m.Queue.Enable.GPUsPerSlot != nil {
        t.Fatalf("omitted --gpus-per-slot must reach the machine as an automatic default")
    }
}
