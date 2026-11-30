package remote

import (
    "encoding/json"
    "os"
    "path/filepath"
    "reflect"
    "strings"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/wire"
)

func TestEnhancedPathAndCommandEnvironmentDefaults(t *testing.T) {
    base := t.TempDir()
    home := filepath.Join(base, "home")
    projectRoot := filepath.Join(base, "projects", "demo")

    venvBin := filepath.Join(projectRoot, "shared", ".venv", "bin")
    localBin := filepath.Join(home, ".local", "bin")
    miniCondaBin := filepath.Join(home, "miniconda3", "bin")
    anaCondaBin := filepath.Join(home, "anaconda3", "bin")
    for _, dir := range []string{venvBin, localBin, miniCondaBin} {
        if err := os.MkdirAll(dir, 0700); err != nil {
            t.Fatal(err)
        }
    }
    // Intentionally do NOT create anaCondaBin to verify missing dirs are skipped.
    t.Setenv("HOME", home)
    t.Setenv("PATH", "/usr/bin:/bin")
    // Clear cache & python vars from host env so defaults are exercised cleanly.
    for _, key := range []string{"PYTHONUNBUFFERED", "UV_CACHE_DIR", "PIP_CACHE_DIR", "HF_HOME", "TORCH_HOME"} {
        t.Setenv(key, "")
        os.Unsetenv(key)
    }

    gotPath := enhancedPath(projectRoot, "/usr/bin:/bin")
    parts := filepath.SplitList(gotPath)
    wantPrefix := []string{venvBin, localBin, miniCondaBin}
    if len(parts) < len(wantPrefix) || !reflect.DeepEqual(parts[:len(wantPrefix)], wantPrefix) {
        t.Fatalf("enhancedPath prefix=%v want=%v (full=%q)", parts, wantPrefix, gotPath)
    }
    for _, part := range parts {
        if part == anaCondaBin {
            t.Fatalf("missing dir %q should not appear in PATH %q", anaCondaBin, gotPath)
        }
    }
    // Deduplication: if localBin is already in current PATH, it must not be duplicated.
    dedup := enhancedPath(projectRoot, localBin+":/usr/bin")
    if strings.Count(dedup, localBin) != 1 {
        t.Fatalf("duplicated PATH entry in %q", dedup)
    }

    // commandEnvironment sets PYTHONUNBUFFERED=1, default cache dirs under <base>/.cache, and enhanced PATH.
    _, envMap := commandEnvironment(projectRoot, nil)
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
    if !strings.HasPrefix(envMap["PATH"], venvBin+string(os.PathListSeparator)) {
        t.Fatalf("PATH=%q missing venv prefix %q", envMap["PATH"], venvBin)
    }

    // Explicit overrides win over defaults (including PATH, PYTHONUNBUFFERED, cache dirs).
    _, overrideMap := commandEnvironment(projectRoot, map[string]string{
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

func TestBuildCommandSetupPersistsEnvCDAndPreservesLiteralArgv(t *testing.T) {
    base := t.TempDir()
    home := filepath.Join(base, "home")
    projectRoot := filepath.Join(base, "projects", "demo")
    work := filepath.Join(projectRoot, "runs", "r2", "work")
    subdir := filepath.Join(work, "sub")
    extraBin := filepath.Join(base, "extra-bin")
    condaProfile := filepath.Join(home, "miniconda3", "etc", "profile.d")
    for _, dir := range []string{subdir, extraBin, condaProfile} {
        if err := os.MkdirAll(dir, 0700); err != nil {
            t.Fatal(err)
        }
    }
    t.Setenv("HOME", home)
    // Simulate conda.sh defining a helper function usable inside setup.
    if err := os.WriteFile(filepath.Join(condaProfile, "conda.sh"), []byte("conda_helper() { export CONDA_FROM_PROFILE=active; }\n"), 0600); err != nil {
        t.Fatal(err)
    }
    // Helper executable placed in extraBin, only reachable if setup's PATH export persists.
    // Outputs JSON of pwd, exported vars, and exact positional arguments.
    probeScript := `#!/bin/sh
printf 'PWD=%s\n' "$(pwd)"
printf 'EXPORTED=%s\n' "$LOAF_EXPORTED"
printf 'CONDA=%s\n' "$CONDA_FROM_PROFILE"
printf 'ARGC=%d\n' "$#"
for a in "$@"; do
    printf 'ARG=[%s]\n' "$a"
done
`
    if err := os.WriteFile(filepath.Join(extraBin, "dump-env-args"), []byte(probeScript), 0700); err != nil {
        t.Fatal(err)
    }

    trickyArgs := []string{
        "dump-env-args",
        "two words",
        "$(touch pwned_cmdsub)",
        "`touch pwned_backtick`",
        "$LOAF_EXPORTED",
        "semi;touch pwned_semi",
        "quote'and\"double",
    }
    req := wire.Request{
        Setup: "conda_helper\nexport LOAF_EXPORTED=persisted\nexport PATH=\"" + extraBin + ":$PATH\"\ncd sub",
        Args:  trickyArgs,
    }
    cmd, err := buildCommand(projectRoot, work, req)
    if err != nil {
        t.Fatal(err)
    }
    out, err := cmd.CombinedOutput()
    if err != nil {
        t.Fatalf("setup exec failed: %v\n%s", err, string(out))
    }
    realSub, err := filepath.EvalSymlinks(subdir)
    if err != nil {
        t.Fatal(err)
    }
    text := string(out)
    for _, wantLine := range []string{
        "PWD=" + realSub,
        "EXPORTED=persisted",
        "CONDA=active",
        "ARGC=6",
        "ARG=[two words]",
        "ARG=[$(touch pwned_cmdsub)]",
        "ARG=[`touch pwned_backtick`]",
        "ARG=[$LOAF_EXPORTED]",
        "ARG=[semi;touch pwned_semi]",
        "ARG=[quote'and\"double]",
    } {
        if !strings.Contains(text, wantLine+"\n") {
            t.Fatalf("missing %q in output:\n%s", wantLine, text)
        }
    }
    for _, pwn := range []string{"pwned_cmdsub", "pwned_backtick", "pwned_semi"} {
        for _, dir := range []string{work, subdir} {
            if _, err := os.Stat(filepath.Join(dir, pwn)); !os.IsNotExist(err) {
                t.Fatalf("literal argv executed shell injection %s in %s", pwn, dir)
            }
        }
    }

    // Failing setup aborts via set -e and never executes req.Args.
    failReq := wire.Request{
        Setup: "false",
        Args:  []string{"/bin/sh", "-c", "touch should_not_run"},
    }
    failCmd, err := buildCommand(projectRoot, work, failReq)
    if err != nil {
        t.Fatal(err)
    }
    if err := failCmd.Run(); err == nil {
        t.Fatal("expected failing setup to exit non-zero")
    }
    if _, err := os.Stat(filepath.Join(work, "should_not_run")); !os.IsNotExist(err) {
        t.Fatal("command ran even though setup failed")
    }
}

func TestValidateExecutionChecksArgsEnvAndSharedDirs(t *testing.T) {
    good := wire.Request{
        Args:       []string{"python", "train.py"},
        Setup:      "export X=1",
        Env:        map[string]string{"VALID_KEY": "val"},
        SharedDirs: []string{".venv", "data/train"},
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
        {"nul_setup", wire.Request{Args: []string{"true"}, Setup: "a\x00b"}, "BAD_COMMAND"},
        {"nul_arg", wire.Request{Args: []string{"true", "a\x00b"}}, "BAD_COMMAND"},
        {"bad_env_key", wire.Request{Args: []string{"true"}, Env: map[string]string{"1BAD": "v"}}, "BAD_ENV"},
        {"nul_env_val", wire.Request{Args: []string{"true"}, Env: map[string]string{"OK": "a\x00b"}}, "BAD_ENV"},
        {"unsafe_shared_dir", wire.Request{Args: []string{"true"}, SharedDirs: []string{"../escape"}}, "UNSAFE_PATH"},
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
    waitBeforeAutoStop(dir)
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
