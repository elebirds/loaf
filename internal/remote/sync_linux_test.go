package remote

import (
    "bytes"
    "context"
    "errors"
    "os"
    "path/filepath"
    "strings"
    "testing"

    remotestate "github.com/elebirds/loaf/internal/state/remote"
    "github.com/elebirds/loaf/internal/wire"
)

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

func TestCacheFailureBlocksNewStartsAndCanBeRepaired(t *testing.T) {
    root := managedRoot(t)
    err := updateCache(root, "project", func(cache string, _ *os.File) error {
        writeSource(t, cache, "train.py", "half written")
        return errors.New("TRANSFER_FAILED")
    }, nil)
    expectCode(t, err, "TRANSFER_FAILED")
    state, err := loadCacheState(root)
    if err != nil || state == nil || state.Complete {
        t.Fatal(state, err)
    }
    startRequest := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "start", Root: root, ProjectID: "project", RunID: "blocked", Args: []string{"/bin/true"}}
    _, err = Handle(startRequest)
    expectCode(t, err, "BAD_ACTION")
    if _, err := os.Stat(filepath.Join(root, "runs", "blocked")); !errors.Is(err, os.ErrNotExist) {
        t.Fatal("created a run from removed start action")
    }
    // A copyWork/afterSync failure after a complete sync must keep sync_state=true.
    err = updateCache(root, "project", func(cache string, _ *os.File) error {
        writeSource(t, cache, "train.py", "complete")
        return nil
    }, func(string) error {
        return errors.New("COPY_FAILED")
    })
    expectCode(t, err, "COPY_FAILED")
    state, stateErr := loadCacheState(root)
    if stateErr != nil || state == nil || !state.Complete {
        t.Fatalf("afterSync failure corrupted sync_state: state=%+v err=%v", state, stateErr)
    }
}

func TestCacheLockCoversReceptionAndSourceCopyEntry(t *testing.T) {
    root := managedRoot(t)
    err := updateCache(root, "project", func(cache string, _ *os.File) error {
        expectCode(t, updateCache(root, "project", func(string, *os.File) error { t.Fatal("concurrent receiver entered"); return nil }, nil), "PROJECT_BUSY")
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
    expectCode(t, updateCache(root, "project", func(string, *os.File) error { t.Fatal("ignored an unknown format"); return nil }, nil), "BAD_FORMAT")
    // A writer must refuse the unknown schema before changing any table.
    if _, err := loadCacheState(root); err == nil {
        t.Fatal("changed unknown schema")
    }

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
    if err := os.RemoveAll(filepath.Join(root, "cache")); err != nil {
        t.Fatal(err)
    }
    outside := t.TempDir()
    if err := os.Symlink(outside, filepath.Join(root, "cache")); err != nil {
        t.Fatal(err)
    }
    expectCode(t, updateCache(root, "project", func(string, *os.File) error { t.Fatal("followed cache symlink"); return nil }, nil), "UNSAFE_PATH")
}

func TestEnsureSharedDirsCreatesRelativeSymlinksAndRejectsConflicts(t *testing.T) {
    root := managedRoot(t)
    work := filepath.Join(root, "runs", "r1", "work")
    if err := os.MkdirAll(filepath.Join(work, "empty_dir"), 0700); err != nil {
        t.Fatal(err)
    }
    writeSource(t, work, "populated/file.txt", "synced-content")
    writeSource(t, work, "regular_file", "keep-file")
    if err := os.Symlink("/tmp/other", filepath.Join(work, "other_link")); err != nil {
        t.Fatal(err)
    }

    if err := ensureSharedDirs(root, work, []string{".venv", "data/datasets", "empty_dir"}); err != nil {
        t.Fatal(err)
    }
    // Second call must be idempotent.
    if err := ensureSharedDirs(root, work, []string{".venv", "data/datasets", "empty_dir"}); err != nil {
        t.Fatal(err)
    }

    for _, rel := range []string{".venv", "data/datasets", "empty_dir"} {
        wantTarget := filepath.Join(root, "shared", filepath.FromSlash(rel))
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
    for _, bad := range []string{"../escape", "/abs/path", "."} {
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
