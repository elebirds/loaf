package ssh

import (
    "bytes"
    "compress/gzip"
    "context"
    "encoding/json"
    "errors"
    "io"
    "regexp"
    "strconv"
    "strings"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/wire"
)

var versionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,100}$`)
var errBadResponse = errors.New("BAD_RESPONSE")

// RemoteError distinguishes a runner's response from an interrupted transport.
type RemoteError struct {
    Code    string
    Path    string
    version *string
}

func (e *RemoteError) Error() string { return e.Code }

func runnerVersionRequest(version string) wire.Request {
    return wire.Request{FormatVersion: wire.FormatVersion, Version: version, Action: "version"}
}

func validRunnerPath(path string) bool {
    return strings.HasPrefix(path, "/") && !strings.ContainsAny(path, "\x00\r\n")
}

// DeployRunner installs a matching packaged gzip stream if verification fails.
// Replacing a mismatched file is atomic and never restarts a live supervisor.
func (c *Client) DeployRunner(ctx context.Context, target config.Target, version string, compressed []byte, size int, noninteractive bool) (result string, err error) {
    finish := c.Trace.stage("runner_verify")
    defer func() { finish(err) }()
    defer func() { err = fault.At(err, "runner_verify") }()
    if !versionPattern.MatchString(version) || version != wire.Version || len(compressed) == 0 || size <= 0 {
        return "", errors.New("BAD_RUNNER")
    }
    probe := `target="$HOME/.local/share/loaf/bin/` + version + `/loaf-runner"; if [ -f "$target" ]; then printf '%s' "$target"; fi`
    out, err := c.executeRead(ctx, target, probe, nil, noninteractive)
    if err != nil {
        return "", fault.At(err, "runner_probe")
    }
    request := runnerVersionRequest(version)
    remotePath := string(out)
    replace := remotePath != ""
    if replace {
        if !validRunnerPath(remotePath) {
            return "", errors.New("BAD_RUNNER_PATH")
        }
        err = c.verifyPackagedRunner(ctx, target, remotePath, request, noninteractive)
        if err == nil {
            return remotePath, nil
        }
        if err.Error() != "VERSION_MISMATCH" && err.Error() != "BAD_FORMAT" && err.Error() != "BAD_RESPONSE" {
            return "", err
        }
    }
    remotePath, err = c.uploadRunner(ctx, target, version, compressed, size, noninteractive, replace)
    if err == nil {
        err = c.verifyPackagedRunner(ctx, target, remotePath, request, noninteractive)
    }
    return remotePath, err
}

// Compatible historical peers may serve control requests, but deployment must
// still verify the exact packaged identity at its versioned executable path.
func (c *Client) verifyPackagedRunner(ctx context.Context, target config.Target, runner string, request wire.Request, batch bool) error {
    response, err := c.ControlResponse(ctx, target, runner, request, batch)
    if err == nil && response.Version != request.Version {
        return &RemoteError{Code: "VERSION_MISMATCH"}
    }
    return err
}

func (c *Client) uploadRunner(ctx context.Context, target config.Target, version string, compressed []byte, size int, noninteractive, replace bool) (result string, err error) {
    finish := c.Trace.stage("runner_upload")
    defer func() { finish(err) }()
    defer func() { err = fault.At(err, "runner_upload") }()
    publish := `if ! ln "$tmp" "$target"; then test -f "$target"; fi; rm "$tmp";`
    exists := `[ -e "$target" ]`
    if replace {
        exists = "false"
        publish = `mv -f "$tmp" "$target";`
    }
    command := func(probe, receive string) string {
        return `umask 077; set -eu
dir="$HOME/.local/share/loaf/bin/` + version + `"
mkdir -p "$dir"
target="$dir/loaf-runner"
if ` + exists + `; then
    cat >/dev/null
else
    ` + probe + `
    tmp=$(mktemp "$dir/.upload.XXXXXX")
    trap 'rm -f "$tmp"' EXIT HUP INT TERM
    ` + receive + ` >"$tmp"
    test "$(wc -c <"$tmp")" -eq ` + strconv.Itoa(size) + `
    chmod 700 "$tmp"
    ` + publish + `
    trap - EXIT HUP INT TERM
fi
printf '%s' "$target"`
    }

    // An explicit no-op response is the only reason to retry uncompressed.
    // A decompression or transport failure cannot establish the remote outcome.
    const noGzip = "loaf-runner:no-gzip"
    const probe = `if ! command -v gzip >/dev/null 2>&1; then printf '%s' '` + noGzip + `'; exit 0; fi`
    out, err := c.Execute(ctx, target, command(probe, "gzip -dc"), bytes.NewReader(compressed), noninteractive)
    if err == nil && string(out) == noGzip {
        reader, unpackErr := gzip.NewReader(bytes.NewReader(compressed))
        if unpackErr != nil {
            return "", unpackErr
        }
        defer reader.Close()
        raw, unpackErr := io.ReadAll(reader)
        if unpackErr != nil {
            return "", unpackErr
        }
        out, err = c.Execute(ctx, target, command("", "cat"), bytes.NewReader(raw), noninteractive)
    }
    if err != nil {
        return "", err
    }
    remotePath := string(out)
    if !validRunnerPath(remotePath) {
        return "", errors.New("BAD_RUNNER_PATH")
    }
    return remotePath, nil
}

// Control transports one JSON request without interpolating its fields into Shell.
func (c *Client) Control(ctx context.Context, target config.Target, runner string, request wire.Request, noninteractive bool) (record *wire.RunRecord, err error) {
    response, err := c.ControlResponse(ctx, target, runner, request, noninteractive)
    return response.Record, err
}

// ControlResponse retains all structured partial results from a finite request.
func (c *Client) ControlResponse(ctx context.Context, target config.Target, runner string, request wire.Request, noninteractive bool) (wire.Response, error) {
    return c.controlResponse(ctx, target, Quote(runner), request, noninteractive)
}

func (c *Client) controlResponse(ctx context.Context, target config.Target, command string, request wire.Request, noninteractive bool) (response wire.Response, err error) {
    stage := request.Action
    if stage == "version" {
        stage = "runner_verify"
    }
    finish := c.Trace.stage(stage)
    defer func() { finish(err) }()
    defer func() { err = fault.At(err, stage) }()
    if !wire.CompatibleVersion(wire.Version, request.Version) {
        return response, &RemoteError{Code: "VERSION_MISMATCH", version: &request.Version}
    }
    data, err := json.Marshal(request)
    if err != nil {
        return response, err
    }
    var out []byte
    var sshErr error
    if readOnlyControl(request) {
        out, sshErr = c.executeRead(ctx, target, command, data, noninteractive)
    } else {
        out, sshErr = c.Execute(ctx, target, command, bytes.NewReader(data), noninteractive)
    }
    if err := json.Unmarshal(out, &response); err != nil {
        if sshErr != nil {
            return wire.Response{}, sshErr
        }
        return wire.Response{}, errBadResponse
    }
    if response.FormatVersion != wire.FormatVersion {
        return wire.Response{}, &RemoteError{Code: "BAD_FORMAT"}
    }
    if !wire.CompatibleVersion(wire.Version, response.Version) {
        return wire.Response{}, &RemoteError{Code: "VERSION_MISMATCH", version: &response.Version}
    }
    if !response.OK {
        if response.Error == nil {
            return response, errBadResponse
        }
        return response, &RemoteError{Code: response.Error.Code, Path: response.Error.Path}
    }
    if sshErr != nil {
        return response, sshErr
    }
    return response, nil
}

func readOnlyControl(request wire.Request) bool {
    switch request.Action {
    case "version", "status", "status-batch", "observe", "inventory", "outputs", wire.ActionCheckShutdown, wire.ActionCheckIdle:
        return true
    case "queue":
        if request.Queue != nil {
            switch request.Queue.Action {
            case "list", "show", "status", wire.QueueActionListRuns:
                return true
            }
        }
    }
    return false
}
