package ssh

import (
    "context"
    "errors"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/wire"
)

// ExistingRunner verifies only the saved current executable, without uploading.
func (c *Client) ExistingRunner(ctx context.Context, target config.Target, runner string, batch bool) error {
    if runner == "" {
        return runnerRequired(nil)
    }
    cmd := `target=` + Quote(runner) + `; if [ -f "$target" ] && [ -x "$target" ]; then exec "$target"; fi`
    _, err := c.controlResponse(ctx, target, cmd, runnerVersionRequest(wire.Version), batch)
    if errors.Is(err, errBadResponse) {
        return runnerRequired(err)
    }
    var remote *RemoteError
    if errors.As(err, &remote) {
        if remote.Code == "VERSION_MISMATCH" || remote.Code == "BAD_FORMAT" {
            failure := pullFailure(remote.Code, err, "")
            failure.Hint = "outputs_prepare_hint"
            return failure
        }
        return runnerRequired(err)
    }
    return err
}

func runnerRequired(cause error) error {
    f := fault.Wrap("RUNNER_REQUIRED", "outputs_runner_required", cause)
    f.Hint = "outputs_prepare_hint"
    return f
}

// Inventory requests bounded metadata from an already verified helper.
func (c *Client) Inventory(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (result wire.OutputInventory, err error) {
    req.Action = "inventory"
    response, err := c.ControlResponse(ctx, target, runner, req, batch)
    if response.Inventory != nil {
        result = *response.Inventory
    } else if err == nil {
        err = errBadResponse
    }
    return result, outputControlFault(err, req.Action)
}
