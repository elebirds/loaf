package remote

import (
    "encoding/json"
    "errors"
    "os"
    "os/exec"
    "path/filepath"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/wire"
)

func TestExecWorkdirChecksBeforeReplacingHelper(t *testing.T) {
    if args := os.Args; len(args) > 2 && args[2] == "--" {
        t.Fatal(ExecWorkdir(args[3:]))
    }
    t.Setenv("SECRET", "login")
    req, work := outputFixture(t)
    args := []string{req.Version, req.Root, req.ProjectID, req.RunID, "", "sh", "-c", `printf '%s|%s' "$PWD" "${SECRET-unset}"`}
    check := func(want string) {
        t.Helper()
        cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestExecWorkdirChecksBeforeReplacingHelper$", "--"}, args...)...)
        out, err := cmd.CombinedOutput()
        if want == "" {
            if err != nil || string(out) != work+"|login" {
                t.Fatal(err, string(out))
            }
        } else if err == nil || !strings.Contains(string(out), want) {
            t.Fatal(err, string(out))
        }
    }
    check("OUTPUT_UNCONFIRMED")
    record, err := read(filepath.Dir(work))
    if err != nil {
        t.Fatal(err)
    }
    record.Status = "failed"
    if err := seedRecord(filepath.Dir(work), record); err != nil {
        t.Fatal(err)
    }
    check("")
    args[4] = "wrong-queue"
    check("BAD_FORMAT")
    args[4] = ""
    if err := os.Rename(work, work+".old"); err != nil {
        t.Fatal(err)
    }
    check("UNSAFE_PATH")
    if err := os.Symlink(work+".old", work); err != nil {
        t.Fatal(err)
    }
    check("UNSAFE_PATH")
}

func TestCommandEnvironmentDefaultsAndExplicitPath(t *testing.T) {
    base := t.TempDir()
    home := filepath.Join(base, "home")
    projectRoot := filepath.Join(base, "projects", "demo")

    venvBin := filepath.Join(projectRoot, "shared", ".venv", "bin")
    localBin := filepath.Join(home, ".local", "bin")
    miniCondaBin := filepath.Join(home, "miniconda3", "bin")
    for _, dir := range []string{venvBin, localBin, miniCondaBin} {
        if err := os.MkdirAll(dir, 0700); err != nil {
            t.Fatal(err)
        }
    }
    t.Setenv("HOME", home)
    t.Setenv("PATH", "/usr/bin:/bin")
    // Clear cache & python vars from host env so defaults are exercised cleanly.
    for _, key := range []string{"PYTHONUNBUFFERED", "UV_CACHE_DIR", "PIP_CACHE_DIR", "HF_HOME", "TORCH_HOME"} {
        t.Setenv(key, "")
        os.Unsetenv(key)
    }

    envMap := commandEnvironment(projectRoot, nil)
    if envMap["PYTHONUNBUFFERED"] != "1" {
        t.Fatalf("PYTHONUNBUFFERED=%q want 1", envMap["PYTHONUNBUFFERED"])
    }
    cacheRoot := filepath.Join(filepath.Dir(projectRoot), ".cache")
    for key, want := range map[string]string{
        "UV_CACHE_DIR":  filepath.Join(cacheRoot, "uv"),
        "PIP_CACHE_DIR": filepath.Join(cacheRoot, "pip"),
        "HF_HOME":       filepath.Join(cacheRoot, "huggingface"),
        "TORCH_HOME":    filepath.Join(cacheRoot, "torch"),
    } {
        if envMap[key] != want {
            t.Fatalf("%s=%q want %q", key, envMap[key], want)
        }
    }
    if got := envMap["PATH"]; got != venvBin+":/usr/bin:/bin" {
        t.Fatalf("unexpected PATH %q", got)
    }
    if got := commandEnvironment(projectRoot, map[string]string{"PATH": ""})["PATH"]; got != "" {
        t.Fatalf("empty PATH overridden with %q", got)
    }

    // Explicit overrides win over defaults (including PATH, PYTHONUNBUFFERED, cache dirs).
    overrideMap := commandEnvironment(projectRoot, map[string]string{
        "PYTHONUNBUFFERED": "0",
        "HF_HOME":          "/custom/hf",
        "PATH":             "/custom/bin",
    })
    if overrideMap["PYTHONUNBUFFERED"] != "0" || overrideMap["HF_HOME"] != "/custom/hf" || overrideMap["PATH"] != "/custom/bin" {
        t.Fatalf("explicit overrides not preserved: %+v", overrideMap)
    }
}

func TestBuildCommandDirectUsesVenvAndDefaults(t *testing.T) {
    base := t.TempDir()
    home := filepath.Join(base, "home")
    projectRoot := filepath.Join(base, "projects", "demo")
    work := filepath.Join(projectRoot, "runs", "r1", "work")
    venvBin := filepath.Join(projectRoot, "shared", ".venv", "bin")
    for _, dir := range []string{home, work, venvBin} {
        if err := os.MkdirAll(dir, 0700); err != nil {
            t.Fatal(err)
        }
    }
    t.Setenv("HOME", home)
    for _, key := range []string{"PYTHONUNBUFFERED", "UV_CACHE_DIR", "PIP_CACHE_DIR", "HF_HOME", "TORCH_HOME"} {
        t.Setenv(key, "")
        os.Unsetenv(key)
    }
    tool := filepath.Join(venvBin, "loaf-venv-probe")
    script := "#!/bin/sh\nprintf '%s|%s|%s|%s\\n' \"$PYTHONUNBUFFERED\" \"$UV_CACHE_DIR\" \"$1\" \"$2\"\n"
    if err := os.WriteFile(tool, []byte(script), 0700); err != nil {
        t.Fatal(err)
    }
    req := wire.Request{
        Args: []string{"loaf-venv-probe", "hello world", "$(touch should-not-exist)"},
    }
    cmd, err := buildCommand(projectRoot, work, req)
    if err != nil {
        t.Fatal(err)
    }
    out, err := cmd.CombinedOutput()
    if err != nil {
        t.Fatalf("direct exec failed: %v (%s)", err, string(out))
    }
    wantUV := filepath.Join(filepath.Dir(projectRoot), ".cache", "uv")
    want := "1|" + wantUV + "|hello world|$(touch should-not-exist)\n"
    if string(out) != want {
        t.Fatalf("got %q, want %q", string(out), want)
    }
    if _, err := os.Stat(filepath.Join(work, "should-not-exist")); !os.IsNotExist(err) {
        t.Fatal("shell expansion occurred on direct argv")
    }
}

func TestCommandEnvironmentFallsBackFromUntrustedCacheBase(t *testing.T) {
    for _, key := range []string{"UV_CACHE_DIR", "PIP_CACHE_DIR", "HF_HOME", "TORCH_HOME"} {
        t.Setenv(key, "")
        if err := os.Unsetenv(key); err != nil {
            t.Fatal(err)
        }
    }
    check := func(t *testing.T, base string) {
        t.Helper()
        root := filepath.Join(base, "test-project")
        got := commandEnvironment(root, nil)
        for key, sub := range map[string]string{
            "UV_CACHE_DIR": "uv", "PIP_CACHE_DIR": "pip", "HF_HOME": "huggingface", "TORCH_HOME": "torch",
        } {
            if want := filepath.Join(root, "shared", ".cache", sub); got[key] != want {
                t.Errorf("%s=%q, want %q", key, got[key], want)
            }
        }
    }
    t.Run("temporary", func(t *testing.T) {
        check(t, "/tmp")
        check(t, "/var/tmp")
    })
    t.Run("missing", func(t *testing.T) {
        check(t, filepath.Join(t.TempDir(), "missing"))
    })
    t.Run("sticky", func(t *testing.T) {
        base := t.TempDir()
        if err := os.Chmod(base, 0700|os.ModeSticky); err != nil {
            t.Fatal(err)
        }
        check(t, base)
    })
    t.Run("different_owner", func(t *testing.T) {
        if os.Geteuid() != 0 {
            t.Skip("requires root to create a writable base owned by a different user")
        }
        base := t.TempDir()
        if err := os.Chmod(base, 0777); err != nil {
            t.Fatal(err)
        }
        if err := os.Chown(base, 65534, -1); err != nil {
            if errors.Is(err, os.ErrPermission) {
                t.Skipf("cannot change base ownership: %v", err)
            }
            t.Fatal(err)
        }
        check(t, base)
    })
}

func TestSupervisorStartFailureDoesNotLogPrivatePath(t *testing.T) {
    private := filepath.Join(t.TempDir(), "private-execution-path")
    if err := os.Mkdir(private, 0700); err != nil {
        t.Fatal(err)
    }
    const program = "not-a-program"
    if err := os.WriteFile(filepath.Join(private, program), []byte("invalid executable format"), 0700); err != nil {
        t.Fatal(err)
    }
    dir, _ := supervisorFixture(t, wire.Request{Args: []string{program}, Env: map[string]string{"PATH": private}})
    if err := Supervise(dir); err != nil {
        t.Fatal(err)
    }
    record, err := read(dir)
    if err != nil || record.Status != "failed" || record.Reason != "EXEC_FAILED" {
        t.Fatalf("unexpected run outcome: %+v %v", record, err)
    }
    log, err := os.ReadFile(filepath.Join(dir, "output.log"))
    if err != nil || strings.Contains(string(log), private) || !strings.Contains(string(log), program+": exec format error") {
        t.Fatalf("start diagnostic must identify the command and errno without its resolved path: %q %v", log, err)
    }
}

func TestValidateExecutionChecksArgsEnvAndSharedDirs(t *testing.T) {
    good := wire.Request{
        Args:       []string{"python", "train.py"},
        Env:        map[string]string{"VALID_KEY": "val"},
        SharedDirs: []string{".venv", "data", "outputs"},
        Outputs:    []string{"outputs-other/sub"},
    }
    if err := validateExecution(good); err != nil {
        t.Fatal(err)
    }
    cases := []struct {
        name string
        req  wire.Request
        code string
    }{
        {"empty_args", wire.Request{}, "BAD_COMMAND"},
        {"empty_argv0", wire.Request{Args: []string{""}}, "BAD_COMMAND"},
        {"nul_arg", wire.Request{Args: []string{"true", "a\x00b"}}, "BAD_COMMAND"},
        {"bad_env_key", wire.Request{Args: []string{"true"}, Env: map[string]string{"1BAD": "v"}}, "BAD_ENV"},
        {"nul_env_val", wire.Request{Args: []string{"true"}, Env: map[string]string{"OK": "a\x00b"}}, "BAD_ENV"},
        {"unsafe_shared_dir", wire.Request{Args: []string{"true"}, SharedDirs: []string{"../escape"}}, "UNSAFE_PATH"},
        {"nested_shared_dir", wire.Request{Args: []string{"true"}, SharedDirs: []string{"data/raw"}}, "UNSAFE_PATH"},
        {"default_output_overlap", wire.Request{Action: "launch", Args: []string{"true"}, SharedDirs: []string{"outputs"}}, "UNSAFE_PATH"},
        {"same_output", wire.Request{Args: []string{"true"}, SharedDirs: []string{"data"}, Outputs: []string{"data"}}, "UNSAFE_PATH"},
        {"nested_output_overlap", wire.Request{Args: []string{"true"}, SharedDirs: []string{"data"}, Outputs: []string{"data/results"}}, "UNSAFE_PATH"},
    }
    for _, tc := range cases {
        t.Run(tc.name, func(t *testing.T) {
            expectCode(t, validateExecution(tc.req), tc.code)
        })
    }
    // Sanity check Request JSON round-trip with SharedDirs.
    data, err := json.Marshal(good)
    if err != nil || !strings.Contains(string(data), `"shared_dirs"`) {
        t.Fatalf("json=%s err=%v", string(data), err)
    }
}

func TestWaitBeforeAutoStopDrainsActivePullLock(t *testing.T) {
    orig := autoStopDelay
    autoStopDelay = 0
    defer func() { autoStopDelay = orig }()
    dir := t.TempDir()
    pullLock, err := lockData(dir, false)
    if err != nil {
        t.Fatal(err)
    }
    released := make(chan struct{})
    go func() {
        time.Sleep(350 * time.Millisecond)
        pullLock.Close()
        close(released)
    }()
    start := time.Now()
    waitBeforeAutoStop(dir, 0)
    elapsed := time.Since(start)
    select {
    case <-released:
    default:
        t.Fatal("waitBeforeAutoStop returned while shared pull lock was still held")
    }
    if elapsed < 300*time.Millisecond {
        t.Fatalf("waitBeforeAutoStop returned too early: %v", elapsed)
    }
}

func TestWaitBeforeAutoStopUsesDelayOverride(t *testing.T) {
    orig := autoStopDelay
    autoStopDelay = 0
    defer func() { autoStopDelay = orig }()
    dir := t.TempDir()
    delay := 40 * time.Millisecond
    start := time.Now()
    waitBeforeAutoStop(dir, delay)
    if elapsed := time.Since(start); elapsed < delay {
        t.Fatalf("delay override ignored: elapsed=%v, want at least %v", elapsed, delay)
    }
}

func TestCancelAutoStopWireActionDisarmsDelayedFallback(t *testing.T) {
    t.Setenv("HOME", t.TempDir())
    dir, run := supervisorFixture(t, wire.Request{Args: []string{"/bin/true"}, AutoStop: true})
    request := run.Request
    request.Action = wire.ActionCancelAutoStop
    _, err := Handle(request)
    expectCode(t, err, "BAD_REQUEST")
    if autoStopCanceled(dir) {
        t.Fatal("canceled auto-stop before there was a terminal result")
    }

    now := time.Now().UTC()
    run.Status, run.Reason, run.CompletedAt = "stopped", "MAX_RUNTIME_EXCEEDED", &now
    if err := save(dir, run); err != nil {
        t.Fatal(err)
    }
    shutdowns := 0
    shutdown := func() { shutdowns++ }
    runAutoStop(dir, time.Millisecond, shutdown)
    if shutdowns != 1 {
        t.Fatal("fallback was lost without a foreground client")
    }
    for range 2 {
        if _, err := Handle(request); err != nil {
            t.Fatal(err)
        }
    }
    runAutoStop(dir, time.Millisecond, shutdown)
    if shutdowns != 1 {
        t.Fatal("canceled fallback still invoked shutdown")
    }
}

func TestValidateObservationAcceptsLongWaitUpTo24Hours(t *testing.T) {
    for _, wait := range []int64{0, 300000, 1800000, 86400000} {
        if err := validateObservation(wire.Request{WaitMillis: wait}); err != nil {
            t.Fatalf("expected WaitMillis=%d to be valid, got %v", wait, err)
        }
    }
    for _, wait := range []int64{-1, 86400001} {
        if err := validateObservation(wire.Request{WaitMillis: wait}); err == nil {
            t.Fatalf("expected WaitMillis=%d to fail", wait)
        }
    }
}

func TestRunShutdownCandidateFallsBackToShellOnShebanglessScript(t *testing.T) {
    dir := t.TempDir()
    marker := filepath.Join(dir, "powered_off")
    script := filepath.Join(dir, "shutdown")
    // AutoDL's /usr/bin/shutdown is a shell script without a #! shebang, so direct execve returns ENOEXEC.
    body := "echo \"$@\" > \"" + marker + "\"\n"
    if err := os.WriteFile(script, []byte(body), 0755); err != nil {
        t.Fatal(err)
    }
    if err := runShutdownCandidate([]string{script, "-h", "now"}); err != nil {
        t.Fatalf("shebang-less shutdown script failed: %v", err)
    }
    got, err := os.ReadFile(marker)
    if err != nil || strings.TrimSpace(string(got)) != "-h now" {
        t.Fatalf("marker=%q err=%v", string(got), err)
    }
}
