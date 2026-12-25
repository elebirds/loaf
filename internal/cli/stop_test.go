package cli

import (
    "context"
    "encoding/json"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/config"
    execution "github.com/elebirds/loaf/internal/run"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/wire"
)

func TestStopSettingsAndPublicOutput(t *testing.T) {
    o, remote := runFixture(t)
    if code, out, stderr := run(t, o, "run", "--json", "--", "python", "train.py"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    id := remote.req.RunID
    o.CWD = t.TempDir()
    for _, tc := range []struct {
        flags []string
        want  *int64
    }{
        {},
        {[]string{"--grace", "2s"}, new(int64(2000))},
        {[]string{"--grace", "0s"}, new(int64(0))},
    } {
        for _, language := range []string{"en", "zh-Hans"} {
            args := append([]string{"--lang", language, "stop", id, "--json"}, tc.flags...)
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
    for _, args := range [][]string{{"stop", id, "--tag", "sweep"}, {"stop", "--target", "lab"}, {"stop", id, "--grace", "bad"}, {"stop", "--grace="}, {"stop", id, "--grace", "-1s"}, {"stop", id, "--grace", "6m"}} {
        code, out, stderr := run(t, o, append(args, "--json")...)
        if code != 2 || stderr != "" || !strings.Contains(out, `"code":"BAD_CONFIG"`) {
            t.Fatal(args, code, out, stderr)
        }
    }
}

func TestStopUncertaintyAndRejectedRequests(t *testing.T) {
    o, remote := runFixture(t)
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
        o.Runs.Remote = remoteStub{
            control: func(context.Context, config.Target, string, wire.Request, bool) (*wire.RunRecord, error) {
                return nil, &ssh.RemoteError{Code: tc.remote}
            },
        }
        for _, lang := range []string{"en", "zh-Hans"} {
            args := append([]string{"--lang", lang, "stop", remote.req.RunID, "--json"}, tc.flags...)
            code, out, stderr := run(t, o, args...)
            if code != tc.exit || stderr != "" || !strings.Contains(out, `"code":"`+tc.want+`"`) || !strings.Contains(out, `"run_id":`) || strings.Contains(out, `"status":"stopped"`) {
                t.Fatal(code, out, stderr)
            }
        }
    }
}

func TestStopRejectsMultipleIDsBeforeContactingTheMachine(t *testing.T) {
    o, _, refs := psFixture(t)
    o.Runs.Remote = remoteStub{}
    if code, out, stderr := run(t, o, "stop", refs[0].ID, refs[1].ID, "--json"); code != 2 || stderr != "" || !json.Valid([]byte(out)) {
        t.Fatal(code, out, stderr)
    }
}
