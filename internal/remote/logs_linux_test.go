package remote

import (
    "bytes"
    "context"
    "encoding/json"
    "os"
    "path/filepath"
    "strings"
    "testing"
    "time"
    "unicode/utf8"

    "github.com/elebirds/loaf/internal/wire"
)

func TestBoundedLogTailsAndFinalStream(t *testing.T) {
    root := managedRoot(t)
    req := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "status", Root: root, ProjectID: "project", RunID: "logs", Tail: new(2)}
    dir, err := runPath(req)
    if err != nil {
        t.Fatal(err)
    }
    os.Mkdir(dir, 0700)
    code := 7
    if err := seedRecord(dir, &wire.RunRecord{FormatVersion: 1, Request: req, Status: "failed", ExitCode: &code}); err != nil {
        t.Fatal(err)
    }
    writeSource(t, dir, "output.log", "one\n中文\nfinal\n")
    observed, err := Observe(context.Background(), req)
    if err != nil || observed.Log.Text != "中文\nfinal\n" || !observed.Log.Truncated {
        t.Fatal(observed, err)
    }
    var out bytes.Buffer
    if err := Follow(context.Background(), req, &out); err != nil {
        t.Fatal(err)
    }
    decoder := json.NewDecoder(&out)
    var first, last wire.LogEvent
    if decoder.Decode(&first) != nil || decoder.Decode(&last) != nil || first.Log.Text != "中文\nfinal\n" || last.Type != "end" || last.Record.ExitCode == nil || *last.Record.ExitCode != 7 {
        t.Fatal(first, last)
    }
    huge := strings.Repeat("x", logLimit*2)
    writeSource(t, dir, "output.log", huge)
    chunk, err := readLogFile(dir, 100, nil, logLimit)
    if err != nil || len(chunk.Text) > logLimit || !chunk.Truncated || chunk.Offset != int64(len(huge)) {
        t.Fatal(len(chunk.Text), chunk.Offset, err)
    }
    zero, err := readLogFile(dir, 0, nil, logLimit)
    if err != nil || zero.Text != "" || zero.Offset != int64(len(huge)) {
        t.Fatal(zero, err)
    }
    unicode := strings.Repeat("你好", logLimit/2)
    writeSource(t, dir, "output.log", unicode)
    position := int64(0)
    var joined strings.Builder
    for position < int64(len(unicode)) {
        part, err := readLogFile(dir, 0, &position, logLimit)
        if err != nil || !utf8.ValidString(part.Text) || part.Offset <= position {
            t.Fatal(part.Offset, err)
        }
        joined.WriteString(part.Text)
        position = part.Offset
    }
    if joined.String() != unicode {
        t.Fatal("stream lost UTF-8 bytes")
    }
    os.Remove(filepath.Join(dir, "output.log"))
    os.Symlink("/etc/passwd", filepath.Join(dir, "output.log"))
    if _, err := readLogFile(dir, 100, nil, logLimit); err == nil {
        t.Fatal("followed log symlink")
    }
}

type followWriter func([]byte) (int, error)

func (w followWriter) Write(data []byte) (int, error) { return w(data) }

func TestFollowWaitsForSupervisorStartup(t *testing.T) {
    for _, phase := range []string{"prepared", "starting"} {
        t.Run(phase, func(t *testing.T) {
            root := managedRoot(t)
            req := wire.Request{
                FormatVersion: wire.FormatVersion, Version: wire.Version,
                Action: "status", Root: root, ProjectID: "project", RunID: "startup", Tail: new(2), WaitMillis: 2000,
            }
            dir := filepath.Join(root, "runs", req.RunID)
            if err := os.Mkdir(dir, 0700); err != nil {
                t.Fatal(err)
            }
            r := &wire.RunRecord{
                FormatVersion: wire.FormatVersion, Request: req, Status: "starting", Phase: phase, CreatedAt: time.Now().UTC(),
            }
            if err := seedRecord(dir, r); err != nil {
                t.Fatal(err)
            }
            var out bytes.Buffer
            ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
            defer cancel()
            err := Follow(ctx, req, followWriter(func(data []byte) (int, error) {
                if out.Len() == 0 {
                    // Publish after Follow has read the first starting record.
                    writeSource(t, dir, "output.log", "started\n")
                    r.Status, r.Phase = "succeeded", "command"
                    r.CompletedAt, r.ExitCode = new(time.Now().UTC()), new(0)
                    if err := save(dir, r); err != nil {
                        return 0, err
                    }
                }
                return out.Write(data)
            }))
            if err != nil {
                t.Fatal(err)
            }
            var first, output, end wire.LogEvent
            decoder := json.NewDecoder(&out)
            if decoder.Decode(&first) != nil || decoder.Decode(&output) != nil || decoder.Decode(&end) != nil ||
                first.Type != "chunk" || first.Record == nil || first.Record.Status != "starting" ||
                output.Type != "chunk" || output.Log.Text != "started\n" || end.Type != "end" ||
                end.Record == nil || end.Record.Status != "succeeded" {
                t.Fatalf("first=%+v output=%+v end=%+v", first, output, end)
            }
        })
    }
}

func TestQueryDoesNotCreateDirectoriesOrRewriteUnknownRecords(t *testing.T) {
    root, err := initProject(filepath.Join(t.TempDir(), "project"), "project")
    if err != nil {
        t.Fatal(err)
    }
    req := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "status", Root: root, ProjectID: "project", RunID: "missing"}
    if _, err := Handle(req); err == nil || err.Error() != "RUN_NOT_FOUND" {
        t.Fatal(err)
    }
    if _, err := os.Stat(filepath.Join(root, "runs")); !os.IsNotExist(err) {
        t.Fatal("query created runs directory")
    }
    req.Action = "launch"
    dir, err := runPath(req)
    if err != nil {
        t.Fatal(err)
    }
    os.Mkdir(dir, 0700)
    original := `{"format_version":99,"status":"running"}`
    if err := seedRecord(dir, &wire.RunRecord{FormatVersion: 1, Request: req, Status: "starting"}); err != nil {
        t.Fatal(err)
    }
    testUnknownRecord(t, root, req.RunID, original)
    before, _ := recordBytes(dir)
    req.Args = []string{"/bin/true"}
    if _, err := Handle(req); err == nil || err.Error() != "BAD_FORMAT" {
        t.Fatal(err)
    }
    data, _ := recordBytes(dir)
    if !bytes.Equal(data, before) {
        t.Fatal("rewrote unknown run format")
    }
}

func TestCappedLogWriterRotationAndFailureTail(t *testing.T) {
    root := managedRoot(t)
    req := wire.Request{FormatVersion: 1, Version: wire.Version, Action: "status", Root: root, ProjectID: "project", RunID: "rotated"}
    dir, err := runPath(req)
    if err != nil {
        t.Fatal(err)
    }
    if err := os.Mkdir(dir, 0700); err != nil {
        t.Fatal(err)
    }
    logPath := filepath.Join(dir, "output.log")
    w, err := openCappedLogWithLimit(logPath, 64)
    if err != nil {
        t.Fatal(err)
    }
    firstChunk := strings.Repeat("a", 40) + "\n"
    secondChunk := strings.Repeat("b", 40) + "\n"
    thirdChunk := "after-rotation\n"
    if _, err := w.Write([]byte(firstChunk)); err != nil {
        t.Fatal(err)
    }
    if _, err := w.Write([]byte(secondChunk)); err != nil {
        t.Fatal(err)
    }
    if _, err := w.Write([]byte(thirdChunk)); err != nil {
        t.Fatal(err)
    }
    if err := w.SyncAndClose(); err != nil {
        t.Fatal(err)
    }
    if _, err := w.Write([]byte("closed")); err == nil {
        t.Fatal("wrote to closed cappedLogWriter")
    }
    prevData, err := os.ReadFile(logPath + ".prev")
    if err != nil || string(prevData) != firstChunk {
        t.Fatalf("prev=%q err=%v", string(prevData), err)
    }
    curData, err := os.ReadFile(logPath)
    if err != nil || string(curData) != secondChunk+thirdChunk {
        t.Fatalf("cur=%q err=%v", string(curData), err)
    }

    // Stream offset larger than rotated file size resets cleanly to 0.
    staleOffset := int64(9999)
    resumed, err := readLogFile(dir, 0, &staleOffset, logLimit)
    if err != nil || resumed.Text != secondChunk+thirdChunk || resumed.Offset != int64(len(secondChunk+thirdChunk)) {
        t.Fatalf("resumed=%+v err=%v", resumed, err)
    }

    // readFailureTail returns at most 60 lines and caps at 32 KiB.
    var lines strings.Builder
    for i := 1; i <= 80; i++ {
        lines.WriteString("line-")
        lines.WriteString(strings.Repeat("0", 3))
        lines.WriteByte('\n')
    }
    lines.WriteString("final-error-line\n")
    writeSource(t, dir, "output.log", lines.String())
    tail := readFailureTail(dir)
    if gotLines := strings.Count(tail, "\n"); gotLines != failureTailLines {
        t.Fatalf("got %d lines, want %d", gotLines, failureTailLines)
    }
    if !strings.HasSuffix(tail, "final-error-line\n") {
        t.Fatalf("tail missing final line: %q", tail)
    }

    // Omitted and explicit zero tails differ for failed runs.
    code := 1
    if err := seedRecord(dir, &wire.RunRecord{FormatVersion: 1, Request: req, Status: "failed", ExitCode: &code}); err != nil {
        t.Fatal(err)
    }
    obs, err := Observe(context.Background(), req)
    if err != nil || obs.Log.Text != tail {
        t.Fatalf("observe failed auto-tail mismatch: err=%v len=%d want=%d", err, len(obs.Log.Text), len(tail))
    }
    req.Tail = new(0)
    if empty, err := Observe(t.Context(), req); err != nil || empty.Log.Text != "" {
        t.Fatalf("zero lines returned a failure summary: %+v %v", empty.Log, err)
    }
    req.Tail = nil
    zero := 0
    if err := seedRecord(dir, &wire.RunRecord{FormatVersion: 1, Request: req, Status: "succeeded", ExitCode: &zero}); err != nil {
        t.Fatal(err)
    }
    obsOK, err := Observe(context.Background(), req)
    if err != nil || obsOK.Log.Text != "" {
        t.Fatalf("successful observation returned a failure summary: %+v %v", obsOK.Log, err)
    }

    // Failure tail respects failureTailMaxBytes cap for giant lines.
    giant := strings.Repeat("Z", failureTailMaxBytes*2) + "\n"
    writeSource(t, dir, "output.log", giant)
    capped := readFailureTail(dir)
    if len(capped) > failureTailMaxBytes || len(capped) == 0 {
        t.Fatalf("giant tail len=%d max=%d", len(capped), failureTailMaxBytes)
    }
}
