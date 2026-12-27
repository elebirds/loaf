package ssh

import (
    "bytes"
    "errors"
    "io"
    "strings"

    "github.com/elebirds/loaf/internal/fault"
)

// diagnosticWriter retains a bounded private prefix for classification.
// A tagged runner rejection is rendered locally. Forward program bytes as-is.
type diagnosticWriter struct {
    out    io.Writer
    data   []byte
    marker string
}

func (w *diagnosticWriter) Write(p []byte) (int, error) {
    if left := 8192 - len(w.data); left > 0 {
        w.data = append(w.data, p[:min(left, len(p))]...)
    }
    if w.out == nil || w.marker != "" && bytes.HasPrefix(p, []byte(w.marker)) {
        return len(p), nil
    }
    return w.out.Write(p)
}

// A program can itself exit 125 and write arbitrary diagnostics. Only a
// rejection tagged for this invocation proves the program never started.
func (w *diagnosticWriter) workdirFailure(exit int, project bool) error {
    if w.marker == "" || exit != 125 {
        return nil
    }
    _, code, ok := strings.Cut(strings.TrimSpace(string(w.data)), w.marker)
    if !ok {
        return nil
    }
    message := "workdir_unavailable"
    switch code {
    case "OUTPUT_UNCONFIRMED":
        message = "path_unconfirmed"
    case "RUN_CLEANED":
        message = "clean_run_cleaned"
    case "CLEAN_UNCONFIRMED":
        message = "clean_unconfirmed"
    case "PROJECT_UNOWNED":
        message = "sync_unowned"
    case "PROJECT_MISMATCH":
        if project {
            message = "sync_mismatch"
        }
    case "UNSAFE_PATH":
        if project {
            message = "sync_unsafe"
        }
    case "BAD_FORMAT", "CLEAN_BUSY", "VERSION_MISMATCH", "RUN_NOT_FOUND":
    default:
        code = "WORKDIR_UNAVAILABLE"
    }
    return fault.New(code, message, nil)
}

type classifiedConnectionFailure struct {
    cause        error
    kind, reason string
}

func (e *classifiedConnectionFailure) Error() string { return e.cause.Error() }
func (e *classifiedConnectionFailure) Unwrap() error { return e.cause }

func classifyConnection(err error, diagnostic []byte) error {
    if err == nil {
        return nil
    }
    kind, reason := diagnosticKind(strings.ToLower(string(diagnostic)))
    return &classifiedConnectionFailure{cause: err, kind: kind, reason: reason}
}

func diagnosticKind(detail string) (string, string) {
    tests := []struct {
        kind, reason string
        patterns     []string
    }{
        {"host_trust", "host_key_changed", []string{"remote host identification has changed", "offending ", "host key has changed"}},
        {"host_trust", "host_key_unknown", []string{"host key verification failed", "no host key is known", "authenticity of host"}},
        {"authentication", "authentication", []string{"permission denied", "authentication failed", "too many authentication failures"}},
        {"configuration", "configuration", []string{"bad configuration", "bad owner or permissions", "bad configuration option"}},
        {"name_resolution", "name_resolution", []string{"could not resolve hostname", "name or service not known", "nodename nor servname"}},
        {"connection_refused", "connection_refused", []string{"connection refused"}},
        {"connection_timeout", "connection_timeout", []string{"connection timed out", "operation timed out"}},
        {"connection_reset", "connection_reset", []string{"connection reset"}},
        {"connection_closed", "connection_closed", []string{"connection closed", "broken pipe", "unexpected end of file"}},
    }
    for _, test := range tests {
        for _, pattern := range test.patterns {
            if strings.Contains(detail, pattern) {
                return test.kind, test.reason
            }
        }
    }
    return "ssh_transport", "unknown_transport"
}

func faultDiagnostic(problem *fault.Error) (kind, reason string) {
    // The receiver can reject ownership and close rsync's pipe. Its explicit
    // rejection is stronger evidence than the subsequent transport message.
    if problem.Code == "PROJECT_MISMATCH" {
        return "configuration", "configuration"
    }
    detail, _ := problem.Params["Detail"].(string)
    return diagnosticKind(strings.ToLower(detail))
}

// FailureReason refines safe connection classifications without exposing SSH text.
func FailureReason(err error) string {
    var failure *classifiedConnectionFailure
    if errors.As(err, &failure) {
        return failure.reason
    }
    // Check faults retain SSH evidence rather than a native diagnosticWriter.
    // Reuse the same classifier; expose only its safe reason.
    var problem *fault.Error
    if errors.As(err, &problem) {
        if _, reason := faultDiagnostic(problem); reason != "unknown_transport" {
            return reason
        }
    }
    return ""
}

// RetryableConnection permits re-observation by a fixed health probe, never
// automatic replay of a foreground command or cloud mutation.
func RetryableConnection(err error) bool {
    switch FailureKind(err) {
    case "connection_refused", "connection_timeout", "connection_reset", "connection_closed", "cloud_transport":
        return true
    }
    return false
}
