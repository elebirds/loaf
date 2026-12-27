package sync

import (
    "context"
    "errors"
    "os"
    "os/exec"
    "path/filepath"
    "reflect"
    "runtime"
    "slices"
    "strings"
    "testing"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/testutil"
    "github.com/elebirds/loaf/internal/wire"
)

func put(t *testing.T, root, name, text string) {
    t.Helper()
    target := filepath.Join(root, filepath.FromSlash(name))
    if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(target, []byte(text), 0600); err != nil {
        t.Fatal(err)
    }
}

func git(t *testing.T, root string, args ...string) {
    t.Helper()
    cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
    if out, err := cmd.CombinedOutput(); err != nil {
        t.Fatalf("git %v: %v %s", args, err, out)
    }
}

func names(p Plan) []string {
    result := []string{}
    for _, f := range p.Files {
        result = append(result, f.Path)
    }
    return result
}

func isolation(t *testing.T) {
    t.Helper()
    t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
    t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
}

func TestGitSelectionReadsWorkingFilesAndFiltersTrackedSecrets(t *testing.T) {
    isolation(t)
    root := t.TempDir()
    git(t, root, "init", "-q")
    for _, name := range []string{"tracked.py", "deleted.py", "tracked.log", ".env", "weights/model.pt"} {
        put(t, root, name, "old")
    }
    git(t, root, "add", ".")
    indexBefore, err := os.ReadFile(filepath.Join(root, ".git", "index"))
    if err != nil {
        t.Fatal(err)
    }
    put(t, root, ".gitignore", "*.log\n!keep.log\nnested/*\n!nested/keep.py\n")
    put(t, root, "tracked.py", "uncommitted contents")
    if err := os.Remove(filepath.Join(root, "deleted.py")); err != nil {
        t.Fatal(err)
    }
    for _, name := range []string{"new.py", "skip.log", "keep.log", "nested/skip.py", "nested/keep.py", ".venv/bin/python", "outputs/result.json", "data/train.csv", "docs/method.md", "loaf.toml"} {
        put(t, root, name, "content")
    }
    p, err := Select(context.Background(), root, SelectOptions{Exclude: []string{"/data/"}, DryRun: true})
    if err != nil {
        t.Fatal(err)
    }
    want := []string{".gitignore", "docs/method.md", "keep.log", "nested/keep.py", "new.py", "tracked.log", "tracked.py"}
    if !reflect.DeepEqual(names(p), want) {
        t.Fatalf("got %v want %v", names(p), want)
    }
    for _, file := range p.Files {
        if file.Path == "tracked.py" && file.Size != int64(len("uncommitted contents")) {
            t.Fatal(file)
        }
    }
    found := false
    for _, ex := range p.Excluded {
        if ex.Path == "skip.log" && ex.Reason == "gitignore" && strings.Contains(ex.Rule, "*.log") {
            found = true
        }
    }
    if !found {
        t.Fatalf("no native Git exclusion reason: %+v", p.Excluded)
    }
    indexAfter, err := os.ReadFile(filepath.Join(root, ".git", "index"))
    if err != nil || !reflect.DeepEqual(indexBefore, indexAfter) {
        t.Fatal("selection changed the Git index", err)
    }
}

func TestDirectoryRulesMatchNativeGit(t *testing.T) {
    isolation(t)
    for _, patterns := range []string{
        "*.log\n!keep.log\n",
        "/root.txt\nsub/*.txt\n!sub/keep.txt\n",
        "build/*\n!build/keep.py\n",
        "gone/\n!gone/keep.py\n",
        "**/trash/**\n**/generated?.py\n",
        "\\#literal\nspace\\ name.txt\n[ab].txt\n",
        "!\n/\n!/\n*.log\n",
    } {
        t.Run(patterns, func(t *testing.T) {
            root := t.TempDir()
            for _, file := range []string{"root.txt", "sub/root.txt", "sub/keep.txt", "keep.log", "drop.log", "sub/drop.log", "build/keep.py", "build/no.py", "gone/keep.py", "src/trash/no.py", "src/generated1.py", "src/normal.py", "#literal", "space name.txt", "a.txt", "中文 文件.py"} {
                put(t, root, file, "data")
            }
            put(t, root, ".gitignore", patterns)
            put(t, root, "src/.gitignore", "normal.py\n!generated1.py\n")
            directory, err := Select(context.Background(), root, SelectOptions{})
            if err != nil {
                t.Fatal(err)
            }
            git(t, root, "init", "-q")
            native, err := Select(context.Background(), root, SelectOptions{})
            if err != nil {
                t.Fatal(err)
            }
            if !reflect.DeepEqual(names(directory), names(native)) {
                t.Fatalf("directory: %v\nGit: %v", names(directory), names(native))
            }
        })
    }
}

func TestLinksDoNotUploadExcludedOrExternalTargets(t *testing.T) {
    root := t.TempDir()
    put(t, root, "src/中文 文件.py", "data")
    put(t, root, ".env", "SECRET=not-uploaded")
    outside := t.TempDir()
    put(t, outside, "private", "private")
    for name, target := range map[string]string{"relative.py": "src/中文 文件.py", "absolute.py": filepath.Join(root, "src/中文 文件.py"), "src-link": "src", "chain.py": "relative.py", "secret": ".env", "outside": outside, "broken": "missing", "root-link": "."} {
        testutil.Symlink(t, target, filepath.Join(root, name))
    }
    p, err := Select(context.Background(), root, SelectOptions{})
    if err != nil {
        t.Fatal(err)
    }
    want := []string{"chain.py", "relative.py", "src-link", "src/中文 文件.py"}
    if !reflect.DeepEqual(names(p), want) {
        t.Fatalf("%v, excluded=%+v", names(p), p.Excluded)
    }
    for _, file := range p.Files {
        if file.Kind == "symlink" && (filepath.IsAbs(file.Link) || file.Link == "") {
            t.Fatal(file)
        }
    }
}

func TestCustomExclusionsOutputsAndPrivateState(t *testing.T) {
    root := t.TempDir()
    for _, file := range []string{"train.py", "outputs/config.py", "results/weights.pt", "private/config.toml", "x/cache/code.py", "cache/code.py", "keep.txt", "docs/readme.md"} {
        put(t, root, file, "data")
    }
    options := SelectOptions{Exclude: []string{"/cache/"}, Outputs: []string{"results/"}, PrivatePaths: []string{filepath.Join(root, "private"), filepath.Join(t.TempDir(), "unrelated")}}
    p, err := Select(context.Background(), root, options)
    if err != nil {
        t.Fatal(err)
    }
    if !reflect.DeepEqual(names(p), []string{"docs/readme.md", "keep.txt", "outputs/config.py", "train.py", "x/cache/code.py"}) {
        t.Fatal(names(p))
    }
    if options.Outputs[0] != "results/" {
        t.Fatal("mutated caller options")
    }
    for _, o := range []SelectOptions{{Exclude: []string{"!"}}, {Exclude: []string{""}}, {Exclude: []string{"data\n!data"}}, {Outputs: []string{"."}}, {Outputs: []string{"../outside"}}, {Outputs: []string{"/tmp"}}, {SharedDirs: []string{"../escape"}}} {
        _, err := Select(context.Background(), root, o)
        var f *fault.Error
        if !errors.As(err, &f) || f.Code != "BAD_CONFIG" {
            t.Fatalf("%+v: %v", o, err)
        }
    }
}

func TestSelectRejectsNestedAndOverlappingSharedDirs(t *testing.T) {
    root := t.TempDir()
    put(t, root, "outputs/raw/input", "persistent")
    put(t, root, "outputs-other/sub/result", "generated")
    put(t, root, "train.py", "source")
    for _, tc := range []struct {
        name    string
        shared  string
        outputs []string
        reason  string
    }{
        {name: "nested", shared: "outputs/raw", reason: "invalid_value"},
        {name: "default", shared: "outputs/", reason: "conflicting_arguments"},
        {name: "same", shared: "outputs", outputs: []string{"outputs"}, reason: "conflicting_arguments"},
        {name: "beneath", shared: "outputs", outputs: []string{"outputs/sub"}, reason: "conflicting_arguments"},
        {name: "disjoint", shared: "outputs/", outputs: []string{"outputs-other/sub"}},
    } {
        t.Run(tc.name, func(t *testing.T) {
            plan, err := Select(context.Background(), root, SelectOptions{SharedDirs: []string{tc.shared}, Outputs: tc.outputs})
            if tc.reason == "" {
                if err != nil || !slices.Equal(names(plan), []string{"train.py"}) {
                    t.Fatalf("plan=%+v err=%v", plan, err)
                }
                return
            }
            var f *fault.Error
            if !errors.As(err, &f) || f.Message != "invalid_shared_dir" || f.Input == nil || f.Input.Argument != "shared_dirs" || f.Input.Reason != tc.reason {
                t.Fatalf("want shared_dirs %s, got %v", tc.reason, err)
            }
        })
    }
}

func TestNegationPatternsLoafTomlAndSecretProtection(t *testing.T) {
    root := t.TempDir()
    for _, file := range []string{
        "train.py",
        "loaf.toml",
        ".loaf/state.sqlite3",
        ".env",
        "data/drop.csv",
        "data/keep.csv",
        "init.pt",
        "other.pt",
        "notes.csv",
        "important.csv",
    } {
        put(t, root, file, "data")
    }
    p, err := Select(context.Background(), root, SelectOptions{
        Exclude: []string{"*.csv", "!important.csv", "data/*", "!data/keep.csv", "!init.pt", "!.env", "!loaf.toml", "!.loaf"},
    })
    if err != nil {
        t.Fatal(err)
    }
    want := []string{"data/keep.csv", "important.csv", "init.pt", "train.py"}
    if !reflect.DeepEqual(names(p), want) {
        t.Fatalf("got %v, want %v (excluded=%+v)", names(p), want, p.Excluded)
    }
}

func TestGitSubmoduleSkippedGracefully(t *testing.T) {
    isolation(t)
    root := t.TempDir()
    git(t, root, "init", "-q")
    put(t, root, "train.py", "print(1)")
    put(t, root, "third_party/sub/lib.py", "inside submodule")
    git(t, root, "add", "train.py")
    // Record third_party/sub as a gitlink (mode 160000), just like a Git submodule.
    git(t, root, "update-index", "--add", "--cacheinfo", "160000,1111111111111111111111111111111111111111,third_party/sub")

    p, err := Select(context.Background(), root, SelectOptions{})
    if err != nil {
        t.Fatalf("submodule should be skipped, got error: %v", err)
    }
    if !reflect.DeepEqual(names(p), []string{"train.py"}) {
        t.Fatalf("got files %v, want [train.py]", names(p))
    }
    found := false
    for _, ex := range p.Excluded {
        if ex.Path == "third_party/sub/" && ex.Reason == "submodule" {
            found = true
        }
    }
    if !found {
        t.Fatalf("missing submodule exclusion record: %+v", p.Excluded)
    }
}

func TestNonDryRunSkipsGitCheckIgnore(t *testing.T) {
    isolation(t)
    root := t.TempDir()
    git(t, root, "init", "-q")
    put(t, root, ".gitignore", "*.log\n")
    put(t, root, "train.py", "ok")
    put(t, root, "skip.log", "ignored")
    git(t, root, "add", ".gitignore", "train.py")

    fast, err := Select(context.Background(), root, SelectOptions{DryRun: false})
    if err != nil {
        t.Fatal(err)
    }
    foundFast := false
    for _, ex := range fast.Excluded {
        if ex.Path == "skip.log" && ex.Reason == "gitignore" {
            foundFast = true
            if ex.Rule != "" {
                t.Fatalf("non-dry-run ran git check-ignore attribution: %+v", ex)
            }
        }
    }
    if !foundFast {
        t.Fatalf("skip.log not excluded in non-dry-run: %+v", fast.Excluded)
    }

    dry, err := Select(context.Background(), root, SelectOptions{DryRun: true})
    if err != nil {
        t.Fatal(err)
    }
    foundDry := false
    for _, ex := range dry.Excluded {
        if ex.Path == "skip.log" && ex.Reason == "gitignore" && strings.Contains(ex.Rule, "*.log") {
            foundDry = true
        }
    }
    if !foundDry {
        t.Fatalf("dry-run missing git check-ignore attribution: %+v", dry.Excluded)
    }
}

func TestLargeFileGuardTop5AllowLargeAndSharedDirs(t *testing.T) {
    root := t.TempDir()
    put(t, root, "small.py", "12345")
    // Default policy exposes 50 MiB / 200 MiB when zero.
    defaultPlan, err := Select(context.Background(), root, SelectOptions{})
    if err != nil {
        t.Fatal(err)
    }
    if defaultPlan.Policy.MaxFileSizeBytes != config.DefaultMaxSyncFileBytes || defaultPlan.Policy.MaxTotalSizeBytes != config.DefaultMaxSyncTotalBytes {
        t.Fatalf("unexpected default size limits: %+v", defaultPlan.Policy)
    }

    // Create 6 files of distinct sizes (each <= 100 bytes except huge.bin) plus a large file in a shared dir.
    put(t, root, "shared_data/massive.bin", strings.Repeat("s", 5000))
    put(t, root, "a.bin", strings.Repeat("a", 60))
    put(t, root, "b.bin", strings.Repeat("b", 50))
    put(t, root, "c.bin", strings.Repeat("c", 40))
    put(t, root, "d.bin", strings.Repeat("d", 30))
    put(t, root, "e.bin", strings.Repeat("e", 20))
    put(t, root, "f.bin", strings.Repeat("f", 10))

    // Single-file limit triggered (max 55 bytes), shared_data auto-excluded so it does not trigger.
    _, err = Select(context.Background(), root, SelectOptions{
        SharedDirs:        []string{"shared_data"},
        MaxFileSizeBytes:  55,
        MaxTotalSizeBytes: 1000,
    })
    var f *fault.Error
    if !errors.As(err, &f) || f.Code != "SYNC_TOO_LARGE" || f.Message != "sync_too_large" || f.Hint != "sync_too_large_hint" {
        t.Fatalf("expected SYNC_TOO_LARGE, got %v", err)
    }
    top, ok := f.Params["TopFiles"].([]File)
    if !ok || len(top) != 5 {
        t.Fatalf("expected Top-5 files in Params, got %#v", f.Params["TopFiles"])
    }
    wantOrder := []string{"a.bin", "b.bin", "c.bin", "d.bin", "e.bin"}
    for i, path := range wantOrder {
        if top[i].Path != path {
            t.Fatalf("TopFiles[%d] = %+v, want %s", i, top[i], path)
        }
    }
    detail, _ := f.Params["Detail"].(string)
    for _, path := range wantOrder {
        if !strings.Contains(detail, path) {
            t.Fatalf("Detail missing %s:\n%s", path, detail)
        }
    }
    if strings.Contains(detail, "shared_data/massive.bin") {
        t.Fatalf("shared dir file leaked into large-file guard:\n%s", detail)
    }

    // Total limit triggered (each file <= 100 bytes, total 215 bytes > 150 bytes).
    _, err = Select(context.Background(), root, SelectOptions{
        SharedDirs:        []string{"shared_data"},
        MaxFileSizeBytes:  100,
        MaxTotalSizeBytes: 150,
    })
    if !errors.As(err, &f) || f.Code != "SYNC_TOO_LARGE" {
        t.Fatalf("expected total SYNC_TOO_LARGE, got %v", err)
    }

    // AllowLarge bypasses both limits cleanly while keeping SharedDirs excluded.
    allowed, err := Select(context.Background(), root, SelectOptions{
        SharedDirs:        []string{"shared_data"},
        MaxFileSizeBytes:  55,
        MaxTotalSizeBytes: 150,
        AllowLarge:        true,
    })
    if err != nil || !allowed.Policy.AllowLarge {
        t.Fatalf("AllowLarge failed: %+v %v", allowed, err)
    }
    for _, file := range allowed.Files {
        if strings.HasPrefix(file.Path, "shared_data") {
            t.Fatalf("shared dir was not excluded: %+v", file)
        }
    }
}

func TestProjectSubdirectoryAndCanceledSelection(t *testing.T) {
    isolation(t)
    repo := t.TempDir()
    git(t, repo, "init", "-q")
    put(t, repo, "outside.py", "outside")
    put(t, repo, "project/train.py", "inside")
    git(t, repo, "add", ".")
    p, err := Select(context.Background(), filepath.Join(repo, "project"), SelectOptions{})
    if err != nil || !reflect.DeepEqual(names(p), []string{"train.py"}) {
        t.Fatal(p, err)
    }
    ctx, cancel := context.WithCancel(context.Background())
    cancel()
    if _, err := Select(ctx, t.TempDir(), SelectOptions{}); !errors.Is(err, context.Canceled) {
        t.Fatal(err)
    }
}

func TestSelectionIncludesLiteralUnusualNames(t *testing.T) {
    root := t.TempDir()
    want := []string{"#hash.py", "-flag.py", ";semi.py", "line\nbreak.py", "name[1]*?.py", "中文 文件.py"}
    if runtime.GOOS == "windows" {
        want = slices.DeleteFunc(want, func(name string) bool { return !wire.WindowsOutputPath(name) })
    }
    for _, name := range want {
        put(t, root, name, "data")
    }
    p, err := Select(context.Background(), root, SelectOptions{})
    if err != nil || !reflect.DeepEqual(names(p), want) {
        t.Fatal(names(p), err)
    }
}

func TestDisablingGitignoreKeepsLoafExclusions(t *testing.T) {
    for _, repository := range []bool{false, true} {
        root := t.TempDir()
        if repository {
            git(t, root, "init", "-q")
        }
        put(t, root, ".gitignore", "ignored/\n*.local\n")
        put(t, root, "ignored/required.py", "needed at runtime")
        put(t, root, "config.local", "configuration")
        put(t, root, ".env", "secret")
        put(t, root, ".venv/python", "environment")
        put(t, root, "outputs/result", "output")
        put(t, root, "custom.tmp", "custom")
        no := false
        plan, err := Select(context.Background(), root, SelectOptions{RespectGitignore: &no, Exclude: []string{"*.tmp"}})
        if err != nil || !reflect.DeepEqual(names(plan), []string{".gitignore", "config.local", "ignored/required.py"}) || plan.Source != "directory" || plan.Policy.RespectGitignore {
            t.Fatal(repository, names(plan), err)
        }
    }
}
