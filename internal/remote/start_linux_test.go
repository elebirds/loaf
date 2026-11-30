package remote

import (
    "bytes"
    "encoding/json"
    "net/http"
    "net/http/httptest"
    "os"
    "path/filepath"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/webhook"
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
    req := wire.Request{
        FormatVersion: wire.FormatVersion, Version: wire.Version, Action: "launch",
        Root: root, ProjectID: "project", RunID: "duplicate", Args: []string{"/bin/true"},
        JobKey: "pilot/1", Name: "Baseline", Target: "gpu", MaxRuntimeMillis: 30000, AutoStopDelayMillis: 1500,
        WebhookBearer: "private",
    }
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
    if public := resp.Record.Request; public.JobKey != req.JobKey || public.Name != req.Name || public.Target != req.Target ||
        public.MaxRuntimeMillis != req.MaxRuntimeMillis || public.AutoStopDelayMillis != req.AutoStopDelayMillis ||
        public.WebhookBearer != "" || len(public.Args) != 0 {
        t.Fatalf("unexpected public request: %+v", public)
    }

    for _, modify := range []func(*wire.Request){
        func(r *wire.Request) { r.Args = []string{"/bin/false"} },
        func(r *wire.Request) { r.JobKey += "/different" },
        func(r *wire.Request) { r.Name += " different" },
        func(r *wire.Request) { r.Target += "-different" },
        func(r *wire.Request) { r.MaxRuntimeMillis++ },
        func(r *wire.Request) { r.AutoStopDelayMillis++ },
    } {
        conflict := req
        modify(&conflict)
        _, err = Handle(conflict)
        expectCode(t, err, "RUN_EXISTS")
    }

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

func supervisorFixture(t *testing.T, req wire.Request) (string, *wire.RunRecord) {
    t.Helper()
    req.FormatVersion, req.Version, req.Action = wire.FormatVersion, wire.Version, "launch"
    req.Root, req.ProjectID, req.RunID = managedRoot(t), "project", "supervised"
    dir := filepath.Join(req.Root, "runs", req.RunID)
    if err := os.MkdirAll(filepath.Join(dir, "work"), 0700); err != nil {
        t.Fatal(err)
    }
    record := &wire.RunRecord{
        FormatVersion: wire.FormatVersion, Request: req, Status: "starting", Phase: "starting", CreatedAt: time.Now().UTC(),
    }
    if err := seedRecord(dir, record); err != nil {
        t.Fatal(err)
    }
    return dir, record
}

func TestSuperviseRetainsGroupLeaderUntilDescendantsExit(t *testing.T) {
    // The descendant receives TERM only after the command leader has exited.
    // Its trap must still see the leader as a zombie rather than a free PID.
    descendant := `trap 'read -r pid comm state rest < "/proc/$1/stat"; printf "%s\n" "$state" > leader-state; exit' TERM
touch descendant-ready
while :; do sleep 0.05; done`
    leader := `/bin/sh -c "$1" loaf-descendant "$$" &
while [ ! -f descendant-ready ]; do sleep 0.01; done`
    dir, _ := supervisorFixture(t, wire.Request{
        Args: []string{"/bin/sh", "-c", leader, "loaf-leader", descendant}, MaxRuntimeMillis: 3000,
    })
    if err := Supervise(dir); err != nil {
        t.Fatal(err)
    }
    state, err := os.ReadFile(filepath.Join(dir, "work", "leader-state"))
    if err != nil || string(state) != "Z\n" {
        t.Fatalf("descendant saw leader state %q, want Z: %v", state, err)
    }
    finished, err := read(dir)
    if err != nil || finished.Status != "succeeded" || finished.ExitCode == nil || *finished.ExitCode != 0 {
        t.Fatalf("record=%+v err=%v", finished, err)
    }
}

func TestExecuteRunDrainsPipeAfterLogWriteFails(t *testing.T) {
    dir, record := supervisorFixture(t, wire.Request{
        Args:             []string{"/bin/sh", "-c", "dd if=/dev/zero bs=65536 count=64 2>/dev/null && touch drained"},
        MaxRuntimeMillis: 5000,
    })
    // /dev/full rejects every write with ENOSPC; output exceeds pipe capacity.
    full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
    if err != nil {
        t.Fatal(err)
    }
    defer full.Close()
    if err := executeRun(dir, record, &cappedLogWriter{file: full}, nil); err != nil {
        t.Fatal(err)
    }
    if _, err := os.Stat(filepath.Join(dir, "work", "drained")); err != nil ||
        record.Status != "succeeded" || record.ExitCode == nil || *record.ExitCode != 0 {
        t.Fatalf("log error interrupted workload: record=%+v marker=%v", record, err)
    }
}

func TestSuperviseSendsWebhookAfterSavingTerminalRecordWithoutBearer(t *testing.T) {
    dir, record := supervisorFixture(t, wire.Request{
        Args: []string{"/bin/true"}, JobKey: "pilot/1", Name: "Baseline", Target: "gpu", WebhookBearer: "test-token",
    })
    posted := make(chan webhook.Payload, 1)
    server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
        if req.Method != http.MethodPost || req.Header.Get("Authorization") != "Bearer test-token" {
            t.Errorf("unexpected webhook method or authorization: %s", req.Method)
        }
        saved, err := read(dir)
        if err != nil || saved.Status != "succeeded" || saved.CompletedAt == nil || saved.Request.WebhookBearer != "" {
            t.Errorf("webhook did not see a scrubbed terminal record: %+v (%v)", saved, err)
        }
        var data webhook.Payload
        if err := json.NewDecoder(req.Body).Decode(&data); err != nil {
            t.Error(err)
        }
        select {
        case posted <- data:
        default:
            t.Error("duplicate webhook")
        }
        w.WriteHeader(http.StatusNoContent)
    }))
    defer server.Close()
    transport := http.DefaultTransport
    http.DefaultTransport = server.Client().Transport
    defer func() { http.DefaultTransport = transport }()
    record.Request.WebhookURL = server.URL
    if err := save(dir, record); err != nil {
        t.Fatal(err)
    }
    if err := Supervise(dir); err != nil {
        t.Fatal(err)
    }
    select {
    case got := <-posted:
        if got.Event != "run.completed" || got.RunID != record.Request.RunID || got.JobKey != record.Request.JobKey ||
            got.Name != record.Request.Name || got.Target != record.Request.Target || got.Status != "succeeded" ||
            got.ExitCode == nil || *got.ExitCode != 0 || got.AutoStopped || got.OccurredAt.IsZero() {
            t.Fatalf("unexpected webhook payload: %+v", got)
        }
    default:
        t.Fatal("no webhook posted")
    }
}
