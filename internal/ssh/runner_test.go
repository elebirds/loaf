//go:build !windows

package ssh

import (
    "bytes"
    "compress/gzip"
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "os"
    "os/exec"
    "path/filepath"
    "testing"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/wire"
)

func gzipRunner(t *testing.T, raw []byte) []byte {
    t.Helper()
    var out bytes.Buffer
    writer := gzip.NewWriter(&out)
    if _, err := writer.Write(raw); err != nil {
        t.Fatal(err)
    }
    if err := writer.Close(); err != nil {
        t.Fatal(err)
    }
    return out.Bytes()
}

func TestUploadRunnerGzipAndFallback(t *testing.T) {
    raw := bytes.Repeat([]byte("runner executable"), 1<<12)
    compressed := gzipRunner(t, raw)
    for _, tc := range []struct {
        name     string
        hasGzip  bool
        size     int
        wantFail bool
    }{
        {"gzip", true, len(raw), false},
        {"without_gzip", false, len(raw), false},
        {"wrong_size", true, len(raw) + 1, true},
    } {
        t.Run(tc.name, func(t *testing.T) {
            home, remoteBin := t.TempDir(), t.TempDir()
            t.Setenv("HOME", home)
            tools := []string{"mkdir", "mktemp", "wc", "chmod", "ln", "rm", "cat"}
            if tc.hasGzip {
                tools = append(tools, "gzip")
            }
            for _, name := range tools {
                path, err := exec.LookPath(name)
                if err != nil {
                    t.Fatal(err)
                }
                if err := os.Symlink(path, filepath.Join(remoteBin, name)); err != nil {
                    t.Fatal(err)
                }
            }
            fake := filepath.Join(t.TempDir(), "ssh")
            script := `#!/bin/sh
set -eu
for argument do command=$argument; done
input="$HOME/first"
if [ -e "$input" ]; then input="$HOME/fallback"; fi
cat >"$input"
PATH=` + Quote(remoteBin) + ` exec /bin/sh -c "$command" <"$input"
`
            if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
                t.Fatal(err)
            }
            client := &Client{Binary: fake}
            got, err := client.uploadRunner(t.Context(), config.Target{Destination: "fixture"}, wire.Version, compressed, tc.size, true, false)
            dir := filepath.Join(home, ".local/share/loaf/bin", wire.Version)
            target := filepath.Join(dir, "loaf-runner")
            if data, err := os.ReadFile(filepath.Join(home, "first")); err != nil || !bytes.Equal(data, compressed) {
                t.Fatal("first upload did not send the packaged gzip stream", err)
            }
            fallback, readErr := os.ReadFile(filepath.Join(home, "fallback"))
            if tc.hasGzip {
                if !os.IsNotExist(readErr) {
                    t.Fatal("retried upload even though gzip was available", readErr)
                }
            } else if readErr != nil || !bytes.Equal(fallback, raw) {
                t.Fatal("missing gzip did not trigger a raw upload", readErr)
            }
            if tc.wantFail {
                if err == nil {
                    t.Fatal("accepted a runner with the wrong byte count")
                }
                if _, err := os.Stat(target); !os.IsNotExist(err) {
                    t.Fatal("published a runner with the wrong byte count", err)
                }
                if files, err := filepath.Glob(filepath.Join(dir, ".upload.*")); err != nil || len(files) != 0 {
                    t.Fatal("upload temporary file leaked", files, err)
                }
                return
            }
            if err != nil || got != target {
                t.Fatal(got, err)
            }
            if data, err := os.ReadFile(got); err != nil || !bytes.Equal(data, raw) {
                t.Fatal("installed bytes do not match the runner", err)
            }
            if info, err := os.Stat(got); err != nil || info.Mode().Perm() != 0700 {
                t.Fatal("runner is not a private executable", info, err)
            }
        })
    }
}

func TestInterruptedUploadDoesNotPublishRunner(t *testing.T) {
    home := t.TempDir()
    t.Setenv("HOME", home)
    fake := filepath.Join(t.TempDir(), "ssh")
    // Forward only eight bytes to the real remote upload script, then close input.
    script := []byte("#!/bin/sh\nfor argument do command=$argument; done\nhead -c 8 | /bin/sh -c \"$command\"\n")
    if err := os.WriteFile(fake, script, 0700); err != nil {
        t.Fatal(err)
    }
    c := &Client{Binary: fake}
    raw := bytes.Repeat([]byte("x"), 1<<16)
    _, err := c.DeployRunner(context.Background(), config.Target{Destination: "fixture"}, wire.Version, gzipRunner(t, raw), len(raw), true)
    if err == nil {
        t.Fatal("partial upload accepted")
    }
    dir := filepath.Join(home, ".local/share/loaf/bin", wire.Version)
    if _, err := os.Stat(filepath.Join(dir, "loaf-runner")); !os.IsNotExist(err) {
        t.Fatal("published incomplete executable", err)
    }
    remaining, err := filepath.Glob(filepath.Join(dir, ".upload.*"))
    if err != nil || len(remaining) != 0 {
        t.Fatal("upload temporary file leaked", remaining, err)
    }
}

func TestRunnerVersionMismatchUpdatesAtomically(t *testing.T) {
    home := t.TempDir()
    t.Setenv("HOME", home)
    fake := filepath.Join(t.TempDir(), "ssh")
    if err := os.WriteFile(fake, []byte("#!/bin/sh\nfor argument do command=$argument; done\nexec /bin/sh -c \"$command\"\n"), 0700); err != nil {
        t.Fatal(err)
    }
    target := filepath.Join(home, ".local/share/loaf/bin", wire.Version, "loaf-runner")
    if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
        t.Fatal(err)
    }
    runner := func(version string) []byte {
        response, err := json.Marshal(wire.Response{FormatVersion: wire.FormatVersion, Version: version, OK: true})
        if err != nil {
            t.Fatal(err)
        }
        return []byte(fmt.Sprintf("#!/bin/sh\ncat >/dev/null\nprintf '%%s' %s\n", Quote(string(response))))
    }
    old := runner("mismatched-version")
    if err := os.WriteFile(target, old, 0700); err != nil {
        t.Fatal(err)
    }
    // A process already using the previous inode must not see it overwritten.
    opened, err := os.Open(target)
    if err != nil {
        t.Fatal(err)
    }
    defer opened.Close()
    current := runner(wire.Version)
    compressed := gzipRunner(t, current)
    client := &Client{Binary: fake}
    got, err := client.DeployRunner(context.Background(), config.Target{Destination: "fixture"}, wire.Version, compressed, len(current), true)
    data, readErr := os.ReadFile(target)
    retained := make([]byte, len(old))
    n, retainedErr := opened.Read(retained)
    if err != nil || got != target || readErr != nil || !bytes.Equal(data, current) || retainedErr != nil || n != len(old) || !bytes.Equal(retained, old) {
        t.Fatal(got, err, string(data), readErr, string(retained), retainedErr)
    }
    // A matching executable is left alone, not republished on every query.
    candidate := append(append([]byte(nil), current...), []byte("# unnecessary replacement\n")...)
    if _, err := client.DeployRunner(context.Background(), config.Target{Destination: "fixture"}, wire.Version, gzipRunner(t, candidate), len(candidate), true); err != nil {
        t.Fatal(err)
    }
    if data, err := os.ReadFile(target); err != nil || !bytes.Equal(data, current) {
        t.Fatal("matching runner was replaced", string(data), err)
    }
    // An incompatible version handshake is replaced, never adapted in place.
    invalid := []byte("#!/bin/sh\ncat >/dev/null\nprintf '%s' '{\"format_version\":99,\"version\":\"different\",\"ok\":true}'\n")
    if err := os.WriteFile(target, invalid, 0700); err != nil {
        t.Fatal(err)
    }
    if _, err := client.DeployRunner(context.Background(), config.Target{Destination: "fixture"}, wire.Version, compressed, len(current), true); err != nil {
        t.Fatal("incompatible handshake was not replaced", err)
    }
}

func TestControlRejectsDifferentClientVersionBeforeSSH(t *testing.T) {
    _, err := (&Client{Binary: "not-installed"}).Control(context.Background(), config.Target{}, "/runner", wire.Request{Version: "another-version"}, true)
    if err == nil || err.Error() != "VERSION_MISMATCH" {
        t.Fatal(err)
    }
}

func TestCompatibleControlPeerIsNotThePackagedArtifact(t *testing.T) {
    original := wire.Version
    defer func() { wire.Version = original }()
    wire.Version = "v1.1.0"
    response, err := json.Marshal(wire.Response{FormatVersion: wire.FormatVersion, Version: "v1.0.0", OK: true})
    if err != nil {
        t.Fatal(err)
    }
    fake := filepath.Join(t.TempDir(), "ssh")
    if err := os.WriteFile(fake, []byte(fmt.Sprintf("#!/bin/sh\ncat >/dev/null\nprintf '%%s' %s\n", Quote(string(response)))), 0700); err != nil {
        t.Fatal(err)
    }
    client := &Client{Binary: fake}
    request := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Action: "version"}
    if response, err := client.ControlResponse(context.Background(), config.Target{Destination: "fixture"}, "/runner", request, true); err != nil || response.Version != "v1.0.0" {
        t.Fatal("compatible peer cannot serve control requests", response, err)
    }
    if err := client.verifyPackagedRunner(context.Background(), config.Target{Destination: "fixture"}, "/runner", request, true); err == nil || err.Error() != "VERSION_MISMATCH" {
        t.Fatal("wrong packaged identity accepted", err)
    }
}

func TestExistingRunnerChecksPathAndVersionInOneRequest(t *testing.T) {
    dir := t.TempDir()
    fake, calls := filepath.Join(dir, "ssh"), filepath.Join(dir, "calls")
    script := "#!/bin/sh\necho call >>" + Quote(calls) + "\nfor arg do cmd=$arg; done\nexec /bin/sh -c \"$cmd\"\n"
    if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
        t.Fatal(err)
    }
    client := &Client{Binary: fake}
    request, err := json.Marshal(runnerVersionRequest(wire.Version))
    if err != nil {
        t.Fatal(err)
    }
    for _, tc := range []struct {
        name, version, code string
        format              int
    }{
        {"missing", "", "RUNNER_REQUIRED", 0},
        {"directory", "", "RUNNER_REQUIRED", 0},
        {"nonexecutable", wire.Version, "RUNNER_REQUIRED", wire.FormatVersion},
        {"matching", wire.Version, "", wire.FormatVersion},
        {"wrong version", "fixture-incompatible", "VERSION_MISMATCH", wire.FormatVersion},
        {"wrong format", wire.Version, "BAD_FORMAT", 99},
    } {
        t.Run(tc.name, func(t *testing.T) {
            runner := filepath.Join(t.TempDir(), "saved runner's path")
            switch tc.name {
            case "directory":
                if err := os.Mkdir(runner, 0700); err != nil {
                    t.Fatal(err)
                }
            case "missing":
            default:
                response, err := json.Marshal(wire.Response{FormatVersion: tc.format, Version: tc.version, OK: true})
                if err != nil {
                    t.Fatal(err)
                }
                mode := os.FileMode(0700)
                if tc.name == "nonexecutable" {
                    mode = 0600
                }
                script := fmt.Sprintf("#!/bin/sh\ntest \"$(cat)\" = %s || exit 2\nprintf '%%s' %s\n", Quote(string(request)), Quote(string(response)))
                if err := os.WriteFile(runner, []byte(script), mode); err != nil {
                    t.Fatal(err)
                }
            }
            err := client.ExistingRunner(t.Context(), config.Target{Destination: "fixture"}, runner, true)
            if tc.code == "" {
                if err != nil {
                    t.Fatal(err)
                }
            } else {
                var failure *fault.Error
                if !errors.As(err, &failure) || failure.Code != tc.code {
                    t.Fatalf("want %s, got %v", tc.code, err)
                }
            }
            if data, err := os.ReadFile(calls); err != nil || string(data) != "call\n" {
                t.Fatalf("runner verification SSH requests: %q %v", data, err)
            }
            if err := os.Remove(calls); err != nil {
                t.Fatal(err)
            }
        })
    }
}
