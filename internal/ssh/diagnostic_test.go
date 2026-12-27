package ssh

import (
    "bytes"
    "context"
    "errors"
    "io"
    "os"
    "path/filepath"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
)

func TestExecConnectionClassificationIsBoundedPrivateAndNeverReplayed(t *testing.T) {
    for _, tc := range []struct {
        message, kind, reason string
        retry                 bool
    }{
        {"Host key verification failed", "host_trust", "host_key_unknown", false},
        {"REMOTE HOST IDENTIFICATION HAS CHANGED", "host_trust", "host_key_changed", false},
        {"Permission denied (publickey,password)", "authentication", "authentication", false},
        {"Connection refused", "connection_refused", "connection_refused", true},
        {"Operation timed out", "connection_timeout", "connection_timeout", true},
    } {
        dir := t.TempDir()
        count := filepath.Join(dir, "calls")
        binary := fixtureProcess(t, processFixture{Count: count, Stderr: tc.message + " private-endpoint secret-marker", Exit: 255})
        result, err := (&Client{Binary: binary}).Exec(context.Background(), config.Target{Destination: "fixture"}, ExecInput{Args: []string{"/bin/true"}, Batch: true}, nil, io.Discard, io.Discard)
        wrapped := fault.Wrap("CLOUD_NOT_READY", "cloud_not_ready", err)
        if result.Status != "unconfirmed" || FailureKind(wrapped) != tc.kind || FailureReason(wrapped) != tc.reason || RetryableConnection(wrapped) != tc.retry {
            t.Fatal(result, wrapped, FailureKind(wrapped))
        }
        if strings.Contains(err.Error(), "secret-marker") {
            t.Fatal("diagnostic escaped", err)
        }
        calls, _ := os.ReadFile(count)
        if string(calls) != "call\n" {
            t.Fatal("foreground command replayed", string(calls))
        }
    }
    w := &diagnosticWriter{}
    _, _ = w.Write([]byte(strings.Repeat("x", 32000)))
    if len(w.data) != 8192 {
        t.Fatal(len(w.data))
    }
}

func TestForegroundExecPreservesExplicitNativeHostTrust(t *testing.T) {
    output := filepath.Join(t.TempDir(), "args")
    file := fixtureProcess(t, processFixture{Arguments: output})
    client := &Client{Binary: file}
    _, err := client.Exec(context.Background(), config.Target{Destination: "fixture", Args: []string{"-o", "StrictHostKeyChecking=ask"}}, ExecInput{Args: []string{"/bin/true"}}, nil, io.Discard, io.Discard)
    args, _ := os.ReadFile(output)
    if err != nil || !strings.Contains(string(args), "StrictHostKeyChecking=ask") || strings.Contains(string(args), "PreferredAuthentications=none") {
        t.Fatal(err, string(args))
    }
}

func TestNativeConnectionClassificationPreservesStreamsAndSingleCall(t *testing.T) {
    for _, operation := range []string{"ssh", "forward"} {
        for _, tc := range []struct{ diagnostic, kind, reason string }{
            {"Host key verification failed", "host_trust", "host_key_unknown"},
            {"REMOTE HOST IDENTIFICATION HAS CHANGED", "host_trust", "host_key_changed"},
            {"Permission denied", "authentication", "authentication"},
            {"Bad configuration option", "configuration", "configuration"},
            {"Connection refused", "connection_refused", "connection_refused"},
            {"Operation timed out", "connection_timeout", "connection_timeout"},
            {"Connection closed", "connection_closed", "connection_closed"},
        } {
            t.Run(operation+"/"+tc.reason, func(t *testing.T) {
                dir := t.TempDir()
                count := filepath.Join(dir, "count")
                message := tc.diagnostic + " private-endpoint secret-marker\n"
                binary := fixtureProcess(t, processFixture{Stderr: message, Exit: 255, Count: count})
                client := &Client{Binary: binary}
                var native bytes.Buffer
                var err error
                if operation == "ssh" {
                    err = client.Interactive(context.Background(), config.Target{Destination: "fixture"}, ExecInput{}, nil, nil, &native)
                } else {
                    err = client.Forward(context.Background(), config.Target{Destination: "fixture"}, 16006, 6006, true, &native)
                }
                var problem *fault.Error
                if !errors.As(err, &problem) || problem.Code != "SSH_FAILED" || FailureKind(err) != tc.kind || FailureReason(err) != tc.reason {
                    t.Errorf("%v: kind=%s reason=%s", err, FailureKind(err), FailureReason(err))
                }
                if native.String() != message || strings.Contains(err.Error(), "secret-marker") {
                    t.Fatal("changed native stream or leaked captured diagnostics", native.String(), err)
                }
                calls, readErr := os.ReadFile(count)
                if readErr != nil || string(calls) != "call\n" {
                    t.Fatal("native operation replayed", string(calls), readErr)
                }
            })
        }
    }
}
