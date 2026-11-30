package ssh

import (
    "context"
    "errors"
    "strings"

    "github.com/elebirds/loaf/internal/fault"
)

// FailureKind classifies evidence present in an error. It never attributes an
// ambiguous transport failure to a gateway, ISP or local network.
func FailureKind(err error) string {
    if err == nil {
        return ""
    }
    if errors.Is(err, context.Canceled) {
        return "canceled"
    }
    if errors.Is(err, context.DeadlineExceeded) {
        return "observation_timeout"
    }
    var connection *classifiedConnectionFailure
    if errors.As(err, &connection) {
        return connection.kind
    }
    // Application wrappers retain the transport evidence in their cause.
    if inner := errors.Unwrap(err); inner != nil {
        kind := FailureKind(inner)
        if kind != "operation_failed" {
            return kind
        }
    }
    var f *fault.Error
    if errors.As(err, &f) {
        if detail, ok := f.Params["Detail"].(string); ok && detail != "" {
            if kind, _ := diagnosticKind(strings.ToLower(detail)); kind != "ssh_transport" {
                return kind
            }
        }
        var scoped *scopedTransportError
        if errors.As(err, &scoped) && scoped.disconnected() {
            return "private_master_exit"
        }
        switch f.Code {
        case "CLOUD_FAILED":
            if f.Params["ProviderCode"] == "TRANSPORT" || f.Params["HTTPStatus"] == 429 || f.Params["HTTPStatus"] == 502 || f.Params["HTTPStatus"] == 503 || f.Params["HTTPStatus"] == 504 {
                return "cloud_transport"
            }
            return "cloud_api"
        case "SSH_FAILED", "PULL_FAILED":
            return "ssh_transport"
        case "CHECK_FAILED":
            return "remote_prerequisite"
        case "BUILD_REQUIRED", "RUNNER_REQUIRED", "VERSION_MISMATCH":
            return "runner"
        case "BAD_CONFIG":
            return "configuration"
        }
    }
    return "operation_failed"
}
