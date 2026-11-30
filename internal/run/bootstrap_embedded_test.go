//go:build loaf_embed

package run

import (
    "bytes"
    "compress/gzip"
    "context"
    "debug/elf"
    "errors"
    "io"
    "testing"

    "github.com/elebirds/loaf/internal/bundle"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/ssh"
)

type recordingDeployment struct {
    compressed []byte
    size       int
}

func (d *recordingDeployment) DeployRunner(_ context.Context, _ config.Target, _ string, compressed []byte, size int, _ bool) (string, error) {
    d.compressed, d.size = compressed, size
    return "/fixture/loaf-runner", nil
}

func TestBootstrapSendsPackagedGzipAndReportsUncompressedSize(t *testing.T) {
    for _, tc := range []struct {
        machine, arch string
        elfMachine    elf.Machine
    }{
        {"x86_64", "amd64", elf.EM_X86_64},
        {"aarch64", "arm64", elf.EM_AARCH64},
    } {
        t.Run(tc.arch, func(t *testing.T) {
            remote := &recordingDeployment{}
            info, err := (Bootstrap{Remote: remote}).Verify(t.Context(), config.Target{}, tc.machine, true)
            if err != nil {
                t.Fatal(err)
            }
            compressed, _, err := bundle.RunnerGzip(tc.arch)
            if err != nil {
                t.Fatal(err)
            }
            reader, err := gzip.NewReader(bytes.NewReader(compressed))
            if err != nil {
                t.Fatal(err)
            }
            defer reader.Close()
            raw, err := io.ReadAll(reader)
            if err != nil {
                t.Fatal(err)
            }
            binary, err := elf.NewFile(bytes.NewReader(raw))
            if err != nil || binary.Machine != tc.elfMachine {
                t.Fatalf("wrong ELF for %s: %v %v", tc.arch, binary, err)
            }
            binary.Close()
            if !bytes.HasPrefix(remote.compressed, []byte{0x1f, 0x8b}) || len(remote.compressed) >= len(raw) || remote.size != len(raw) || info.Bytes != len(raw) {
                t.Fatalf("sent %d compressed bytes, expected %d raw bytes (deploy=%d, report=%d)", len(remote.compressed), len(raw), remote.size, info.Bytes)
            }
        })
    }
}

type failingDeployment struct{ err error }

func (d failingDeployment) DeployRunner(context.Context, config.Target, string, []byte, int, bool) (string, error) {
    return "", d.err
}

func TestBootstrapRetainsOriginalCodeHintAndDiagnostic(t *testing.T) {
    for _, code := range []string{"SSH_FAILED", "CLOUD_FAILED", "CLOUD_AUTH_REQUIRED"} {
        t.Run(code, func(t *testing.T) {
            original := fault.New(code, "ssh_failed", map[string]any{"Detail": "Connection closed by fixture", "ProviderCode": "TRANSPORT"})
            original.Hint = "cloud_ssh_hint"
            _, err := (Bootstrap{Remote: failingDeployment{fault.At(original, "ssh_connect")}}).Verify(context.Background(), config.Target{}, "aarch64", true)
            var actual *fault.Error
            if !errors.As(err, &actual) || actual != original || fault.Stage(err) != "ssh_connect" || actual.Hint != original.Hint || actual.Params["Detail"] != original.Params["Detail"] {
                t.Fatal(err, actual)
            }
        })
    }
}

func TestBootstrapRetainsStructuredRunnerFailureCodes(t *testing.T) {
    for _, code := range []string{"VERSION_MISMATCH", "BAD_FORMAT", "BAD_RESPONSE"} {
        original := &ssh.RemoteError{Code: code}
        _, err := (Bootstrap{Remote: failingDeployment{original}}).Verify(context.Background(), config.Target{}, "aarch64", true)
        var actual *fault.Error
        if !errors.As(err, &actual) || actual.Code != code || !errors.Is(err, original) || fault.Stage(err) != "runner_verify" {
            t.Fatal(code, err, actual)
        }
    }
}
