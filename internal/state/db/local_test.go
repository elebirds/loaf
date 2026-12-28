package db

import (
    "context"
    "errors"
    "os"
    "path/filepath"
    "syscall"
    "testing"
    "time"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/filelock"
    "github.com/elebirds/loaf/internal/privatefs"
)

func TestEmptyFileAfterFailedInitialization(t *testing.T) {
    path := filepath.Join(t.TempDir(), "private", "state.db")
    if err := privatefs.MkdirAll(filepath.Dir(path)); err != nil {
        t.Fatal(err)
    }
    if err := privatefs.WriteFileAtomic(path, nil); err != nil {
        t.Fatal(err)
    }
    if _, err := Open(t.Context(), path, false); !os.IsNotExist(err) {
        t.Fatalf("empty store should read like absent state: %v", err)
    }
    if info, err := os.Stat(path); err != nil || info.Size() != 0 {
        t.Fatal("read initialized or removed the empty file", err)
    }
    for _, suffix := range []string{"-wal", "-journal"} {
        if err := privatefs.WriteFileAtomic(path+suffix, []byte("pending")); err != nil {
            t.Fatal(err)
        }
        for _, write := range []bool{false, true} {
            if db, err := Open(t.Context(), path, write); err == nil || os.IsNotExist(err) {
                if db != nil {
                    db.Close()
                }
                t.Fatal("ignored journal", suffix, write, err)
            }
            if got, err := os.ReadFile(path + suffix); err != nil || string(got) != "pending" {
                t.Fatal("modified journal", suffix, write, err)
            }
        }
        if err := os.Remove(path + suffix); err != nil {
            t.Fatal(err)
        }
    }
    database, err := Open(t.Context(), path, true)
    if err != nil {
        t.Fatal(err)
    }
    database.Close()
}

func TestLocalFailureClassification(t *testing.T) {
    for cause, code := range map[error]string{
        syscall.ENOSPC: "STATE_FULL", syscall.EROFS: "STATE_IO", syscall.EIO: "STATE_IO",
        filelock.ErrBusy: "STATE_BUSY", context.DeadlineExceeded: "STATE_TIMEOUT",
    } {
        err := Failure(&os.PathError{Op: "write", Err: cause})
        if f, ok := errors.AsType[*fault.Error](err); !ok || f.Code != code || !errors.Is(err, cause) {
            t.Fatal(err)
        }
    }
}

func TestInitializedDatabaseDoesNotSerializeConnectionSetup(t *testing.T) {
    path := filepath.Join(t.TempDir(), "private", "state.db")
    database, err := Open(context.Background(), path, true)
    if err != nil {
        t.Fatal(err)
    }
    database.Close()
    lock, err := filelock.Acquire(context.Background(), path+".init.lock", 0)
    if err != nil {
        t.Fatal(err)
    }
    defer lock.Close()
    ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
    defer cancel()
    database, err = Open(ctx, path, true)
    if err != nil {
        t.Fatal("initialized connection waited for schema setup", err)
    }
    defer database.Close()
    if _, err := database.ExecContext(ctx, "INSERT INTO projects VALUES('root','p_test','')"); err != nil {
        t.Fatal(err)
    }
}

func TestUninitializedDatabaseWaitCanBeCanceled(t *testing.T) {
    path := filepath.Join(t.TempDir(), "private", "state.db")
    if err := privatefs.MkdirAll(filepath.Dir(path)); err != nil {
        t.Fatal(err)
    }
    file, err := privatefs.Create(path)
    if err != nil {
        t.Fatal(err)
    }
    file.Close()
    lock, err := filelock.Acquire(context.Background(), path+".init.lock", 0)
    if err != nil {
        t.Fatal(err)
    }
    ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
    defer cancel()
    _, err = Open(ctx, path, true)
    lock.Close()
    if !errors.Is(err, context.DeadlineExceeded) {
        t.Fatal("schema setup ignored cancellation", err)
    }
    database, err := Open(context.Background(), path, true)
    if err != nil {
        t.Fatal("canceled initialization did not recover", err)
    }
    database.Close()
}

func TestReaderWaitsForInProgressSchemaInitialization(t *testing.T) {
    path := filepath.Join(t.TempDir(), "private", "state.db")
    if err := privatefs.MkdirAll(filepath.Dir(path)); err != nil {
        t.Fatal(err)
    }
    lock, err := filelock.Acquire(context.Background(), path+".init.lock", 0)
    if err != nil {
        t.Fatal(err)
    }
    file, err := privatefs.Create(path)
    if err != nil {
        lock.Close()
        t.Fatal(err)
    }
    file.Close()
    done := make(chan error, 1)
    go func() {
        ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
        defer cancel()
        db, openErr := Open(ctx, path, false)
        if db != nil {
            db.Close()
        }
        done <- openErr
    }()
    time.Sleep(40 * time.Millisecond)
    lock.Close()
    writer, err := Open(context.Background(), path, true)
    if err != nil {
        t.Fatal(err)
    }
    writer.Close()
    // Reader may wake before or after writer finishes; verify a fresh read-only open
    // racing directly against writer initialization never sees schema version 0.
    if err := <-done; err != nil && !os.IsNotExist(err) {
        t.Fatal(err)
    }

    fresh := filepath.Join(t.TempDir(), "private", "race.db")
    errs := make(chan error, 8)
    for range 4 {
        go func() {
            db, err := Open(context.Background(), fresh, true)
            if db != nil {
                db.Close()
            }
            errs <- err
        }()
        go func() {
            db, err := Open(context.Background(), fresh, false)
            if db != nil {
                db.Close()
            }
            if err != nil && !errors.Is(err, os.ErrNotExist) {
                errs <- err
                return
            }
            errs <- nil
        }()
    }
    for range 8 {
        if err := <-errs; err != nil {
            t.Fatalf("concurrent open during fresh initialization failed: %v", err)
        }
    }
}
