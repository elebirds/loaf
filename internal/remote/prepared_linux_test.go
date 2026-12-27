package remote

import (
    "context"
    "os"
    "path/filepath"
    "testing"

    "github.com/elebirds/loaf/internal/wire"
)

func TestPreparedCopyUsesTheReceivingLockAndNeverReadsLaterCache(t *testing.T) {
    root := managedRoot(t)
    req := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "launch", Root: root, ProjectID: "project", RunID: "prepared"}
    err := updateCache(t.Context(), root, "project", func(_, cache string, _ *activityLock) error {
        writeSource(t, cache, "source", "first")
        return nil
    }, func(root string) error {
        dir, err := runPath(req)
        if err != nil {
            return err
        }
        _, err = copyWork(context.Background(), req, dir)
        if err != nil {
            return err
        }
        _, err = lockProject(root)
        expectCode(t, err, "PROJECT_BUSY")
        return nil
    })
    if err != nil {
        t.Fatal(err)
    }
    writeSource(t, wire.ProjectStateDir(root), "cache/source", "later")
    dir := wire.RunDir(root, req.RunID)
    data, err := os.ReadFile(filepath.Join(dir, "work/source"))
    if err != nil || string(data) != "first" {
        t.Fatal(string(data), err)
    }
    r, err := read(dir)
    if err != nil || r.Phase != "prepared" {
        t.Fatal(r, err)
    }
    _, err = copyWork(context.Background(), req, dir)
    expectCode(t, err, "RUN_EXISTS")
    req.Args = []string{"/bin/true"}
    req.Env = map[string]string{"BAD=KEY": "x"}
    _, err = Handle(req)
    expectCode(t, err, "BAD_ENV")
    r, _ = read(dir)
    if r.Phase != "prepared" {
        t.Fatal("failed validation consumed ready copy")
    }
}
