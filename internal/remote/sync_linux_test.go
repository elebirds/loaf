package remote

import (
    "bytes"
    "context"
    "errors"
    "io"
    "os"
    "os/exec"
    "path/filepath"
    "strings"
    "testing"

    remotestate "github.com/elebirds/loaf/internal/state/remote"
    "github.com/elebirds/loaf/internal/wire"
)

func TestUploadReceiverFixture(t *testing.T) {
    if os.Getenv("LOAF_TEST_UPLOAD_RECEIVER") != "1" {
        return
    }
    for i, arg := range os.Args {
        if arg == "--" {
            os.Exit(UploadReceive(os.Stdin, os.Stdout, os.Stderr, os.Args[i+1:]))
        }
    }
    t.Fatal("missing receiver args")
}

func TestNativeSharedUploadMergesWithoutCrossingMount(t *testing.T) {
    rsync, err := exec.LookPath("rsync")
    if err != nil {
        t.Skip("system rsync is unavailable")
    }
    t.Setenv("LOAF_TEST_UPLOAD_RECEIVER", "1")
    t.Setenv("HOME", t.TempDir())
    root, outside, src := managedRoot(t), t.TempDir(), t.TempDir()
    if err := updateCache(t.Context(), root, "project", func(_, cache string, _ *activityLock) error {
        writeSource(t, cache, "input", "cached")
        return nil
    }, nil); err != nil {
        t.Fatal(err)
    }
    shared := filepath.Join(root, "weights")
    fixture := filepath.Join(t.TempDir(), "ssh")
    if err := os.WriteFile(fixture, []byte("#!/bin/sh\nshift\nexec /bin/sh -c \"$*\"\n"), 0700); err != nil {
        t.Fatal(err)
    }
    self, err := os.Executable()
    if err != nil {
        t.Fatal(err)
    }
    quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
    remote := quote(self) + " -test.run '^TestUploadReceiverFixture$' -- " + quote(wire.Version) + " " + quote(root) + " project weights --"
    upload := func(source string) {
        t.Helper()
        cmd := exec.CommandContext(t.Context(), rsync, "-rlptc", "--safe-links", "--out-format=LOAF_CHANGE:%i", "--rsync-path="+remote, "-e", fixture, "--", source, "fixture:shared")
        if out, err := cmd.CombinedOutput(); err != nil {
            t.Fatalf("native upload: %v\n%s", err, out)
        }
    }
    writeSource(t, src, "single.pt", "first")
    upload(filepath.Join(src, "single.pt")) // Creates the shared mount.
    writeSource(t, shared, "retained.pt", "keep")
    writeSource(t, root, "sibling/existing", "sibling")
    writeSource(t, outside, "record", "outside")
    if err := os.Symlink(outside, filepath.Join(shared, "nested")); err != nil {
        t.Fatal(err)
    }
    writeSource(t, src, "nested/record", "fresh")
    writeSource(t, src, "nested/with space 中文", "file")
    if err := os.Symlink("nested/record", filepath.Join(src, "latest")); err != nil {
        t.Fatal(err)
    }
    upload(src + "/")
    for name, want := range map[string]string{
        filepath.Join(shared, "single.pt"):                          "first",
        filepath.Join(shared, "retained.pt"):                        "keep",
        filepath.Join(shared, "nested", "record"):                   "fresh",
        filepath.Join(shared, "nested", "with space 中文"):            "file",
        filepath.Join(shared, "latest"):                             "fresh",
        filepath.Join(outside, "record"):                            "outside",
        filepath.Join(root, "sibling", "existing"):                  "sibling",
        filepath.Join(wire.ProjectStateDir(root), "cache", "input"): "cached",
    } {
        if data, err := os.ReadFile(name); err != nil || string(data) != want {
            t.Errorf("%s = %q, want %q: %v", name, data, want, err)
        }
    }
}

func TestSharedUploadRejectsUnsafeReceiversAndHoldsActivityLocks(t *testing.T) {
    t.Setenv("HOME", t.TempDir())
    root, outside := managedRoot(t), t.TempDir()
    receive := func(root, dir, option, dest string) error {
        return uploadReceive(strings.NewReader(""), io.Discard, io.Discard,
            []string{wire.Version, root, "project", dir, "--", "--server", option, ".", dest})
    }
    newRoot := filepath.Join(t.TempDir(), "must-not-create")
    for _, option := range []string{"--delete", "--delete-before", "--delete-excluded", "--sender", "--keep-dirlinks", "--inplace", "-L", "-e.sh/bin"} {
        expectCode(t, receive(newRoot, "data", option, "shared"), "BAD_RECEIVER")
    }
    expectCode(t, receive(newRoot, "data", "-rp", "sibling"), "BAD_RECEIVER")
    expectCode(t, receive(newRoot, "../data", "-rp", "shared"), "UNSAFE_PATH")
    if _, err := os.Stat(newRoot); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("invalid receiver touched project root", err)
    }
    lock, err := lockProject(root)
    if err != nil {
        t.Fatal(err)
    }
    expectCode(t, receive(root, "data", "-rp", "shared"), "PROJECT_BUSY")
    lock.Close()
    machineLock, err := lockMachineActivity(true)
    if err != nil {
        t.Fatal(err)
    }
    expectCode(t, receive(root, "data", "-rp", "shared"), "PROJECT_BUSY")
    machineLock.Close()
    expectCode(t, receive(root, ".loaf", "-rp", "shared"), "UNSAFE_PATH")
    if err := os.Symlink(outside, filepath.Join(root, "data")); err != nil {
        t.Fatal(err)
    }
    expectCode(t, receive(root, "data", "-rp", "shared"), "UNSAFE_PATH")
    if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
        t.Fatal("receiver wrote through a symlink", entries, err)
    }
}

func expectCode(t *testing.T, err error, code string) {
    t.Helper()
    if err == nil || err.Error() != code {
        t.Fatalf("want %s, got %v", code, err)
    }
}

func writeSource(t *testing.T, root, name, text string) {
    t.Helper()
    file := filepath.Join(root, name)
    if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(file, []byte(text), 0600); err != nil {
        t.Fatal(err)
    }
}

func TestInitializeOnlyOwnedOrEmptyDirectories(t *testing.T) {
    parent := t.TempDir()
    root := filepath.Join(parent, "new", "项目 space")
    got, err := initProject(root, "project")
    if err != nil || got != root {
        t.Fatal(got, err)
    }
    info, err := os.Stat(remotestate.Path(root))
    if err != nil || info.Mode().Perm() != 0600 {
        t.Fatal(info, err)
    }
    if _, err := initProject(root, "project"); err != nil {
        t.Fatal(err)
    }
    _, err = initProject(root, "other")
    expectCode(t, err, "PROJECT_MISMATCH")
    foreign := filepath.Join(parent, "existing")
    writeSource(t, foreign, "research.py", "do not delete")
    _, err = initProject(foreign, "project")
    expectCode(t, err, "PROJECT_UNOWNED")
    if _, err := os.Stat(remotestate.Path(foreign)); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("claimed a foreign directory")
    }
    home, _ := os.UserHomeDir()
    for _, path := range []string{"/", home, parent + "/../escape", "relative", parent + "/bad\nname"} {
        _, err := initProject(path, "project")
        expectCode(t, err, "UNSAFE_PATH")
    }
    link := filepath.Join(parent, "linked")
    if err := os.Symlink(foreign, link); err != nil {
        t.Fatal(err)
    }
    // Same-owner symlinked ancestor (like /root/autodl-tmp) is allowed when target child is empty.
    gotLink, err := initProject(filepath.Join(link, "child"), "project")
    if err != nil || gotLink != filepath.Join(link, "child") {
        t.Fatalf("same-owner symlinked parent should succeed: got=%q err=%v", gotLink, err)
    }
    // Symlinks escaping to / or $HOME or dangling symlinks are still rejected.
    escapeRoot := filepath.Join(parent, "escape-root")
    if err := os.Symlink("/", escapeRoot); err != nil {
        t.Fatal(err)
    }
    _, err = initProject(filepath.Join(escapeRoot, "child"), "project")
    expectCode(t, err, "UNSAFE_PATH")
    escapeHome := filepath.Join(parent, "escape-home")
    if err := os.Symlink(home, escapeHome); err != nil {
        t.Fatal(err)
    }
    _, err = initProject(filepath.Join(escapeHome, "child"), "project")
    expectCode(t, err, "UNSAFE_PATH")
    dangling := filepath.Join(parent, "dangling")
    if err := os.Symlink(filepath.Join(parent, "missing-target"), dangling); err != nil {
        t.Fatal(err)
    }
    _, err = initProject(filepath.Join(dangling, "child"), "project")
    expectCode(t, err, "UNSAFE_PATH")
}

func TestProjectStateStaysOutsideTheEditableTree(t *testing.T) {
    base := t.TempDir()
    for _, name := range []string{"project-a", "project-b"} {
        root := filepath.Join(base, name)
        if _, err := initProject(root, name); err != nil {
            t.Fatal(err)
        }
        if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
            t.Fatal("control files in editable checkout", entries, err)
        }
        if got := remotestate.Path(root); got != filepath.Join(base, ".loaf", name, "state.sqlite3") {
            t.Fatal(got)
        }
    }
    // Neither an unrelated directory nor a symlink may be claimed as state.
    foreign := filepath.Join(base, ".loaf", "foreign")
    writeSource(t, foreign, "keep", "user data")
    if _, err := initProject(filepath.Join(base, "foreign"), "foreign"); err == nil {
        t.Fatal("claimed unrelated state")
    }
    if data, err := os.ReadFile(filepath.Join(foreign, "keep")); err != nil || string(data) != "user data" {
        t.Fatal(string(data), err)
    }
    root := filepath.Join(base, "project-a")
    parent := filepath.Join(base, ".loaf")
    if err := os.Rename(parent, parent+".original"); err != nil {
        t.Fatal(err)
    }
    if err := os.Symlink(parent+".original", parent); err != nil {
        t.Fatal(err)
    }
    _, err := initProject(root, "project-a")
    expectCode(t, err, "BAD_FORMAT")
    _, err = remotestate.Open(root, false)
    expectCode(t, err, "BAD_FORMAT")
}

func TestMovedCheckoutCannotReceiveFilesOrSharedLinks(t *testing.T) {
    root := filepath.Join(t.TempDir(), "vision")
    if _, err := initProject(root, "project"); err != nil {
        t.Fatal(err)
    }
    if err := os.Rename(root, root+".saved"); err != nil {
        t.Fatal(err)
    }
    _, err := initProject(root, "project")
    expectCode(t, err, "UNSAFE_PATH")
    if err := os.Mkdir(root, 0700); err != nil {
        t.Fatal("Loaf recreated the missing checkout", err)
    }
    _, err = initProject(root, "project")
    expectCode(t, err, "PROJECT_UNOWNED")
    expectCode(t, ensureSharedDirs(root, t.TempDir(), []string{"data"}), "PROJECT_UNOWNED")
    if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
        t.Fatal("modified a replacement directory", entries, err)
    }
}

func TestOnlySuccessfulTransferCanPrepareWork(t *testing.T) {
    root := managedRoot(t)
    err := updateCache(t.Context(), root, "project", func(_, cache string, _ *activityLock) error {
        writeSource(t, cache, "train.py", "half written")
        return errors.New("TRANSFER_FAILED")
    }, func(string) error {
        t.Fatal("tried to prepare work from a failed transfer")
        return nil
    })
    expectCode(t, err, "TRANSFER_FAILED")
    err = updateCache(t.Context(), root, "project", func(_, cache string, _ *activityLock) error {
        writeSource(t, cache, "train.py", "complete")
        return nil
    }, func(string) error {
        return errors.New("COPY_FAILED")
    })
    expectCode(t, err, "COPY_FAILED")
    if b, err := os.ReadFile(filepath.Join(wire.ProjectStateDir(root), "cache", "train.py")); err != nil || string(b) != "complete" {
        t.Fatalf("copy failure changed synced inputs: %q %v", b, err)
    }
}

func TestCacheLockCoversReceptionAndSourceCopyEntry(t *testing.T) {
    root := managedRoot(t)
    err := updateCache(t.Context(), root, "project", func(_, cache string, _ *activityLock) error {
        _, err := lockProject(root)
        expectCode(t, err, "PROJECT_BUSY")
        writeSource(t, cache, "train.py", "complete")
        return nil
    }, func(root string) error {
        _, err := lockProject(root)
        expectCode(t, err, "PROJECT_BUSY")
        return nil
    })
    if err != nil {
        t.Fatal(err)
    }
    lock, err := lockProject(root)
    if err != nil {
        t.Fatal("lock not released", err)
    }
    lock.Close()
}

func TestUnrecognizedCacheFormatIsPreserved(t *testing.T) {
    root := managedRoot(t)
    testSQL(t, root, "PRAGMA user_version=99")
    expectCode(t, updateCache(t.Context(), root, "project", func(string, string, *activityLock) error { t.Fatal("ignored an unknown format"); return nil }, nil), "BAD_FORMAT")
}

func TestReceiverChecksContextAndDestinationWithoutReadingTheStream(t *testing.T) {
    root := managedRoot(t)
    for _, args := range [][]string{
        {}, {wire.Version, root, "project", "--server", "--sender", "-rlptc", ".", "cache"},
        {wire.Version, root, "project", "--server", "-rlptc", ".", "../elsewhere"},
        {"other-version", root, "project", "--server", "-rlptc", ".", "cache"},
    } {
        var out, diagnostic bytes.Buffer
        if Receive(strings.NewReader("opaque rsync bytes"), &out, &diagnostic, args) != 1 || out.Len() != 0 || !strings.Contains(diagnostic.String(), "LOAF_SYNC_ERROR:") {
            t.Fatal(args, out.String(), diagnostic.String())
        }
    }
}

func TestCacheDirectoryCannotBeASymlink(t *testing.T) {
    root := managedRoot(t)
    if err := os.RemoveAll(filepath.Join(wire.ProjectStateDir(root), "cache")); err != nil {
        t.Fatal(err)
    }
    outside := t.TempDir()
    if err := os.Symlink(outside, filepath.Join(wire.ProjectStateDir(root), "cache")); err != nil {
        t.Fatal(err)
    }
    expectCode(t, updateCache(t.Context(), root, "project", func(string, string, *activityLock) error { t.Fatal("followed cache symlink"); return nil }, nil), "UNSAFE_PATH")
}

func TestEnsureSharedDirsCreatesRelativeSymlinksAndRejectsConflicts(t *testing.T) {
    root := managedRoot(t)
    work := filepath.Join(wire.RunDir(root, "r1"), "work")
    if err := os.MkdirAll(filepath.Join(work, "empty_dir"), 0700); err != nil {
        t.Fatal(err)
    }
    writeSource(t, work, "populated/file.txt", "synced-content")
    writeSource(t, work, "regular_file", "keep-file")
    if err := os.Symlink("/tmp/other", filepath.Join(work, "other_link")); err != nil {
        t.Fatal(err)
    }

    if err := ensureSharedDirs(root, work, []string{".venv", "data", "empty_dir"}); err != nil {
        t.Fatal(err)
    }
    // Second call must be idempotent.
    if err := ensureSharedDirs(root, work, []string{".venv", "data", "empty_dir"}); err != nil {
        t.Fatal(err)
    }

    for _, rel := range []string{".venv", "data", "empty_dir"} {
        wantTarget := filepath.Join(root, filepath.FromSlash(rel))
        info, err := os.Stat(wantTarget)
        if err != nil || !info.IsDir() {
            t.Fatalf("missing shared dir %s: %v", wantTarget, err)
        }
        linkPath := filepath.Join(work, filepath.FromSlash(rel))
        wantRel, err := filepath.Rel(filepath.Dir(linkPath), wantTarget)
        if err != nil {
            t.Fatal(err)
        }
        gotTarget, err := os.Readlink(linkPath)
        if err != nil || gotTarget != wantRel || filepath.IsAbs(gotTarget) {
            t.Fatalf("symlink %s -> %q, want relative %q (err=%v)", linkPath, gotTarget, wantRel, err)
        }
        resolved, err := filepath.EvalSymlinks(linkPath)
        wantReal, _ := filepath.EvalSymlinks(wantTarget)
        if err != nil || resolved != wantReal {
            t.Fatalf("resolved %s -> %q, want %q (err=%v)", linkPath, resolved, wantReal, err)
        }
    }
    // Non-empty synced directory, regular file, and conflicting symlink must fail without clobbering.
    for _, conflict := range []string{"populated", "regular_file", "other_link"} {
        expectCode(t, ensureSharedDirs(root, work, []string{conflict}), "UNSAFE_PATH")
    }
    if info, err := os.Lstat(filepath.Join(work, "populated")); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
        t.Fatalf("populated dir was clobbered: %v %v", info, err)
    }
    if data, err := os.ReadFile(filepath.Join(work, "populated/file.txt")); err != nil || string(data) != "synced-content" {
        t.Fatalf("populated content lost: %q %v", string(data), err)
    }
    if data, err := os.ReadFile(filepath.Join(work, "regular_file")); err != nil || string(data) != "keep-file" {
        t.Fatalf("regular_file clobbered: %q %v", string(data), err)
    }

    // Invalid shared dir paths are rejected.
    for _, bad := range []string{"../escape", "/abs/path", ".", "data/datasets"} {
        expectCode(t, ensureSharedDirs(root, work, []string{bad}), "UNSAFE_PATH")
    }
}

func TestCopyTreeCoWIndependenceSymlinksModeAndCancellation(t *testing.T) {
    src := filepath.Join(t.TempDir(), "src")
    dst := filepath.Join(t.TempDir(), "dst")
    writeSource(t, src, "a/hello.txt", "original")
    writeSource(t, src, "empty.txt", "")
    scriptPath := filepath.Join(src, "bin", "run.sh")
    if err := os.MkdirAll(filepath.Dir(scriptPath), 0700); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho hi\n"), 0755); err != nil {
        t.Fatal(err)
    }
    if err := os.Symlink("hello.txt", filepath.Join(src, "a", "alias.txt")); err != nil {
        t.Fatal(err)
    }

    if err := copyTreeCoW(context.Background(), src, dst); err != nil {
        t.Fatal(err)
    }
    // Verify file contents, executable bit, symlink target, and CoW independence.
    data, err := os.ReadFile(filepath.Join(dst, "a", "hello.txt"))
    if err != nil || string(data) != "original" {
        t.Fatalf("copied data=%q err=%v", string(data), err)
    }
    if err := os.WriteFile(filepath.Join(dst, "a", "hello.txt"), []byte("mutated"), 0600); err != nil {
        t.Fatal(err)
    }
    srcData, err := os.ReadFile(filepath.Join(src, "a", "hello.txt"))
    if err != nil || string(srcData) != "original" {
        t.Fatalf("mutating copy affected source: %q %v", string(srcData), err)
    }
    info, err := os.Stat(filepath.Join(dst, "bin", "run.sh"))
    if err != nil || info.Mode().Perm()&0100 == 0 {
        t.Fatalf("executable mode lost: %v %v", info, err)
    }
    target, err := os.Readlink(filepath.Join(dst, "a", "alias.txt"))
    if err != nil || target != "hello.txt" {
        t.Fatalf("symlink not preserved: %q %v", target, err)
    }

    // Cancellation stops copyTreeCoW promptly.
    canceledCtx, cancel := context.WithCancel(context.Background())
    cancel()
    if err := copyTreeCoW(canceledCtx, src, filepath.Join(t.TempDir(), "canceled")); !errors.Is(err, context.Canceled) {
        t.Fatalf("expected context.Canceled, got %v", err)
    }
}
