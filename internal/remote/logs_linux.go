package remote

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "io"
    "os"
    "path/filepath"
    "time"
    "unicode/utf8"

    "github.com/elebirds/loaf/internal/wire"
    "golang.org/x/sys/unix"
)

const (
    logLimit            = 256 * 1024
    failureTailLines    = 60
    failureTailMaxBytes = 32 * 1024
)

func validateObservation(req wire.Request) error {
    if req.WaitMillis < 0 || req.WaitMillis > 86400000 || req.Tail != nil && (*req.Tail < 0 || *req.Tail > 10000) {
        return errors.New("BAD_REQUEST")
    }
    return nil
}

func stripPrivateRecord(record *wire.RunRecord) {
    if record == nil {
        return
    }
    record.Request.Args = nil
    record.Request.Env = nil
    record.Request.WebhookBearer = ""
}

func observationStatus(req wire.Request) (*wire.RunRecord, error) {
    req.Action = "status"
    record, err := Handle(req)
    stripPrivateRecord(record)
    return record, err
}

// Observe waits for at most the caller's budget, then returns one bounded tail.
// Only a status query with no explicit line count includes a failure summary.
func Observe(ctx context.Context, req wire.Request) (wire.Observation, error) {
    var result wire.Observation
    if err := validateObservation(req); err != nil {
        return result, err
    }
    deadline := time.Now().Add(time.Duration(req.WaitMillis) * time.Millisecond)
    for {
        record, err := observationStatus(req)
        if err != nil {
            return result, err
        }
        result.Record = record
        if terminal(record.Status) || record.Status == "unknown" || !time.Now().Before(deadline) {
            break
        }
        select {
        case <-ctx.Done():
            return result, ctx.Err()
        case <-time.After(150 * time.Millisecond):
        }
    }
    tail, limit := failureTailLines, failureTailMaxBytes
    if req.Tail != nil {
        tail, limit = *req.Tail, logLimit
        if tail == 0 {
            return result, nil
        }
    } else if result.Record.Status != "failed" && result.Record.Status != "lost" {
        return result, nil
    }
    root, err := resolveSafeRoot(req.Root)
    if err != nil {
        return result, err
    }
    result.Log, err = readLogFile(filepath.Join(root, "runs", req.RunID), tail, nil, limit)
    return result, err
}

// Follow streams observations only. Its lifetime never controls the supervisor.
func Follow(ctx context.Context, req wire.Request, out io.Writer) error {
    if err := validateObservation(req); err != nil {
        return err
    }
    start := time.Now()
    startupDeadline := start.Add(3 * time.Second)
    deadline := time.Time{}
    if req.WaitMillis > 0 {
        deadline = start.Add(time.Duration(req.WaitMillis) * time.Millisecond)
    }
    tail := 0
    if req.Tail != nil {
        tail = *req.Tail
    }
    var offset *int64
    encoder := json.NewEncoder(out)
    lastPhase, lastStatus := "", ""
    dir := ""
    for {
        record, err := observationStatus(req)
        if err != nil {
            return err
        }
        if dir == "" {
            root, rootErr := resolveSafeRoot(req.Root)
            if rootErr != nil {
                return rootErr
            }
            dir = filepath.Join(root, "runs", req.RunID)
        }
        chunk, err := readLogFile(dir, tail, offset, logLimit)
        if err != nil {
            return err
        }
        next := chunk.Offset
        changed := lastPhase != record.Phase || lastStatus != record.Status
        if offset == nil || chunk.Text != "" || changed {
            if err := encoder.Encode(wire.LogEvent{Type: "chunk", Record: record, Log: chunk}); err != nil {
                return err
            }
        }
        lastPhase, lastStatus = record.Phase, record.Status
        offset = &next
        now := time.Now()
        awaitingOwner := record.SupervisorPID == 0 && (record.Phase == "starting" || record.Phase == "prepared") && now.Before(startupDeadline)
        ended := terminal(record.Status) || record.Status == "unknown" || (record.SupervisorPID == 0 && !awaitingOwner)
        expired := !deadline.IsZero() && !now.Before(deadline)
        if ended || expired {
            final, err := readLogFile(dir, tail, offset, logLimit)
            if err != nil {
                return err
            }
            if final.Text != "" {
                if err := encoder.Encode(wire.LogEvent{Type: "chunk", Record: record, Log: final}); err != nil {
                    return err
                }
                next = final.Offset
                offset = &next
                if final.Truncated {
                    continue
                }
            }
            return encoder.Encode(wire.LogEvent{Type: "end", Record: record, Log: wire.LogChunk{Offset: next}})
        }
        if chunk.Truncated {
            continue
        }
        delay := 150 * time.Millisecond
        if awaitingOwner {
            delay = min(delay, startupDeadline.Sub(now))
        }
        if !deadline.IsZero() {
            delay = min(delay, deadline.Sub(now))
        }
        select {
        case <-ctx.Done():
            return ctx.Err()
        case <-time.After(delay):
        }
    }
}

func readFailureTail(dir string) string {
    chunk, err := readLogFile(dir, failureTailLines, nil, failureTailMaxBytes)
    if err != nil {
        return ""
    }
    return chunk.Text
}

func readLogFile(dir string, tail int, offset *int64, maxBytes int) (result wire.LogChunk, err error) {
    f, err := os.OpenFile(filepath.Join(dir, "output.log"), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
    if errors.Is(err, os.ErrNotExist) {
        return result, nil
    }
    if err != nil {
        return result, errors.New("LOG_READ_FAILED")
    }
    defer f.Close()
    info, err := f.Stat()
    if err != nil || !info.Mode().IsRegular() {
        return result, errors.New("LOG_READ_FAILED")
    }
    size := info.Size()
    start := int64(0)
    if offset != nil {
        start = *offset
        if start < 0 || start > size {
            // Log rotated or replaced cleanly; resume from current beginning.
            start = 0
        }
    } else {
        if tail == 0 {
            return wire.LogChunk{Offset: size, Truncated: size > 0}, nil
        }
        if size > int64(maxBytes) {
            start = size - int64(maxBytes)
        }
    }
    data := make([]byte, min(int64(maxBytes), size-start))
    n, err := f.ReadAt(data, start)
    if err != nil && !errors.Is(err, io.EOF) {
        return result, errors.New("LOG_READ_FAILED")
    }
    data = data[:n]
    // Keep UTF-8 code points together across successive streaming chunks.
    if offset != nil && start+int64(n) < size && len(data) > 0 {
        for i := len(data) - 1; i >= max(0, len(data)-utf8.UTFMax); i-- {
            if utf8.RuneStart(data[i]) {
                if !utf8.FullRune(data[i:]) {
                    data = data[:i]
                    n = i
                }
                break
            }
        }
    }
    result.Offset = start + int64(n)
    if offset == nil {
        if start > 0 {
            if i := bytes.IndexByte(data, '\n'); i >= 0 && i < len(data)-1 {
                data = data[i+1:]
            }
        }
        end := len(data)
        if end > 0 && data[end-1] == '\n' {
            end--
        }
        count := 0
        for i := end - 1; i >= 0; i-- {
            if data[i] == '\n' {
                count++
                if count == tail {
                    data = data[i+1:]
                    break
                }
            }
        }
        result.Truncated = int64(len(data)) < size
    } else {
        result.Truncated = result.Offset < size
    }
    result.Text = string(data)
    return result, nil
}
