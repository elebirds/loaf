package cli

import (
    "context"
    "encoding/json"
    "os"
    "path/filepath"
    "slices"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/config"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

func TestStopSettingsAndPublicOutput(t *testing.T) {
    o, remote := runFixture(t)
    if code, out, stderr := run(t, o, "run", "--json", "--", "python", "train.py"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    id := remote.req.RunID
    base, err := os.ReadFile(o.Config.ConfigFile)
    if err != nil {
        t.Fatal(err)
    }
    globalGrace, projectGrace, zero := int64(30000), int64(2000), int64(0)
    for _, tc := range []struct {
        global, project string
        flags           []string
        want            *int64
    }{
        {},
        {global: "30s", want: &globalGrace},
        {global: "30s", project: "2s", want: &projectGrace},
        {global: "30s", project: "2s", flags: []string{"--grace", "0s"}, want: &zero},
    } {
        data := append([]byte(nil), base...)
        if tc.global != "" {
            data = append(data, []byte("\n[stop]\ngrace = '"+tc.global+"'\n")...)
        }
        if err := os.WriteFile(o.Config.ConfigFile, data, 0600); err != nil {
            t.Fatal(err)
        }
        text := ""
        if tc.project != "" {
            text = "[stop]\ngrace = '" + tc.project + "'\n"
        }
        if err := os.WriteFile(filepath.Join(o.CWD, "loaf.toml"), []byte(text), 0600); err != nil {
            t.Fatal(err)
        }
        for _, language := range []string{"en", "zh-Hans"} {
            args := append([]string{"--lang", language, "stop", "--json"}, tc.flags...)
            code, out, stderr := run(t, o, args...)
            var response struct {
                OK   bool           `json:"ok"`
                Data execution.View `json:"data"`
            }
            if err := json.Unmarshal([]byte(out), &response); err != nil || code != 0 || stderr != "" || !response.OK || response.Data.ID != id || response.Data.Status != "failed" || response.Data.ExitCode == nil || *response.Data.ExitCode != 7 || strings.Count(strings.TrimSpace(out), "\n") != 0 {
                t.Fatal(code, out, stderr, err)
            }
            if remote.req.Action != "stop" || remote.req.RunID != id || (remote.req.GraceMillis == nil) != (tc.want == nil) || tc.want != nil && *remote.req.GraceMillis != *tc.want {
                t.Fatal("wrong stop selection or policy", remote.req, tc)
            }
        }
    }
    for _, language := range []string{"en", "zh-Hans"} {
        code, out, stderr := run(t, o, "--lang", language, "stop", "--help")
        if code != 0 || stderr != "" || !strings.Contains(out, "--grace") || strings.Contains(out, "--target") {
            t.Fatal(code, out, stderr)
        }
        code, out, stderr = run(t, o, "--lang", language, "stop", id)
        if code != 0 || !strings.Contains(out, id) || stderr == "" {
            t.Fatal(code, out, stderr)
        }
        if language == "zh-Hans" && (!strings.Contains(out, "失败") || !strings.Contains(stderr, "等待确认")) {
            t.Fatal(out, stderr)
        }
    }
    for _, args := range [][]string{{"stop", id, "--tag", "sweep"}, {"stop", "--target", "lab"}, {"stop", "--grace", "bad"}, {"stop", "--grace="}, {"stop", "--grace", "-1s"}, {"stop", "--grace", "6m"}} {
        code, out, stderr := run(t, o, append(args, "--json")...)
        if code != 2 || stderr != "" || !strings.Contains(out, `"code":"BAD_CONFIG"`) {
            t.Fatal(args, code, out, stderr)
        }
    }
}

type stopFailureRemote struct {
    execution.Remote
    code string
}

func (r stopFailureRemote) Control(context.Context, config.Target, string, wire.Request, bool) (*wire.RunRecord, error) {
    return nil, &ssh.RemoteError{Code: r.code}
}

func (r stopFailureRemote) Observe(_ context.Context, _ config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
    return wire.Observation{Record: &wire.RunRecord{FormatVersion: 1, Request: req, Status: "running", SupervisorPID: 123}}, nil
}

func TestStopUncertaintyAndRejectedRequests(t *testing.T) {
    o, _ := runFixture(t)
    if code, out, stderr := run(t, o, "run", "--json", "--", "python", "train.py"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    for _, tc := range []struct {
        remote, want string
        exit         int
        flags        []string
    }{
        {"STOP_UNCONFIRMED", "STOP_UNCONFIRMED", 3, nil},
        {"BAD_REQUEST", "BAD_REQUEST", 1, []string{"--grace", "0s"}},
        {"RUN_NOT_FOUND", "RUN_NOT_FOUND", 1, nil},
    } {
        o.Runs.Remote = stopFailureRemote{code: tc.remote}
        for _, lang := range []string{"en", "zh-Hans"} {
            args := append([]string{"--lang", lang, "stop", "--json"}, tc.flags...)
            code, out, stderr := run(t, o, args...)
            if code != tc.exit || stderr != "" || !strings.Contains(out, `"code":"`+tc.want+`"`) || !strings.Contains(out, `"run_id":`) || strings.Contains(out, `"status":"stopped"`) {
                t.Fatal(code, out, stderr)
            }
        }
    }
}

type batchStopCLI struct {
    execution.Remote
    t        *testing.T
    controls []string
    failID   string
}

func (r *batchStopCLI) Control(_ context.Context, target config.Target, _ string, req wire.Request, _ bool) (*wire.RunRecord, error) {
    if req.Action != "stop" || req.GraceMillis == nil || *req.GraceMillis != 0 || target.Destination != "original" {
        r.t.Fatal("stop did not use the saved binding and explicit grace", target, req)
    }
    r.controls = append(r.controls, req.RunID)
    if req.RunID == r.failID {
        return nil, &ssh.RemoteError{Code: "STOP_UNCONFIRMED"}
    }
    return &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "stopped", Reason: "USER_STOPPED"}, nil
}

func TestStopBatchKeepsOrderedOutcomesAndLocalizesRowErrors(t *testing.T) {
    for _, lang := range []string{"en", "zh-Hans"} {
        t.Run(lang, func(t *testing.T) {
            o, _, refs := psFixture(t)
            o.Runs.Observations = o.State
            already, failed, stopped := refs[0].ID, refs[1].ID, refs[2].ID
            if err := o.State.SaveRunObservation(t.Context(), refs[0].ProjectID, already, task.RunObservation{
                Last: &task.ObservedRun{Status: "succeeded", ObservedAt: time.Now().UTC()},
            }); err != nil {
                t.Fatal(err)
            }
            remote := &batchStopCLI{t: t, failID: failed}
            o.Runs.Remote = remote
            for _, selector := range [][]string{{stopped, "missing"}, {stopped, "--tag=sweep"}, {stopped, stopped}} {
                code, out, diagnostic := run(t, o, append([]string{"stop", "--json"}, selector...)...)
                if code == 0 || diagnostic != "" || len(remote.controls) != 0 {
                    t.Fatal("invalid selection sent a stop", selector, code, out, diagnostic, remote.controls)
                }
            }
            code, out, diagnostic := run(t, o, "--lang", lang, "stop", already, failed, stopped, "--grace=0s", "--json")
            var result struct {
                OK    bool      `json:"ok"`
                Error errorView `json:"error"`
                Data  stopBatch `json:"data"`
            }
            if code != 3 || diagnostic != "" || json.Unmarshal([]byte(out), &result) != nil || result.OK ||
                result.Error.Code != "STOP_UNCONFIRMED" || result.Data.Selected != 3 || result.Data.Stopped != 1 ||
                result.Data.AlreadyTerminal != 1 || result.Data.Failed != 1 || len(result.Data.Runs) != 3 ||
                !slices.Equal(remote.controls, []string{failed, stopped}) {
                t.Fatal(code, out, diagnostic, remote.controls)
            }
            for i, want := range []struct{ id, outcome string }{
                {already, "already_terminal"}, {failed, "failed"}, {stopped, "stopped"},
            } {
                row := result.Data.Runs[i]
                if row.Result.ID != want.id || row.Outcome != want.outcome || (row.Error != nil) != (want.outcome == "failed") {
                    t.Fatal(row, want, out)
                }
            }
            message := "Task termination is not confirmed."
            if lang == "zh-Hans" {
                message = "尚未确认任务已结束"
            }
            rowErr := result.Data.Runs[1].Error
            if rowErr.Code != "STOP_UNCONFIRMED" || !strings.Contains(rowErr.Message, message) {
                t.Fatal(rowErr, out)
            }
        })
    }
}

func TestStopByTagSelectsRunsWithAllTagsAndPrintsSummary(t *testing.T) {
    o, _, refs := psFixture(t)
    o.Runs.Metadata = o.State
    o.Runs.Remote = &batchStopCLI{t: t}
    for i, tags := range [][]string{{"sweep", "fixture,tag"}, {"sweep"}, {"fixture,tag"}, {"sweep", "fixture,tag"}} {
        if err := o.State.SaveRunMetadata(t.Context(), refs[i].ProjectID, refs[i].ID, task.RunMetadata{Tags: tags}); err != nil {
            t.Fatal(err)
        }
    }
    code, out, diagnostic := run(t, o, "--lang", "zh-Hans", "stop", "--tag", "sweep", "--tag", "fixture,tag", "--grace", "0s")
    remote := o.Runs.Remote.(*batchStopCLI)
    if code != 0 || !strings.Contains(out, "已选 2 项 · 已停止 2 项 · 已结束 0 项 · 失败 0 项") ||
        !slices.Equal(remote.controls, []string{refs[0].ID, refs[3].ID}) || strings.Count(diagnostic, "等待确认") != 2 {
        t.Fatal(code, out, diagnostic, remote.controls)
    }
}
