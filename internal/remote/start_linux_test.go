package remote

import (
    "bytes"
    "encoding/json"
    "os"
    "path/filepath"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

func TestStartActionRemovedAndDuplicateLaunchContention(t *testing.T) {
    root := managedRoot(t)
    removed := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Action: "start", Root: root, ProjectID: "project", RunID: "legacy", Args: []string{"/bin/true"}}
    data, err := json.Marshal(removed)
    if err != nil {
        t.Fatal(err)
    }
    var out bytes.Buffer
    exit := Serve(bytes.NewReader(data), &out)
    var resp wire.Response
    if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
        t.Fatal(out.String(), err)
    }
    if exit != 1 || resp.OK || resp.Error == nil || resp.Error.Code != "BAD_ACTION" {
        t.Fatalf("expected BAD_ACTION for removed start action, got exit=%d %s", exit, out.String())
    }

    // Contended launch returns retained terminal record for identical execution,
    // and rejects conflicting execution with RUN_EXISTS without mutating record.
    req := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Action: "launch", Root: root, ProjectID: "project", RunID: "duplicate", Args: []string{"/bin/true"}}
    dir := filepath.Join(root, "runs", req.RunID)
    if err := os.Mkdir(dir, 0700); err != nil {
        t.Fatal(err)
    }
    code := 7
    now := time.Now().UTC()
    if err := seedRecord(dir, &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: req, Status: "failed", Phase: "command", CreatedAt: now.Add(-time.Second), CompletedAt: &now, ExitCode: &code}); err != nil {
        t.Fatal(err)
    }
    original, err := recordBytes(dir)
    if err != nil {
        t.Fatal(err)
    }
    launchLock, err := os.OpenFile(filepath.Join(dir, "launch.lock"), os.O_CREATE|os.O_RDWR, 0600)
    if err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { launchLock.Close() })
    if err := unix.Flock(int(launchLock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
        t.Fatal(err)
    }

    data, _ = json.Marshal(req)
    out.Reset()
    exit = Serve(bytes.NewReader(data), &out)
    resp = wire.Response{}
    if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
        t.Fatal(out.String(), err)
    }
    if exit != 0 || !resp.OK || resp.Record == nil || resp.Record.Status != "failed" || resp.Record.ExitCode == nil || *resp.Record.ExitCode != 7 {
        t.Fatalf("lost retained result on contended launch: exit=%d %s", exit, out.String())
    }

    conflict := req
    conflict.Args = []string{"/bin/false"}
    _, err = Handle(conflict)
    expectCode(t, err, "RUN_EXISTS")

    after, err := recordBytes(dir)
    if err != nil || !bytes.Equal(after, original) {
        t.Fatal("duplicate launch changed retained record", err)
    }

    // Launch must reject unstarted copying and contended prepared runs instead of returning OK.
    copyDir := filepath.Join(root, "runs", "copying_run")
    if err := os.Mkdir(copyDir, 0700); err != nil {
        t.Fatal(err)
    }
    copyReq := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Action: "launch", Root: root, ProjectID: "project", RunID: "copying_run", Args: []string{"/bin/true"}}
    if err := seedRecord(copyDir, &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: root, ProjectID: "project", RunID: "copying_run"}, Status: "starting", Phase: "copying", CreatedAt: now}); err != nil {
        t.Fatal(err)
    }
    _, err = Handle(copyReq)
    expectCode(t, err, "COPY_FAILED")

    prepDir := filepath.Join(root, "runs", "prepared_contended")
    if err := os.Mkdir(prepDir, 0700); err != nil {
        t.Fatal(err)
    }
    prepReq := wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Action: "launch", Root: root, ProjectID: "project", RunID: "prepared_contended", Args: []string{"/bin/true"}}
    if err := seedRecord(prepDir, &wire.RunRecord{FormatVersion: wire.FormatVersion, Request: wire.Request{FormatVersion: wire.FormatVersion, Version: wire.Version, Root: root, ProjectID: "project", RunID: "prepared_contended"}, Status: "starting", Phase: "prepared", CreatedAt: now}); err != nil {
        t.Fatal(err)
    }
    prepLock, err := os.OpenFile(filepath.Join(prepDir, "launch.lock"), os.O_CREATE|os.O_RDWR, 0600)
    if err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { prepLock.Close() })
    if err := unix.Flock(int(prepLock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
        t.Fatal(err)
    }
    _, err = Handle(prepReq)
    expectCode(t, err, "SUBMISSION_UNKNOWN")
}
