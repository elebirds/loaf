package ssh

import (
    "context"
    "errors"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/wire"
)

// Clean sends one destructive request to the separately deployed current helper.
// A transport failure is not proof that deletion failed or completed.
func (c *Client) Clean(ctx context.Context, target config.Target, runner string, req wire.Request, batch bool) (*wire.CleanupReceipt, error) {
    req.Action = "clean"
    response, err := c.ControlResponse(ctx, target, runner, req, batch)
    var remote *RemoteError
    if errors.As(err, &remote) && remote.version != nil {
        err = cleanVersionError(*remote.version)
    }
    if err == nil && response.Cleanup == nil {
        err = errBadResponse
    }
    return response.Cleanup, fault.At(err, req.Action)
}

func cleanVersionError(actual string) *fault.Error {
    f := fault.New("VERSION_MISMATCH", "runner_version_mismatch", map[string]any{"Expected": wire.Version, "Actual": actual})
    f.Hint = "runner_version_hint"
    return f
}
