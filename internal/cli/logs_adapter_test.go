package cli

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "io"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/cli/prompt"
    "github.com/elebirds/loaf/internal/client"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/i18n"
    "github.com/elebirds/loaf/internal/wire"
)

type uxERemote struct {
    runRemote
    requests []wire.Request
    targets  []config.Target
    mode     string
    controls int
}

func (r *uxERemote) Control(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (*wire.RunRecord, error) {
    r.controls++
    return r.runRemote.Control(ctx, target, runner, req, batch)
}

func (r *uxERemote) Observe(_ context.Context, target config.Target, _ string, req wire.Request, _ bool) (wire.Observation, error) {
    r.requests = append(r.requests, req)
    r.targets = append(r.targets, target)
    text := "中文\x00\xff\x1b[31m private-log\n"
    return wire.Observation{Record: r.record(req), Log: wire.LogChunk{Text: text, Offset: int64(len(text))}}, nil
}

func (r *uxERemote) Follow(_ context.Context, target config.Target, _ string, req wire.Request, _ bool, emit func(wire.LogEvent) error) error {
    r.requests = append(r.requests, req)
    r.targets = append(r.targets, target)
    if r.mode == "cancel" {
        return fault.Wrap("OBSERVATION_CANCELED", "observation_canceled", context.Canceled)
    }
    record := &wire.RunRecord{FormatVersion: 1, Request: req, Status: "running", SupervisorPID: 123}
    text := "first 中文\n"
    if r.mode == "bytes" {
        text = "中文\x00\xff\x1b[31m private-log\n"
    }
    offset := int64(len(text))
    if err := emit(wire.LogEvent{Type: "chunk", Record: record, Log: wire.LogChunk{Text: text, Offset: offset}}); err != nil {
        return err
    }
    if r.mode == "eof" {
        return nil
    }
    exit := 7
    record.Status, record.ExitCode = "failed", &exit
    return emit(wire.LogEvent{Type: "end", Record: record, Log: wire.LogChunk{Offset: offset}})
}

func uxEFixture(t *testing.T, input, language string) (*invocation, *uxERemote, testOptions, string) {
    t.Helper()
    o, remote := runFixture(t)
    if code, out, stderr := run(t, o, "run", "--json", "--", "true"); code != 0 {
        t.Fatal(code, out, stderr)
    }
    id := remote.req.RunID
    read := &uxERemote{}
    o.Runs.Remote, o.Runs.Observations = read, o.State
    o.Interactive = true
    o.In = strings.NewReader(input)
    settings, err := o.Config.Load()
    if err != nil {
        t.Fatal(err)
    }
    l, err := i18n.New(language, nil)
    if err != nil {
        t.Fatal(err)
    }
    c := &invocation{
        ui: true, app: client.New(o.Dependencies, settings), options: o.Options, grammar: &grammar{},
        output: &presenter{locale: l, out: o.Out, err: o.Err, command: "logs"},
        input:  prompt.New(prompt.Options{In: o.In, Err: o.Err, Interactive: true}),
    }
    return c, read, o, id
}

func TestUXELogsFollowPreservesBytesAndNDJSONContract(t *testing.T) {
    for _, language := range []string{"en", "zh-Hans"} {
        for _, mode := range []string{"json", "pipe", "terminal"} {
            c, remote, o, id := uxEFixture(t, "", language)
            remote.mode = "bytes"
            c.grammar.Logs.ID, c.grammar.Logs.Follow = id, true
            c.output.json = mode == "json"
            c.input = prompt.New(prompt.Options{In: uxCoreNoInput{t}})
            data, err := c.logs(context.Background())
            if err != nil || data != nil {
                t.Fatal(data, err)
            }
            if mode != "json" {
                if o.Out.(*bytes.Buffer).String() != "中文\x00\xff\x1b[31m private-log\n" {
                    t.Fatal(o.Out)
                }
                continue
            }
            if o.Err.(*bytes.Buffer).Len() != 0 {
                t.Fatal(o.Err)
            }
            rows := strings.Split(strings.TrimSpace(o.Out.(*bytes.Buffer).String()), "\n")
            if len(rows) != 2 {
                t.Fatal(rows)
            }
            for _, row := range rows {
                var frame map[string]any
                if json.Unmarshal([]byte(row), &frame) != nil {
                    t.Fatal(row)
                }
                data := frame["data"].(map[string]any)
                runObj := data["run"].(map[string]any)
                if runObj["target"] != "lab" {
                    t.Fatal(frame)
                }
            }
        }
    }
}

func TestUXENativeOwnershipReleasedAfterRead(t *testing.T) {
    c, _, _, id := uxEFixture(t, "after\n", "en")
    c.grammar.Logs.ID, c.grammar.Logs.Follow = id, true
    if _, err := c.logs(context.Background()); err != nil {
        t.Fatal(err)
    }
    ctx, cancel := context.WithTimeout(context.Background(), time.Second)
    defer cancel()
    value, err := c.input.PlainText(ctx, "next", 64)
    if err != nil || value != "after" {
        t.Fatal(value, err)
    }
}

func TestUXEDirectFullInvocationNeverPrompts(t *testing.T) {
    for _, language := range []string{"en", "zh-Hans"} {
        for _, mode := range []string{"tty", "NO_COLOR", "dumb", "pipe", "json"} {
            _, remote, o, id := uxEFixture(t, "", language)
            o.In = uxCoreNoInput{t}
            o.Env["NO_COLOR"], o.Env["TERM"] = "", "xterm-256color"
            if mode == "NO_COLOR" {
                o.Env["NO_COLOR"] = "1"
            }
            if mode == "dumb" {
                o.Env["TERM"] = "dumb"
            }
            args := []string{"--lang", language, "logs", "-f", "-n", "50"}
            if mode != "pipe" {
                args = append(args, id)
            }
            if mode == "json" {
                args = append(args, "--json")
            }
            code, out, stderr := run(t, o, args...)
            if code != 0 || len(remote.requests) != 1 || remote.requests[0].RunID != id || remote.requests[0].Tail != 50 || remote.controls != 0 {
                t.Fatal(code, out, stderr, remote.requests)
            }
            if mode == "json" {
                if stderr != "" || !strings.Contains(out, `"type":"end"`) {
                    t.Fatal(out, stderr)
                }
            } else if out != "first 中文\n" || !strings.Contains(stderr, id) || strings.Contains(stderr, "\x1b[") {
                t.Fatal(out, stderr)
            }
        }
    }
}

type logFailureWriter struct{}

func (logFailureWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestDirectLogCancellationAndConsumerFailureNeverReopenInput(t *testing.T) {
    for _, mode := range []string{"cancel", "consumer"} {
        c, remote, o, id := uxEFixture(t, "", "en")
        c.grammar.Logs.ID, c.grammar.Logs.Follow = id, true
        c.input = prompt.New(prompt.Options{In: uxCoreNoInput{t}})
        if mode == "cancel" {
            remote.mode = "cancel"
        } else {
            c.output.out = logFailureWriter{}
        }
        _, err := c.logs(context.Background())
        var failure *fault.Error
        want := "OBSERVATION_CANCELED"
        if mode == "consumer" {
            want = "LOG_CONSUMER_FAILED"
        }
        if !errors.As(err, &failure) || failure.Code != want || len(remote.requests) != 1 || remote.controls != 0 || strings.Contains(o.Err.(*bytes.Buffer).String(), "loaf logs") {
            t.Fatal(mode, err, remote.requests, remote.controls, o.Err)
        }
    }
}
