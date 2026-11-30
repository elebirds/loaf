package cli

import (
    "bytes"
    "encoding/json"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/i18n"
    execution "github.com/elebirds/loaf/internal/run"
)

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

func TestTerminalRunStageKeepsOutcomeAndNextActionClear(t *testing.T) {
    for _, language := range []string{"en", "zh-Hans"} {
        locale, _ := i18n.New(language, nil)
        for _, tc := range []struct {
            phase, status, reason string
            exit                  int
        }{
            {phase: "command", status: "succeeded", exit: 0},
            {phase: "command", status: "failed", exit: 7},
            {phase: "setup", status: "failed", reason: "EXEC_FAILED", exit: 126},
            {phase: "setup", status: "stopped", exit: 143},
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
            printRunRow(out, view, locale)
            if !strings.Contains(out.String(), phase) {
                t.Fatal(out)
            }
            for _, active := range []string{"running command", "running setup", "copying source", "starting supervisor", "执行命令", "准备环境", "复制源码", "启动监督进程"} {
                if strings.Contains(phase, active) {
                    t.Fatal("terminal stage claims active execution", tc, phase)
                }
            }
        }
        out := &bytes.Buffer{}
        printRun(out, execution.View{ID: "r_preparing", Status: "unknown", Submission: "preparing", Phase: "prepared", Reason: "COPY_FAILED"}, locale)
        if !strings.Contains(out.String(), locale.Text("run_phase_prepared")) || !strings.Contains(out.String(), locale.Text("run_reason_COPY_FAILED")) {
            t.Fatal("preparation failure lost its stage", out)
        }
    }
}
