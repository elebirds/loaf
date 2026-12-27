package ssh

import (
    "bytes"
    "context"
    "errors"
    "os"
    "os/exec"
    "path/filepath"
    "reflect"
    "runtime"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
)

func TestForegroundCommandPreservesArgumentsAndHome(t *testing.T) {
    if runtime.GOOS == "windows" {
        t.Skip("executes the remote POSIX shell; covered on Linux and by SSH integration")
    }
    home := t.TempDir()
    directory := filepath.Join(home, "work 中文 ' quote")
    if err := os.Mkdir(directory, 0700); err != nil {
        t.Fatal(err)
    }
    for _, cwd := range []string{"", "~", directory, "~/work 中文 ' quote", "work 中文 ' quote"} {
        args := []string{"/bin/sh", "-c", `printf '%s\000' "$PWD" "$@"`, "argument-zero", "a b", "quote'and\"double", "$(touch no);echo no", "--json", "", "line\nnext", "中文"}
        command, _, err := foregroundCommand(ExecInput{Args: args, CWD: cwd})
        if err != nil {
            t.Fatal(err)
        }
        cmd := exec.Command("/bin/sh", "-c", command)
        cmd.Env = append(os.Environ(), "HOME="+home, "CDPATH=/")
        cmd.Dir = "/"
        data, err := cmd.Output()
        if err != nil {
            t.Fatalf("cwd %q: %v", cwd, err)
        }
        wantDir := directory
        if cwd == "" || cwd == "~" {
            wantDir = home
        }
        // macOS resolves /var through /private/var when entering the directory.
        wantDir, err = filepath.EvalSymlinks(wantDir)
        if err != nil {
            t.Fatal(err)
        }
        want := append([]string{wantDir}, args[4:]...)
        got := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
        got[0], err = filepath.EvalSymlinks(got[0])
        if err != nil {
            t.Fatal(err)
        }
        if !reflect.DeepEqual(got, want) {
            t.Fatalf("cwd %q: %q, want %q", cwd, got, want)
        }
    }
    for _, tc := range []struct {
        args []string
        cwd  string
    }{{nil, ""}, {[]string{""}, ""}, {[]string{"printf", "a\x00b"}, ""}, {[]string{"pwd"}, "a\x00b"}} {
        if _, _, err := foregroundCommand(ExecInput{Args: tc.args, CWD: tc.cwd}); err == nil {
            t.Fatal("invalid command accepted", tc)
        }
    }
}

func TestProjectShellRejectsReplacedDirectoriesAndMarkers(t *testing.T) {
    if runtime.GOOS == "windows" {
        t.Skip("requires the remote POSIX shell")
    }
    for _, rel := range []string{"vision", ".loaf", ".loaf/vision", ".loaf/vision/checkout"} {
        t.Run(rel, func(t *testing.T) {
            base := t.TempDir()
            name := filepath.Join(base, rel)
            if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
                t.Fatal(err)
            }
            command, marker, err := foregroundCommand(ExecInput{
                CWD: filepath.Join(base, "vision"), ProjectID: "project", Args: []string{"pwd"},
            })
            if err != nil {
                t.Fatal(err)
            }
            reject := func() {
                t.Helper()
                out, err := exec.Command("/bin/sh", "-c", command).CombinedOutput()
                var exit *exec.ExitError
                if !errors.As(err, &exit) || exit.ExitCode() != 125 || string(out) != marker+"UNSAFE_PATH\n" {
                    t.Fatal(err, string(out))
                }
            }
            if rel != "vision" {
                if err := os.Mkdir(filepath.Join(base, "vision"), 0700); err != nil {
                    t.Fatal(err)
                }
                reject()
            }
            if err := os.Symlink(filepath.Join(base, "missing"), name); err != nil {
                t.Fatal(err)
            }
            reject()
            if err := os.Remove(name); err != nil {
                t.Fatal(err)
            }
            if filepath.Base(name) == "checkout" {
                err = os.Mkdir(name, 0700)
            } else {
                err = os.WriteFile(name, nil, 0600)
            }
            if err != nil {
                t.Fatal(err)
            }
            reject()
        })
    }
}

func TestExecInheritsRemotePath(t *testing.T) {
    if runtime.GOOS == "windows" {
        t.Skip("executes the remote POSIX shell; covered on Linux and by SSH integration")
    }
    home := t.TempDir()
    for _, dir := range []string{".local/bin", "miniconda3/bin", "anaconda3/bin"} {
        if err := os.MkdirAll(filepath.Join(home, dir), 0700); err != nil {
            t.Fatal(err)
        }
    }
    basePath := "/custom/bin:/usr/bin:/bin"
    args := []string{"/bin/sh", "-c", `printf '%s|%s|%s|%s' "$PATH" "$directory" "${_loaf_dir-unset}" "${_loaf_proj-unset}"`}
    command, _, err := foregroundCommand(ExecInput{Args: args, CWD: "~"})
    if err != nil {
        t.Fatal(err)
    }
    cmd := exec.Command("/bin/sh", "-c", command)
    cmd.Env = []string{"HOME=" + home, "PATH=" + basePath, "directory=user-value"}
    out, err := cmd.Output()
    if err != nil {
        t.Fatal(err)
    }
    if string(out) != basePath+"|user-value|unset|unset" {
        t.Fatalf("exec changed remote environment: %q", out)
    }
}

func TestInteractiveCloudUsesAskpassWithoutLeakingSecret(t *testing.T) {
    if runtime.GOOS == "windows" {
        t.Skip("POSIX fake ssh helper")
    }
    secret := "cloud-secret-9988"
    captured := filepath.Join(t.TempDir(), "askpass-result")
    fakeSSH := filepath.Join(t.TempDir(), "ssh")
    // Verify SSH_ASKPASS_REQUIRE=force and SSH_ASKPASS are preserved for cloud Interactive(),
    // and that the askpass socket is live (checked by connecting directly via Python/nc or verifying env).
    script := `#!/bin/sh
set -eu
if [ "${SSH_ASKPASS_REQUIRE-}" != "force" ]; then
    echo "expected SSH_ASKPASS_REQUIRE=force, got ${SSH_ASKPASS_REQUIRE-}" >&2
    exit 1
fi
if [ -z "${SSH_ASKPASS-}" ] || [ ! -x "$SSH_ASKPASS" ]; then
    echo "missing executable SSH_ASKPASS" >&2
    exit 1
fi
if [ -z "${LOAF_ASKPASS_SOCKET-}" ] || [ ! -S "$LOAF_ASKPASS_SOCKET" ]; then
    echo "missing live LOAF_ASKPASS_SOCKET" >&2
    exit 1
fi
printf '%s|%s\n' "$SSH_ASKPASS_REQUIRE" "$LOAF_ASKPASS_SOCKET" > ` + Quote(captured) + `
printf 'connected\n'
`
    if err := os.WriteFile(fakeSSH, []byte(script), 0700); err != nil {
        t.Fatal(err)
    }
    target := config.Target{Cloud: &cloud.Binding{
        Ref:      cloud.Ref{Provider: "autodl", Product: "pro", Account: "demo", ID: "inst-1"},
        Settings: cloud.Account{Provider: "autodl", DefaultProduct: "pro", Credential: cloud.CredentialRef{Mode: "developer", Env: "TEST_CLOUD_TOKEN"}},
    }}
    client := &Client{
        Binary: fakeSSH,
        Resolve: func(_ context.Context, _ config.Target) (config.Target, string, error) {
            return config.Target{Destination: "root@cloud.example.com", Args: []string{"-p", "2222"}}, secret, nil
        },
    }
    var stdout, stderr bytes.Buffer
    if err := client.Interactive(context.Background(), target, ExecInput{}, strings.NewReader(""), &stdout, &stderr); err != nil {
        t.Fatalf("Interactive failed: %v stderr=%q", err, stderr.String())
    }
    if stdout.String() != "connected\n" || stderr.Len() != 0 {
        t.Fatalf("unexpected streams: stdout=%q stderr=%q", stdout.String(), stderr.String())
    }
    if strings.Contains(stdout.String(), secret) || strings.Contains(stderr.String(), secret) {
        t.Fatal("secret leaked to stdout/stderr")
    }
    data, err := os.ReadFile(captured)
    if err != nil || !strings.HasPrefix(string(data), "force|") {
        t.Fatalf("askpass env not preserved: %q %v", string(data), err)
    }
    sock := strings.TrimSpace(strings.SplitN(string(data), "|", 2)[1])
    if _, err := os.Stat(sock); !os.IsNotExist(err) {
        t.Fatalf("askpass socket not cleaned up after Interactive exited: %v", err)
    }
}

func TestForegroundExitConfirmation(t *testing.T) {
    for _, tc := range []struct {
        status, code int
        want         string
    }{{0, 0, ""}, {7, 7, "EXEC_FAILED"}, {254, 254, "EXEC_FAILED"}, {255, 0, "EXEC_UNCONFIRMED"}} {
        binary := fixtureProcess(t, processFixture{Stdout: "out", Stderr: "err", Exit: tc.status})
        var stdout, stderr bytes.Buffer
        result, err := (&Client{Binary: binary}).Exec(context.Background(), config.Target{Destination: "host"}, ExecInput{Args: []string{"true"}, Batch: true}, nil, &stdout, &stderr)
        var f *fault.Error
        if tc.want == "" && err != nil || tc.want != "" && (!errors.As(err, &f) || f.Code != tc.want) {
            t.Fatalf("%d: %+v %v", tc.status, result, err)
        }
        if stdout.String() != "out" || stderr.String() != "err" {
            t.Fatal("streams were not preserved")
        }
        if tc.status == 255 {
            if result.Status != "unconfirmed" || result.ExitCode != nil {
                t.Fatal(result)
            }
        } else if result.ExitCode == nil || *result.ExitCode != tc.code {
            t.Fatal(result)
        }
    }
    result, err := (&Client{Binary: filepath.Join(t.TempDir(), "missing")}).Exec(context.Background(), config.Target{Destination: "host"}, ExecInput{Args: []string{"true"}}, nil, nil, nil)
    var f *fault.Error
    if result.Status != "not_started" || !errors.As(err, &f) || f.Code != "SSH_FAILED" {
        t.Fatal(result, err)
    }
}

func TestForwardNeverUsesPersistentControlConnection(t *testing.T) {
    args := forwardArguments(config.Target{Destination: "gpu", Args: []string{"-F", "a spaced config", "-J", "jump"}}, 16006, 6006, true)
    for _, option := range []string{"ControlMaster=no", "ControlPath=none", "ControlPersist=no", "ForkAfterAuthentication=no", "ExitOnForwardFailure=yes", "BatchMode=yes", "StrictHostKeyChecking=yes"} {
        if !containsArgument(args, option) {
            t.Fatal("missing option", option, args)
        }
    }
    if !containsArgument(args, "127.0.0.1:16006:127.0.0.1:6006") || !containsArgument(args, "a spaced config") || !containsArgument(args, "jump") {
        t.Fatal(args)
    }
    if strings.Contains(strings.Join(args, " "), "-f ") || strings.Contains(strings.Join(args, " "), "-O ") {
        t.Fatal("forward must not detach or control another session", args)
    }
}

func containsArgument(args []string, value string) bool {
    for _, arg := range args {
        if arg == value {
            return true
        }
    }
    return false
}
