package cli

import (
    "bytes"
    "context"
    "encoding/json"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/i18n"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

type acceptedObservationFailure struct {
    runRemote
    launches int
}

type unavailableObservationState struct{ execution.ObservationStore }

func (unavailableObservationState) SaveRunObservation(context.Context, string, string, task.RunObservation) error {
    return fault.New("BAD_CONFIG", "run_state", nil)
}

func TestObservedResultSeparatesLocalStateFailureInBothLanguages(t *testing.T) {
    for _, lang := range []string{"en", "zh-Hans"} {
        for _, jsonMode := range []bool{true, false} {
            o, _ := runFixture(t)
            o.Runs.Observations = unavailableObservationState{}
            args := []string{"--lang", lang, "run", "--wait"}
            if jsonMode {
                args = append(args, "--json")
            }
            args = append(args, "--", "fixture-command")
            code, out, stderr := run(t, o, args...)
            if code != 2 {
                t.Fatal(code, out, stderr)
            }
            if jsonMode {
                var result struct {
                    Data  execution.View
                    Error errorView
                }
                if json.Unmarshal([]byte(out), &result) != nil || stderr != "" || result.Data.Status != "failed" || result.Data.Submission != "submitted" || result.Data.StateError != "BAD_CONFIG" || result.Data.QueryError != "" || result.Error.Stage != "local_state" {
                    t.Fatal(out, stderr)
                }
            } else {
                label, stage := "local state save failed", "local state persistence"
                if lang == "zh-Hans" {
                    label, stage = "本地状态保存失败", "保存本地状态"
                }
                if !strings.Contains(out, label) || !strings.Contains(stderr, stage) {
                    t.Fatal(out, stderr)
                }
            }
        }
    }
}

func (r *acceptedObservationFailure) Control(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (*wire.RunRecord, error) {
    r.launches++
    r.req = req
    return r.record(req), nil
}

func (r *acceptedObservationFailure) Observe(context.Context, config.Target, string, wire.Request, bool) (wire.Observation, error) {
    f := fault.New("SSH_FAILED", "ssh_failed", map[string]any{"Detail": "Connection closed by fixture"})
    f.Hint = "cloud_ssh_hint"
    return wire.Observation{}, fault.At(f, "observe")
}

func (r *acceptedObservationFailure) Follow(context.Context, config.Target, string, wire.Request, bool, func(wire.LogEvent) error) error {
    _, err := r.Observe(context.Background(), config.Target{}, "", wire.Request{}, true)
    return err
}

func TestAcceptedSubmissionSurvivesObservationFailure(t *testing.T) {
    for _, lang := range []string{"en", "zh-Hans"} {
        for _, jsonMode := range []bool{true, false} {
            o, _ := runFixture(t)
            remote := &acceptedObservationFailure{}
            o.Runs.Remote = remote
            args := []string{"--lang", lang, "run", "--wait"}
            if jsonMode {
                args = append(args, "--json")
            }
            args = append(args, "--", "fixture-command")
            code, out, stderr := run(t, o, args...)
            if code != 1 || remote.launches != 1 {
                t.Fatal(code, out, stderr, remote.launches)
            }
            if jsonMode {
                var response struct {
                    OK          bool
                    Data        execution.View
                    Error       errorView
                    NextActions []nextAction `json:"next_actions"`
                }
                if err := json.Unmarshal([]byte(out), &response); err != nil || response.OK || stderr != "" || response.Data.Status != "unknown" || response.Data.Submission != "submitted" || response.Error.Code != "SSH_FAILED" || response.Error.Stage != "observe" || response.Error.Detail == "" || response.Error.Hint == "" {
                    t.Fatal(out, stderr, err)
                }
                if len(response.NextActions) != 1 || strings.Join(response.NextActions[0].Command, " ") != "loaf wait "+remote.req.RunID+" --json" {
                    t.Fatal("observation failure must suggest querying the original Run ID", out)
                }
            } else {
                confirmed, stage := "submission confirmed", "Failed stage: experiment observation"
                if lang == "zh-Hans" {
                    confirmed, stage = "提交已确认", "失败阶段：观察实验状态"
                }
                if !strings.Contains(out, confirmed) || !strings.Contains(stderr, stage) {
                    t.Fatal(out, stderr)
                }
            }
            root, _, err := config.Discover(context.Background(), o.CWD)
            if err != nil {
                t.Fatal(err)
            }
            project, err := o.State.Existing(root)
            if err != nil {
                t.Fatal(err)
            }
            ref, err := o.State.Run(project.ID, remote.req.RunID)
            if err != nil || ref.Submission != "submitted" || ref.ID != remote.req.RunID {
                t.Fatal(ref, err)
            }
        }
    }
}

func TestWaitTimeoutKeepsPendingRunsAndShowsDuration(t *testing.T) {
    o, _, refs := psFixture(t)
    failed, pending := refs[0].ID, refs[1].ID
    completedAt := refs[0].CreatedAt.Add(65 * time.Second)
    o.Runs.Remote = remoteStub{observe: func(ctx context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
        if req.RunID != failed {
            <-ctx.Done()
            return wire.Observation{}, ctx.Err()
        }
        return wire.Observation{Record: &wire.RunRecord{
            FormatVersion: wire.FormatVersion, Request: req, Status: "failed", CompletedAt: &completedAt, ExitCode: new(7),
        }}, nil
    }}
    code, out, stderr := run(t, o, "wait", failed, pending, "--json")
    if code == 0 || !strings.Contains(out, "BAD_CONFIG") {
        t.Fatal(code, out, stderr)
    }
    args := []string{"wait", failed, "--timeout=1s"}
    for _, tc := range []struct{ lang, duration string }{
        {"en", "duration: 1m05s"},
        {"zh-Hans", "耗时：1m05s"},
    } {
        code, out, stderr = run(t, o, append([]string{"--lang", tc.lang}, args...)...)
        if code != 0 || !strings.Contains(out, tc.duration) || !strings.Contains(out, failed) {
            t.Fatal(code, out, stderr)
        }
        code, out, stderr = run(t, o, "--lang", tc.lang, "status", failed)
        if code != 0 || stderr != "" || !strings.Contains(out, tc.duration) {
            t.Fatal(code, out, stderr)
        }
    }
}

func TestWaitOneRunReturnsTaskAndWaitOutcome(t *testing.T) {
    o, _, refs := psFixture(t)
    o.Puller = &fakePuller{}
    for _, tc := range []struct {
        id      string
        timeout string
        want    int
    }{{refs[2].ID, "1s", 0}, {refs[0].ID, "50ms", 1}} {
        code, out, stderr := run(t, o, "wait", tc.id, "--pull", "--timeout", tc.timeout, "--json")
        var reply struct{ Data execution.View }
        if code != tc.want || stderr != "" || json.Unmarshal([]byte(out), &reply) != nil ||
            reply.Data.ID != tc.id || strings.Contains(out, `"runs":`) {
            t.Fatal(code, out, stderr)
        }
        if tc.want == 0 {
            if reply.Data.Status != "succeeded" || reply.Data.Pull == nil || reply.Data.Pull.RunID != tc.id || !strings.Contains(out, `"timed_out":false`) {
                t.Fatal(out)
            }
        } else if !*reply.Data.TimedOut || reply.Data.Pull != nil || !strings.Contains(out, `"code":"WAIT_TIMEOUT"`) {
            t.Fatal(out)
        }
    }
}

func TestWaitContinuesWithOriginalOptionsAndKnownOutcome(t *testing.T) {
    o, remote, refs := psFixture(t)
    o.Runs.Observations = o.State
    id := refs[0].ID
    args := []string{"wait", id, "--timeout", "30ms", "--pull", "--into=local results", "--json"}
    check := func(want []string, status string) {
        t.Helper()
        code, out, _ := run(t, o, args...)
        var reply struct {
            Data    execution.View
            Actions []nextAction `json:"next_actions"`
        }
        if code == 0 || json.Unmarshal([]byte(out), &reply) != nil || len(reply.Actions) != 1 ||
            strings.Join(reply.Actions[0].Command, "|") != strings.Join(want, "|") || (status != "" && reply.Data.Status != status) {
            t.Fatal(code, out)
        }
        assertPublicNextAction(t, reply.Actions[0])
    }
    check(append([]string{"loaf"}, args...), "")
    remote.statuses[id] = "succeeded"
    if code, out, _ := run(t, o, "wait", id, "--json"); code != 0 || !strings.Contains(out, "succeeded") {
        t.Fatal(code, out)
    }
    calls := remote.calls
    remote.failID = id
    if code, out, _ := run(t, o, "wait", id, "--json"); code != 0 || !strings.Contains(out, "succeeded") {
        t.Fatal(code, out)
    }
    for _, missing := range []bool{false, true} {
        o.Puller = &fakePuller{missing: missing, offline: !missing}
        check([]string{"loaf", "pull", id, "--into=local results", "--json"}, "succeeded")
    }
    if remote.calls != calls {
        t.Fatal("terminal wait contacted the remote runner")
    }
}

func TestWaitCLIAndOfflineObservations(t *testing.T) {
    o, remote, refs := psFixture(t)
    o.Runs.Observations = o.State
    remote.failID = refs[0].ID
    code, out, stderr := run(t, o, "wait", refs[0].ID, "--timeout", "20ms", "--json")
    if code != 1 || stderr != "" || !strings.Contains(out, `"query_error":`) {
        t.Fatal(code, out, stderr)
    }
    if code, out, _ := run(t, o, "wait", refs[1].ID, "--json"); code != 0 {
        t.Fatal(code, out)
    }
    o.Runs = nil
    code, out, stderr = run(t, o, "status", refs[1].ID, "--local", "--json")
    if code != 0 || stderr != "" || strings.Contains(out, `"last_observation"`) || !strings.Contains(out, `"observed_at"`) || !strings.Contains(out, `"status":"failed"`) {
        t.Fatal(code, out, stderr)
    }
    for _, lang := range []string{"en", "zh-Hans"} {
        code, out, stderr = run(t, o, "status", "--lang", lang)
        if code != 0 || stderr != "" || out == "" {
            t.Fatal(code, out, stderr)
        }
    }
}

func TestTerminalRunStageKeepsOutcomeAndNextActionClear(t *testing.T) {
    for _, language := range []string{"en", "zh-Hans"} {
        locale, _ := i18n.New(language, nil)
        for _, tc := range []struct {
            phase, status, reason string
            exit                  int
        }{
            {phase: "command", status: "succeeded", exit: 0},
            {phase: "command", status: "failed", exit: 7},
            {phase: "command", status: "failed", reason: "EXEC_FAILED", exit: 126},
            {phase: "command", status: "stopped", exit: 143},
            {phase: "copying", status: "failed", reason: "COPY_FAILED", exit: 1},
            {phase: "starting", status: "failed", reason: "SUPERVISOR_START_FAILED", exit: 1},
            {phase: "command", status: "lost", reason: "HOST_REBOOTED"},
        } {
            action := "loaf logs r_terminal"
            if tc.status == "succeeded" {
                action = "loaf pull r_terminal"
            }
            phase := locale.Text("run_phase_" + tc.phase)
            var exitPtr *int
            if tc.status != "lost" {
                exit := tc.exit
                exitPtr = &exit
            }
            view := execution.View{ID: "r_terminal", Target: "lab", Status: tc.status, Submission: "submitted", Phase: tc.phase, Reason: tc.reason, ExitCode: exitPtr}
            out, diagnostic := &bytes.Buffer{}, &bytes.Buffer{}
            p := &presenter{command: "run", locale: locale, out: out, err: diagnostic}
            if code := p.finish(view, nil); code != 0 || diagnostic.Len() != 0 || !strings.Contains(out.String(), localizedRunState(tc.status, locale)) || !strings.Contains(out.String(), phase) || !strings.Contains(out.String(), action) {
                t.Fatal(code, out, diagnostic)
            }
            if tc.reason != "" && !strings.Contains(out.String(), locale.Text("run_reason_"+tc.reason)) {
                t.Fatal("terminal result lost its reason", tc, out)
            }
            out.Reset()
            stamp := time.Now().UTC()
            view.CreatedAt = stamp.Add(-time.Minute)
            view.ObservedAt = stamp
            printRunRow(out, view, locale)
            if !strings.Contains(out.String(), phase) || !strings.Contains(out.String(), stamp.Format(time.RFC3339)) {
                t.Fatal(out)
            }
            for _, active := range []string{"running command", "copying source", "starting supervisor", "执行命令", "复制源码", "启动监督进程"} {
                if strings.Contains(phase, active) {
                    t.Fatal("terminal stage claims active execution", tc, phase)
                }
            }
        }
        out := &bytes.Buffer{}
        printRun(out, execution.View{
            ID: "r_fail", Target: "lab", Status: "failed", ExitCode: new(1),
            LogTail: "Traceback:\nRuntimeError: CUDA OOM\n",
        }, locale)
        if !strings.Contains(out.String(), "CUDA OOM") || !strings.Contains(out.String(), locale.Text("run_log_tail")) {
            t.Fatal(language, out)
        }
        out.Reset()
        printRun(out, execution.View{ID: "r_preparing", Status: "unknown", Submission: "preparing", Phase: "prepared", Reason: "COPY_FAILED"}, locale)
        if !strings.Contains(out.String(), locale.Text("run_phase_prepared")) || !strings.Contains(out.String(), locale.Text("run_reason_COPY_FAILED")) {
            t.Fatal("preparation failure lost its stage", out)
        }
    }
}

func TestWaitRemovedFlags(t *testing.T) {
    o, remote, refs := psFixture(t)
    ref := refs[2]
    for _, args := range [][]string{{"wait", "--tag", "sweep"}, {"wait", ref.ID, "--fail-fast"}, {"wait", ref.ID, "--timeout=0s"}, {"status", ref.ID, "--wait", "1s"}, {"wait", ref.ID, "--webhook", "https://example.invalid/hook"}} {
        code, out, stderr := run(t, o, append(args, "--json")...)
        if code != 2 || stderr != "" || remote.calls != 0 || !strings.Contains(out, `"code":"BAD_CONFIG"`) {
            t.Fatal(args, code, out, stderr)
        }
    }

}
