package ssh

import (
    "context"
    "testing"

    "github.com/elebirds/loaf/internal/fault"
)

func TestFailureKindsUseEvidenceWithoutAttributingNetworkOwnership(t *testing.T) {
    for _, tc := range []struct{ detail, kind, trustReason string }{
        {"Permission denied (publickey)", "authentication", ""},
        {"Host key verification failed private-endpoint", "host_trust", "host_key_unknown"},
        {"REMOTE HOST IDENTIFICATION HAS CHANGED private-endpoint", "host_trust", "host_key_changed"},
        {"Could not resolve hostname private-host", "name_resolution", ""},
        {"Connection refused", "connection_refused", ""},
        {"Operation timed out", "connection_timeout", ""},
        {"Connection reset by peer", "connection_reset", ""},
        {"Connection closed by unknown port", "connection_closed", ""},
        {"opaque failure", "ssh_transport", ""},
    } {
        err := fault.At(fault.New("SSH_FAILED", "ssh_failed", map[string]any{"Detail": tc.detail}), "preflight")
        if got := FailureKind(err); got != tc.kind || fault.Stage(err) != "preflight" {
            t.Errorf("%q: kind=%s stage=%s", tc.detail, got, fault.Stage(err))
        }
        if got := FailureReason(err); tc.trustReason != "" && got != tc.trustReason {
            t.Errorf("%q: reason=%s, want %s", tc.detail, got, tc.trustReason)
        }
    }
}

func TestFailureKindSeparatesLocalObservationBudgetFromConnectionTimeout(t *testing.T) {
    if got := FailureKind(context.DeadlineExceeded); got != "observation_timeout" {
        t.Fatal(got)
    }
}
