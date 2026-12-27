package integration

import (
    "bytes"
    "context"
    "encoding/base64"
    "encoding/json"
    "errors"
    "fmt"
    "io"
    "net"
    "os"
    "os/exec"
    "path"
    "path/filepath"
    "runtime"
    "strconv"
    "strings"
    "sync"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/ssh"
    "github.com/elebirds/loaf/internal/state/local"
)

func operationCLI(t *testing.T, project string, args ...string) *exec.Cmd {
    t.Helper()
    cmd := exec.Command(os.Getenv("LOAF_BIN"), args...)
    cmd.Dir = project
    cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+filepath.Join(project, "config"), "XDG_STATE_HOME="+filepath.Join(project, "state"), "LOAF_LANG=en")
    return cmd
}

func TestForegroundExecWorkflow(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh for isolated SSH tests")
    }
    f := newFixture(t)
    project := t.TempDir()
    if code, out := cli(t, project, "machine", "add", "machine", "--ssh", "ssh -F "+ssh.Quote(f.config)+" fixture", "--json"); code != 0 {
        t.Fatal(code, string(out))
    }
    // These operations need neither a selected project nor an uploaded runner.
    var stdout, stderr bytes.Buffer
    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    args := []string{"/bin/sh", "-c", `printf '%s\000' "$PWD" "$@"; cat; printf diagnostic >&2`, "argv-zero", "space 中文", "$(touch injected)", "'\"", "", "--json"}
    result, err := f.client.Exec(ctx, f.target, ssh.ExecInput{Args: args, Batch: true}, strings.NewReader("stdin-bytes"), &stdout, &stderr)
    want := "/home/researcher\x00" + strings.Join(args[4:], "\x00") + "\x00stdin-bytes"
    if err != nil || result.Status != "succeeded" || stdout.String() != want || stderr.String() != "diagnostic" {
        t.Fatal(result, err, stdout.String(), stderr.String())
    }
    f.shell(`test ! -e "$HOME/injected"; test ! -e "$HOME/.local/share/loaf"; mkdir -p "$HOME/work space 中文"`)
    stdout.Reset()
    stderr.Reset()
    result, err = f.client.Exec(ctx, f.target, ssh.ExecInput{Args: []string{"pwd"}, CWD: "~/work space 中文", Batch: true}, nil, &stdout, &stderr)
    if err != nil || stdout.String() != "/home/researcher/work space 中文\n" {
        t.Fatal(result, err, stdout.String(), stderr.String())
    }
    for _, code := range []int{7, 255} {
        result, err = f.client.Exec(ctx, f.target, ssh.ExecInput{Args: []string{"/bin/sh", "-c", "exit " + strconv.Itoa(code)}, Batch: true}, nil, io.Discard, io.Discard)
        var problem *fault.Error
        want := "EXEC_FAILED"
        if code == 255 {
            want = "EXEC_UNCONFIRMED"
        }
        if !errors.As(err, &problem) || problem.Code != want || code == 7 && (result.ExitCode == nil || *result.ExitCode != 7) || code == 255 && result.ExitCode != nil {
            t.Fatal(result, err)
        }
    }
    // Decode the first flushed chunk before allowing the remote command to finish.
    cmd := operationCLI(t, project, "exec", "--target", "machine", "--json", "--", "/bin/sh", "-c", `printf 'early 中文\n'; printf 'warning\n' >&2; while [ ! -f "$HOME/release-exec" ]; do sleep .02; done; printf '\377\376'; exit 7`)
    pipe, err := cmd.StdoutPipe()
    if err != nil {
        t.Fatal(err)
    }
    stderr.Reset()
    cmd.Stderr = &stderr
    if err := cmd.Start(); err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() {
        if cmd.ProcessState == nil {
            _ = cmd.Process.Kill()
            _ = cmd.Wait()
        }
    })
    decoder := json.NewDecoder(pipe)
    received := map[string][]byte{}
    released, ended := false, false
    for {
        var event struct {
            OK   bool `json:"ok"`
            Data struct {
                Type, Stream, Encoding, Data, Status string
                Offset                               int64
                ExitCode                             *int `json:"exit_code"`
            }   `json:"data"`
            Error *struct{ Code string } `json:"error"`
        }
        err := decoder.Decode(&event)
        if errors.Is(err, io.EOF) {
            break
        }
        if err != nil {
            t.Fatal(err)
        }
        if event.Data.Type == "chunk" {
            data := []byte(event.Data.Data)
            if event.Data.Encoding == "base64" {
                data, err = base64.StdEncoding.DecodeString(event.Data.Data)
                if err != nil {
                    t.Fatal(err)
                }
            } else if event.Data.Encoding != "utf-8" {
                t.Fatal(event)
            }
            if event.Data.Offset != int64(len(received[event.Data.Stream])) || len(data) > 32<<10 {
                t.Fatal(event)
            }
            received[event.Data.Stream] = append(received[event.Data.Stream], data...)
            if !released && bytes.Contains(received["stdout"], []byte("early 中文\n")) {
                f.shell(`touch "$HOME/release-exec"`)
                released = true
            }
        } else {
            ended = event.Data.Type == "error" && event.Data.Status == "failed" && event.Data.ExitCode != nil && *event.Data.ExitCode == 7 && event.Error != nil && event.Error.Code == "EXEC_FAILED"
        }
    }
    err = cmd.Wait()
    var exit *exec.ExitError
    if !errors.As(err, &exit) || exit.ExitCode() != 1 || stderr.Len() != 0 || !released || !ended || !bytes.Equal(received["stdout"], append([]byte("early 中文\n"), 0xff, 0xfe)) || string(received["stderr"]) != "warning\n" {
        t.Fatal(err, stderr.String(), released, ended, received)
    }
    // Cancellation closes observation, never retries the command or calls stop.
    operationCtx, operationCancel := context.WithCancel(ctx)
    ready := &operationReady{signal: make(chan struct{})}
    done := make(chan error, 1)
    go func() {
        _, err := f.client.Exec(operationCtx, f.target, ssh.ExecInput{Args: []string{"/bin/sh", "-c", `printf x >> "$HOME/exec-count"; printf ready; exec sleep 120`}, Batch: true}, nil, ready, io.Discard)
        done <- err
    }()
    select {
    case <-ready.signal:
        operationCancel()
    case <-time.After(10 * time.Second):
        operationCancel()
        t.Fatal("no live command output")
    }
    select {
    case err := <-done:
        var problem *fault.Error
        if !errors.As(err, &problem) || problem.Code != "EXEC_UNCONFIRMED" {
            t.Fatal(err)
        }
    case <-time.After(5 * time.Second):
        t.Fatal("canceled exec did not close SSH")
    }
    if count := f.shell(`cat "$HOME/exec-count"`); count != "x" {
        t.Fatal("exec was replayed", count)
    }
    f.shell(`test ! -e "$HOME/.local/share/loaf"`)
    if _, err := os.Stat(local.New(filepath.Join(project, "state", "loaf")).Path); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("machine operations created run/project state", err)
    }
    // A user-local installation must not silently change just the foreground PATH.
    f.shell(`mkdir -p "$HOME/.local/bin" "$HOME/miniconda3/bin"`)
    foreground, err := operationCLI(t, project, "exec", "--target", "machine", "--", "printenv", "PATH").Output()
    if err != nil {
        t.Fatal(err)
    }
    background := runCLI(t, project, "run", "--target", "machine", "--wait", "--json", "--", "printenv", "PATH")
    log := runCLI(t, project, "logs", background.ID, "--json").Log
    if log == nil || log.Text != string(foreground) {
        t.Fatalf("exec and run disagree on PATH: %q %+v", foreground, log)
    }
}

type operationReady struct {
    once   sync.Once
    signal chan struct{}
}

func (w *operationReady) Write(data []byte) (int, error) {
    w.once.Do(func() { close(w.signal) })
    return len(data), nil
}

func TestForwardIsolationAndInteractiveSSH(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh for isolated SSH tests")
    }
    f := newFixture(t)
    f.shell(`nc -lk -s 127.0.0.1 -p 18080 -e /bin/cat </dev/null >/dev/null 2>&1 & echo $! > "$HOME/service.pid"; sleep 300 </dev/null >/dev/null 2>&1 & echo $! > "$HOME/sentinel.pid"`)
    base := "/tmp"
    if runtime.GOOS == "windows" {
        base = t.TempDir()
    }
    socketDir, err := os.MkdirTemp(base, "loaf-master-")
    if err != nil {
        t.Fatal(err)
    }
    defer os.RemoveAll(socketDir)
    socket := filepath.Join(socketDir, "master")
    originalPort := operationPort(t)
    content, err := os.ReadFile(f.config)
    if err != nil {
        t.Fatal(err)
    }
    content = []byte(strings.Replace(string(content), "ControlMaster no", "ControlMaster auto\n    ControlPersist 600\n    ForkAfterAuthentication yes\n    ControlPath "+socket, 1))
    if err := os.WriteFile(f.config, content, 0600); err != nil {
        t.Fatal(err)
    }
    if runtime.GOOS == "windows" {
        unrelated, closeUnrelated := context.WithCancel(context.Background())
        independent := make(chan error, 1)
        go func() { independent <- f.client.Forward(unrelated, f.target, originalPort, 18080, true, io.Discard) }()
        defer func() { closeUnrelated(); <-independent }()
    } else {
        command(t, "ssh", "-F", f.config, "-M", "-f", "-N", "-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:18080", originalPort), "fixture")
        defer func() {
            out, err := exec.Command("ssh", "-F", f.config, "-o", "ForkAfterAuthentication=no", "-O", "exit", "fixture").CombinedOutput()
            if err != nil {
                t.Errorf("close fixture master: %v %s", err, out)
            }
        }()
    }
    wait(t, 5*time.Second, func() bool { return operationEcho(originalPort) })
    local := operationPort(t)
    ctx, cancel := context.WithCancel(context.Background())
    done := make(chan error, 1)
    var diagnostic bytes.Buffer
    go func() { done <- f.client.Forward(ctx, f.target, local, 18080, true, &diagnostic) }()
    defer cancel()
    wait(t, 10*time.Second, func() bool { return operationEcho(local) })
    cancel()
    select {
    case err := <-done:
        if err != nil {
            t.Fatal(err, diagnostic.String())
        }
    case <-time.After(5 * time.Second):
        t.Fatal("forward cancellation left a process running")
    }
    if operationEcho(local) {
        t.Fatal("canceled forwarding remains active")
    }
    if !operationEcho(originalPort) {
        t.Fatal("canceling Loaf forwarding removed an unrelated master forwarding")
    }
    if runtime.GOOS != "windows" {
        command(t, "ssh", "-F", f.config, "-o", "ForkAfterAuthentication=no", "-O", "check", "fixture")
    }
    f.shell(`kill -0 "$(cat "$HOME/sentinel.pid")"; kill -0 "$(cat "$HOME/service.pid")"`)
    occupied, err := net.Listen("tcp4", "127.0.0.1:0")
    if err != nil {
        t.Fatal(err)
    }
    defer occupied.Close()
    port := occupied.Addr().(*net.TCPAddr).Port
    failureCtx, failureCancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer failureCancel()
    diagnostic.Reset()
    err = f.client.Forward(failureCtx, f.target, port, 18080, true, &diagnostic)
    var problem *fault.Error
    if !errors.As(err, &problem) || problem.Code != "SSH_FAILED" || !strings.Contains(diagnostic.String(), "forwarding") {
        t.Fatal(err, diagnostic.String())
    }
    // An existing authenticated master must not hide failed authentication on
    // the forwarding's independent connection.
    denied := f.target
    denied.Args = append(append([]string{}, denied.Args...), "-l", "missing-user")
    diagnostic.Reset()
    err = f.client.Forward(failureCtx, denied, operationPort(t), 18080, true, &diagnostic)
    if !errors.As(err, &problem) || problem.Code != "SSH_FAILED" || !strings.Contains(diagnostic.String(), "Permission denied") {
        t.Fatal("forward reused another authenticated connection", err, diagnostic.String())
    }
    // A real controlling terminal lets native SSH own PTY setup and raw modes.
    project := t.TempDir()
    if code, out := cli(t, project, "machine", "add", "machine", "--ssh", "ssh -F "+ssh.Quote(f.config)+" fixture", "--json"); code != 0 {
        t.Fatal(code, string(out))
    }
    client := operationCLI(t, project, "ssh", "--target", "machine")
    terminal, waitTerminal := startTerminal(t, client)
    defer terminal.Close()
    if _, err := io.WriteString(terminal, "printf 'interactive-%s\\n' \"$(id -un)\"\nexit\n"); err != nil {
        t.Fatal(err)
    }
    output, _ := io.ReadAll(terminal)
    err = waitTerminal()
    if err != nil || !strings.Contains(string(output), "interactive-researcher") {
        t.Fatal(err, string(output))
    }
    if !operationEcho(originalPort) {
        t.Fatal("interactive SSH closed an existing forwarding")
    }
}

func operationPort(t *testing.T) int {
    t.Helper()
    listener, err := net.Listen("tcp4", "127.0.0.1:0")
    if err != nil {
        t.Fatal(err)
    }
    port := listener.Addr().(*net.TCPAddr).Port
    if err := listener.Close(); err != nil {
        t.Fatal(err)
    }
    return port
}

func operationEcho(port int) bool {
    connection, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", port), 300*time.Millisecond)
    if err != nil {
        return false
    }
    defer connection.Close()
    _ = connection.SetDeadline(time.Now().Add(300 * time.Millisecond))
    const text = "forwarded-service\n"
    if _, err := io.WriteString(connection, text); err != nil {
        return false
    }
    body := make([]byte, len(text))
    _, err = io.ReadFull(connection, body)
    return err == nil && string(body) == text
}

func TestWorkdirOfForegroundAndInteractiveSSH(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh for isolated SSH tests")
    }
    f := newFixture(t)
    home, other := stopProject(t, f), t.TempDir()
    f.shell(`printf home > "$HOME/config.yaml"`)
    run := runCLI(t, home, "run", "--json", "-e", "ONLY_IN_RUN=1", "--", "sh", "-c",
        `printf original > config.yaml; while [ ! -f release ]; do sleep .1; done; exit 7`)
    waitRunFile(t, f, run, "work/config.yaml")
    if code, out := cli(t, home, "machine", "add", "lab", "--replace", "--ssh", "ssh -p 9 nobody@127.0.0.1", "--json"); code != 0 {
        t.Fatal(string(out))
    }
    invoke := func(args ...string) *exec.Cmd {
        cmd := operationCLI(t, home, args...)
        cmd.Dir = other
        return cmd
    }
    cmd := invoke("exec", "--workdir-of", run.ID, "--", "sh", "-c",
        `printf '%s|%s|%s|%s|' "$PWD" "$(cat config.yaml)" "${ONLY_IN_RUN-unset}" "$1"; cat; printf warning >&2; touch release`, "sh", "a' $(false) 中文")
    var stderr bytes.Buffer
    cmd.Stdin, cmd.Stderr = strings.NewReader("stdin"), &stderr
    out, err := cmd.Output()
    if err != nil || string(out) != run.WorkDir+"|original|unset|a' $(false) 中文|stdin" || stderr.String() != "warning" {
        t.Fatal(err, string(out), stderr.String())
    }
    if done := runCLI(t, home, "wait", run.ID, "--timeout", "10s", "--json"); done.Status != "failed" {
        t.Fatal(done)
    }
    // Even a command with the helper's exit code and diagnostic prefix ran.
    out, err = invoke("exec", "--workdir-of", run.ID, "--json", "--", "sh", "-c",
        "echo LOAF_WORKDIR_ERROR:OUTPUT_UNCONFIRMED >&2; exit 125").Output()
    if err == nil || !bytes.Contains(out, []byte("LOAF_WORKDIR_ERROR:OUTPUT_UNCONFIRMED")) ||
        !bytes.Contains(out, []byte(`"code":"EXEC_FAILED"`)) || !bytes.Contains(out, []byte(`"exit_code":125`)) {
        t.Fatal(err, string(out))
    }
    terminal, finish := startTerminal(t, invoke("ssh", "--workdir-of", run.ID))
    defer terminal.Close()
    if _, err := io.WriteString(terminal, "printf 'here-%s-%s\\n' \"$PWD\" \"$(cat config.yaml)\"\nexit\n"); err != nil {
        t.Fatal(err)
    }
    out, _ = io.ReadAll(terminal)
    if err := finish(); err != nil || !strings.Contains(string(out), "here-"+run.WorkDir+"-original") || !strings.Contains(string(out), "Edits change") {
        t.Fatal(err, string(out))
    }
    f.shell("mv " + ssh.Quote(run.WorkDir) + " " + ssh.Quote(run.WorkDir+".old"))
    out, err = invoke("exec", "--workdir-of", run.ID, "--json", "--", "touch", "wrong-place").Output()
    if err == nil || !json.Valid(out) || !bytes.Contains(out, []byte(`"code":"UNSAFE_PATH"`)) || !bytes.Contains(out, []byte(`"status":"not_started"`)) {
        t.Fatal(err, string(out))
    }
    terminal, finish = startTerminal(t, invoke("ssh", "--workdir-of", run.ID))
    defer terminal.Close()
    if _, err := io.WriteString(terminal, "touch wrong-place\nexit\n"); err != nil {
        t.Fatal(err)
    }
    out, _ = io.ReadAll(terminal)
    if err := finish(); err == nil || !strings.Contains(string(out), "Cannot verify or enter") || bytes.Contains(out, []byte("LOAF_WORKDIR_ERROR")) {
        t.Fatal(err, string(out))
    }
    f.shell(`test ! -e "$HOME/wrong-place"`)
}

func TestPushEditableProjectAndIsolatedSubmission(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    sourceFile(t, project, "loaf.toml", "shared_dirs = ['data', '.venv']\n")
    sourceFile(t, project, "train.py", "one")
    sourceFile(t, project, "src/old.py", "old")
    sourceFile(t, project, ".env", "private")
    sourceFile(t, project, ".loaf/state.sqlite3", "never send")
    sourceFile(t, project, "data/input", "shared")
    pwd := func(want string, flags ...string) {
        t.Helper()
        argv := append([]string{"exec"}, flags...)
        out, err := operationCLI(t, project, append(argv, "--", "pwd")...).CombinedOutput()
        if err != nil || strings.TrimSpace(string(out)) != want {
            t.Fatal(argv, err, string(out), want)
        }
    }
    if code, out := cli(t, project, "push", "./data", "data", "--json"); code != 0 {
        t.Fatal(string(out))
    }
    first := runCLI(t, project, "run", "--wait", "--json", "--", "test", "-f", "src/old.py")
    root := first.RemoteDir
    state := path.Join(path.Dir(root), ".loaf", path.Base(root))
    if first.Status != "succeeded" || root != fixtureProjectDir(t, project) ||
        first.WorkDir != path.Join(state, "runs", first.ID, "work") {
        t.Fatal(first)
    }
    f.shell(`set -eu; test ! -e "$1/train.py"; test -e "$1/data/input"; test ! -e "$1/.loaf"; test -e "$2/state.sqlite3"`, root, state)
    pwd("/home/researcher")
    if code, out := cli(t, project, "push", "--json"); code != 0 || !bytes.Contains(out, []byte(root)) {
        t.Fatal(code, string(out))
    }
    pwd(root)
    pwd("/home/researcher", "--cwd=")
    f.shell(`set -eu; cd "$1"; test "$(cat train.py)" = one; test -f src/old.py; test ! -e .env; test ! -e .loaf
rm src/old.py; printf tmp > train.py; printf mine > helper.py; mkdir -p outputs; echo keep > outputs/results`, root)
    terminal, finish := startTerminal(t, operationCLI(t, project, "ssh"))
    defer terminal.Close()
    if _, err := io.WriteString(terminal, "printf 'opened-%s-%s\\n' \"$PWD\" \"$(cat train.py)\"\nexit\n"); err != nil {
        t.Fatal(err)
    }
    out, _ := io.ReadAll(terminal)
    if err := finish(); err != nil || !bytes.Contains(out, []byte("opened-"+root+"-tmp")) {
        t.Fatal(err, string(out))
    }

    // Compare an SSH edit with local stdin without refreshing the checkout.
    compare := operationCLI(t, project, "exec", "--", "diff", "-u", "train.py", "-")
    compare.Stdin = strings.NewReader("one")
    diff, err := compare.Output()
    if err == nil || !bytes.Contains(diff, []byte("-tmp")) || !bytes.Contains(diff, []byte("+one")) {
        t.Fatal(err, string(diff))
    }
    f.shell(`test "$(cat "$1/train.py")" = tmp`, root)

    // A remote deletion cannot override a file still present locally.
    if code, out := cli(t, project, "push", "--json"); code != 0 {
        t.Fatal(code, string(out))
    }
    f.shell(`set -eu; test -f "$1/src/old.py"; printf tmp > "$1/train.py"`, root)
    sourceFile(t, project, "train.py", "two")
    if err := os.Remove(filepath.Join(project, "src", "old.py")); err != nil {
        t.Fatal(err)
    }
    check := `set -eu; test "$(cat train.py)" = two; test ! -e helper.py; test ! -e src/old.py; test "$(cat data/input)" = shared`
    ordinary := runCLI(t, project, "run", "--wait", "--json", "--", "sh", "-c", check)
    if ordinary.Status != "succeeded" {
        t.Fatal(ordinary)
    }
    f.shell(`test "$(cat "$1/train.py")" = tmp`, root)
    queueCLI(t, project, "enable", "--slots", "1")
    queueCLI(t, project, "pause")
    queued := runCLI(t, project, "run", "--push", "--json", "--", "sh", "-c", check)
    f.shell(`set -eu; cd "$1"; test "$(cat train.py)" = two; test -f src/old.py
test "$(cat helper.py)" = mine; test "$(cat outputs/results)" = keep
test "$(cat "$2/train.py")" = one; printf edit > train.py`, root, first.WorkDir)
    queueCLI(t, project, "resume")
    if done := runCLI(t, project, "wait", queued.ID, "--timeout", "10s", "--json"); done.Status != "succeeded" {
        t.Fatal(done)
    }
    if code, out := cli(t, project, "clean", queued.ID, "--yes", "--json"); code != 0 {
        t.Fatal(code, string(out))
    }
    f.shell(`set -eu; test "$(cat "$1/train.py")" = edit; test ! -e "$2"; test -f "$1/data/input"`, root, queued.WorkDir)
    // The project name only includes a short ID. Check the full owner before exec.
    f.shell(`sed -i 's/ .*/ different-project/' "$1/checkout"`, state)
    if code, out := cli(t, project, "exec", "--json", "--", "true"); code == 0 ||
        !bytes.Contains(out, []byte(`"code":"PROJECT_MISMATCH"`)) || !bytes.Contains(out, []byte(`"status":"not_started"`)) {
        t.Fatal(code, string(out))
    }
    // A file cannot replace a populated directory. Failure must precede admission.
    sourceFile(t, project, "block", "blocked")
    f.shell(`mkdir -p "$1/block"; printf keep > "$1/block/local"`, root)
    code, out := cli(t, project, "run", "--push", "--json", "--", "touch", "/home/researcher/bad-launch")
    if code == 0 || !bytes.Contains(out, []byte(`"submission":"not_submitted"`)) ||
        !bytes.Contains(out, []byte(`"code":"PUSH_FAILED"`)) || len(queueCLI(t, project, "list").Requests) != 0 {
        t.Fatal(code, string(out))
    }
    f.shell(`set -eu; test ! -e "$HOME/bad-launch"; test "$(cat "$1/block/local")" = keep`, root)
}

func TestInaccessiblePushedProjectNeverStartsInHome(t *testing.T) {
    if os.Getenv("LOAF_INTEGRATION") != "1" {
        t.Skip("run bash scripts/integration.sh")
    }
    f := newFixture(t)
    project := stopProject(t, f)
    sourceFile(t, project, "source", "one")
    if code, out := cli(t, project, "push", "--json"); code != 0 {
        t.Fatal(code, string(out))
    }
    run := runCLI(t, project, "run", "--wait", "--json", "--", "true")
    root := fixtureProjectDir(t, project)
    state := stateDir(root)
    reject := func() {
        t.Helper()
        code, out := cli(t, project, "exec", "--json", "--", "touch", "wrong-place")
        if code == 0 || !bytes.Contains(out, []byte(`"code":"UNSAFE_PATH"`)) ||
            !bytes.Contains(out, []byte(`"status":"not_started"`)) || bytes.Contains(out, []byte(`"exit_code"`)) {
            t.Fatal(code, string(out))
        }
    }
    rejectSSH := func() {
        t.Helper()
        terminal, finish := startTerminal(t, operationCLI(t, project, "ssh"))
        defer terminal.Close()
        if _, err := io.WriteString(terminal, "touch wrong-place\nexit\n"); err != nil {
            t.Fatal(err)
        }
        out, _ := io.ReadAll(terminal)
        if err := finish(); err == nil || bytes.Contains(out, []byte("LOAF_WORKDIR_ERROR")) {
            t.Fatal(err, string(out))
        }
    }
    for _, dir := range []string{path.Dir(root), path.Dir(state), state, root} {
        f.shell(`chmod 600 "$1"`, dir)
        reject()
        if dir == state {
            rejectSSH()
        }
        f.shell(`chmod 700 "$1"`, dir)
    }
    for _, dir := range []string{state, path.Dir(state)} {
        f.shell(`mv "$1" "$1.saved"`, dir)
        reject()
        rejectSSH()
        if code, out := cli(t, project, "exec", "--cwd", "", "--json", "--", "sh", "-c", `test "$PWD" = "$HOME"`); code != 0 {
            t.Fatal(code, string(out))
        }
        f.shell(`mv "$1.saved" "$1"`, dir)
    }
    f.shell(`chmod 000 "$1/checkout"`, state)
    reject()
    f.shell(`set -eu; chmod 600 "$1/checkout"; mv "$2" "$2.saved"`, state, root)
    reject()
    f.shell(`set -eu; test ! -e "$HOME/wrong-place"; test ! -e "$1.saved/wrong-place"; mkdir "$1"`, root)
    if code, out := cli(t, project, "exec", "--json", "--", "touch", "wrong-place"); code == 0 ||
        !bytes.Contains(out, []byte(`"code":"PROJECT_UNOWNED"`)) || !bytes.Contains(out, []byte(`"status":"not_started"`)) {
        t.Fatal(code, string(out))
    }
    f.shell(`test ! -e "$1/wrong-place"`, root)
    if done := runCLI(t, project, "status", run.ID, "--refresh", "--json"); done.Status != "succeeded" {
        t.Fatal(done)
    }
    if code, out := cli(t, project, "pull", run.ID, "--path", "source", "--json"); code != 0 {
        t.Fatal(code, string(out))
    }
}
