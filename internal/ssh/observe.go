package ssh

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "io"
    "strings"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/wire"
)

// Observe returns a finite remote observation, optionally after bounded waiting.
func (c *Client) Observe(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (wire.Observation, error) {
    req.Action = "observe"
    response, err := c.ControlResponse(ctx, target, runner, req, batch)
    result := wire.Observation{Record: response.Record}
    if response.Log != nil {
        result.Log = *response.Log
    }
    if err == nil && (response.Record == nil || response.Log == nil) {
        err = fault.At(errBadResponse, req.Action)
    }
    return result, err
}

// StatusBatch fetches multiple run records and failure log tails in one SSH RPC.
func (c *Client) StatusBatch(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (map[string]*wire.RunRecord, map[string]string, error) {
    req.Action = "status-batch"
    resp, err := c.ControlResponse(ctx, target, runner, req, batch)
    if err != nil {
        return nil, nil, err
    }
    return resp.Records, resp.LogTails, nil
}

// Follow decodes one cancellable SSH stream. It never signals a remote run.
func (c *Client) Follow(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool, emit func(wire.LogEvent) error) (err error) {
    finish := c.Trace.stage("log_follow")
    defer func() { finish(err) }()
    defer func() { err = fault.At(err, "log_follow") }()
    if !wire.CompatibleVersion(wire.Version, req.Version) {
        return &RemoteError{Code: "VERSION_MISMATCH"}
    }
    session, err := c.prepare(ctx, target, batch)
    if err != nil {
        return err
    }
    defer session.close()
    target, batch = session.target, session.batch
    req.Action = "follow"
    data, err := json.Marshal(req)
    if err != nil {
        return err
    }
    streamCtx, cancel := context.WithCancel(ctx)
    defer cancel()
    cmd := commandContext(streamCtx, c.Binary, arguments(target, Quote(runner), batch)...)
    cmd.Env = session.env
    cmd.Stdin = bytes.NewReader(data)
    var diagnostic bytes.Buffer
    cmd.Stderr = &diagnostic
    output, err := cmd.StdoutPipe()
    if err != nil {
        return err
    }
    defer output.Close()
    if err := cmd.Start(); err != nil {
        return err
    }
    ended := false
    decoder := json.NewDecoder(output)
    var streamErr error
    decodeFailure := false
    for {
        var event struct {
            wire.LogEvent
            Error *wire.Error `json:"error"`
        }
        err := decoder.Decode(&event)
        if errors.Is(err, io.EOF) {
            break
        }
        if err != nil {
            streamErr = err
            decodeFailure = true
            break
        }
        if event.Record != nil && !wire.CompatibleVersion(wire.Version, event.Record.Request.Version) {
            streamErr = &RemoteError{Code: "VERSION_MISMATCH"}
            break
        }
        if event.Error != nil {
            streamErr = &RemoteError{Code: event.Error.Code, Path: event.Error.Path}
            break
        }
        if ended || event.Record == nil || (event.Type != "chunk" && event.Type != "end") {
            streamErr = errors.New("BAD_RESPONSE")
            break
        }
        if err := emit(event.LogEvent); err != nil {
            streamErr = err
            break
        }
        ended = event.Type == "end"
    }
    if streamErr != nil {
        cancel()
    }
    waitErr := cmd.Wait()
    if streamErr != nil {
        if decodeFailure {
            f := fault.Wrap("SSH_FAILED", "ssh_failed", session.transportError(streamErr))
            f.Params = map[string]any{"Detail": strings.TrimSpace(diagnostic.String())}
            return f
        }
        return streamErr
    }
    if waitErr != nil || !ended {
        f := fault.Wrap("SSH_FAILED", "ssh_failed", session.transportError(waitErr))
        f.Params = map[string]any{"Detail": strings.TrimSpace(diagnostic.String())}
        return f
    }
    return nil
}
