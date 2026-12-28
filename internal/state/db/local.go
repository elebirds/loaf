// Package db owns the local SQLite schema and connection policy.
package db

import (
    "context"
    "database/sql"
    "errors"
    "net/url"
    "os"
    "path/filepath"
    "runtime"
    "sync"
    "syscall"
    "time"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/filelock"
    "github.com/elebirds/loaf/internal/localpath"
    "github.com/elebirds/loaf/internal/privatefs"
    "github.com/elebirds/loaf/internal/wire"
    "modernc.org/sqlite"
    "modernc.org/sqlite/lib"
)

const applicationID = 0x4c4f4146
const SchemaVersion = 7

// Failure distinguishes temporary local storage failures from bad settings.
// SQLite's low byte is the primary result code, including for extended errors.
func Failure(err error) error {
    var code int
    if se, ok := errors.AsType[*sqlite.Error](err); ok {
        code = se.Code() & 0xff
    }
    switch {
    case code == sqlite3.SQLITE_BUSY || code == sqlite3.SQLITE_LOCKED || errors.Is(err, filelock.ErrBusy):
        return fault.Wrap("STATE_BUSY", "local_state_busy", err)
    case code == sqlite3.SQLITE_FULL || errors.Is(err, syscall.ENOSPC):
        return fault.Wrap("STATE_FULL", "local_state_full", err)
    case code == sqlite3.SQLITE_READONLY || errors.Is(err, syscall.EROFS):
        return fault.Wrap("STATE_IO", "local_state_readonly", err)
    case code == sqlite3.SQLITE_IOERR || errors.Is(err, syscall.EIO):
        // Failure to grow a WAL's shared memory file can mean disk full,
        // but SQLITE_IOERR_SHMSIZE alone does not prove the cause.
        return fault.Wrap("STATE_IO", "local_state_io", err)
    case errors.Is(err, context.DeadlineExceeded):
        return fault.Wrap("STATE_TIMEOUT", "local_state_timeout", err)
    }
    return err
}

const localSchema = `
CREATE TABLE meta (singleton INTEGER PRIMARY KEY CHECK(singleton=1), series TEXT NOT NULL);
CREATE TABLE projects (root TEXT PRIMARY KEY, id TEXT NOT NULL UNIQUE, target TEXT NOT NULL);
CREATE TABLE runs (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL,
    created_at TEXT NOT NULL,
    attempted_at TEXT,
    submission TEXT NOT NULL,
    data BLOB NOT NULL,
    job_key TEXT NOT NULL,
    observation BLOB
);
CREATE INDEX runs_project ON runs(project_id, created_at DESC, id);
CREATE UNIQUE INDEX runs_job_key ON runs(project_id,job_key) WHERE job_key != '';
CREATE TABLE cloud_requests (id TEXT PRIMARY KEY, created_at TEXT NOT NULL, data BLOB NOT NULL);
PRAGMA application_id=1280262470;
PRAGMA user_version=7;
`

// Pool holds the SQLite handle for one local store's lifetime.
type Pool struct {
    Path string

    mu       sync.Mutex
    conn     *sql.DB
    writable bool
    fileInfo os.FileInfo
}

// Close releases the handle held by the pool.
func (p *Pool) Close() error {
    p.mu.Lock()
    defer p.mu.Unlock()
    return p.close()
}

func (p *Pool) close() error {
    if p.conn == nil {
        return nil
    }
    err := p.conn.Close()
    p.conn = nil
    p.writable = false
    p.fileInfo = nil
    return err
}

// Open reuses the handle until the database changes or a writer is needed.
// On Windows, callers release the handle immediately after each operation so
// open SQLite files never block directory cleanup or concurrent file replacement.
func (p *Pool) Open(ctx context.Context, write bool) (*sql.DB, func(), error) {
    if runtime.GOOS == "windows" {
        database, err := Open(ctx, p.Path, write)
        if err != nil {
            return nil, func() {}, err
        }
        return database, func() { _ = database.Close() }, nil
    }
    p.mu.Lock()
    defer p.mu.Unlock()
    if p.conn != nil && (p.writable || !write) {
        if info, err := os.Stat(p.Path); err == nil && p.fileInfo != nil && os.SameFile(info, p.fileInfo) {
            var version int
            if p.conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version) == nil && version == SchemaVersion {
                return p.conn, func() {}, nil
            }
        }
        _ = p.close()
    }
    database, err := Open(ctx, p.Path, write)
    if err != nil {
        return nil, func() {}, err
    }
    _ = p.close()
    p.conn = database
    p.writable = write
    p.fileInfo, _ = os.Stat(p.Path)
    return database, func() {}, nil
}

// Open opens an existing database read-only, or initializes the current schema
// for a writer. Readers never initialize directories, tables, or state.
func Open(ctx context.Context, path string, write bool) (*sql.DB, error) {
    if !filepath.IsAbs(path) {
        return nil, errors.New("state path must be absolute")
    }
    if write {
        if err := privatefs.MkdirAll(filepath.Dir(path)); err != nil {
            return nil, err
        }
    }
    if err := privatefs.Check(filepath.Dir(path), true); err != nil {
        return nil, err
    }
    var initLock *os.File
    defer func() {
        if initLock != nil {
            _ = initLock.Close()
        }
    }()
    created := false
    info, err := os.Lstat(path)
    if (write && os.IsNotExist(err)) || (err == nil && info.Size() == 0) {
        // A failed first write can leave a zero-byte file. Wait for the
        // initializer before deciding whether it is still empty.
        initLock, err = lockInitialization(ctx, path, write)
        if err != nil {
            return nil, err
        }
        info, err = os.Lstat(path)
        if os.IsNotExist(err) && write {
            file, createErr := privatefs.Create(path)
            if createErr == nil {
                created = true
                createErr = file.Close()
            }
            if createErr != nil && !os.IsExist(createErr) {
                return nil, createErr
            }
            info, err = os.Lstat(path)
        }
    }
    if err != nil {
        return nil, err
    }
    if !info.Mode().IsRegular() {
        return nil, errors.New("unsafe state database")
    }
    for _, name := range []string{filepath.Dir(path), path, path + "-wal", path + "-shm"} {
        err := privatefs.Check(name, name == filepath.Dir(path))
        if os.IsNotExist(err) && (name == path+"-wal" || name == path+"-shm") {
            continue
        }
        if err != nil {
            return nil, err
        }
    }
    if info.Size() == 0 {
        // Check before opening SQLite, which can discard a detached journal.
        for _, suffix := range []string{"-wal", "-journal"} {
            journal, err := os.Lstat(path + suffix)
            if err == nil && journal.Size() != 0 {
                return nil, errors.New("empty state database has journal data")
            }
            if err != nil && !os.IsNotExist(err) {
                return nil, err
            }
        }
        if !write {
            return nil, os.ErrNotExist
        }
    }
    uri := localpath.FileURL(path)
    q := url.Values{"mode": {"ro"}, "_pragma": {"busy_timeout(2000)", "foreign_keys(1)"}, "_txlock": {"immediate"}}
    if write {
        q.Set("mode", "rw")
    }
    uri.RawQuery = q.Encode()
    database, err := sql.Open("sqlite", uri.String())
    if err != nil {
        return nil, err
    }
    database.SetMaxOpenConns(1)
    fail := func(err error) (*sql.DB, error) {
        database.Close()
        return nil, err
    }
    var version, app int
    readSchema := func() error {
        return database.QueryRowContext(ctx, "SELECT user_version, application_id FROM pragma_user_version, pragma_application_id").Scan(&version, &app)
    }
    if err = readSchema(); err != nil {
        return fail(err)
    }
    if version == 0 && app == 0 && initLock == nil {
        // A concurrent initializer may already have written the SQLite header.
        initLock, err = lockInitialization(ctx, path, write)
        if err != nil {
            return fail(err)
        }
        if err = readSchema(); err != nil {
            return fail(err)
        }
    }
    if write && version == 0 && app == 0 {
        tx, err := database.BeginTx(ctx, nil)
        if err != nil {
            return fail(err)
        }
        var tables int
        err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version)
        if err == nil && version == 0 {
            err = tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master").Scan(&tables)
            if err == nil && tables != 0 {
                err = errors.New("unknown state schema")
            }
            if err == nil {
                _, err = tx.ExecContext(ctx, localSchema)
            }
            if err == nil {
                _, err = tx.ExecContext(ctx, "INSERT INTO meta VALUES(1,?)", wire.StateSeries(wire.Version))
            }
        }
        if err == nil {
            err = tx.Commit()
        } else {
            _ = tx.Rollback()
        }
        if err != nil {
            return fail(err)
        }
        if err = readSchema(); err != nil {
            return fail(err)
        }
    }
    if app != applicationID {
        return fail(errors.New("invalid state application ID"))
    }
    var series string
    err = database.QueryRowContext(ctx, "SELECT series FROM meta WHERE singleton=1").Scan(&series)
    if version != SchemaVersion {
        // Read the RC's series marker only to decide whether a reset hint is safe.
        if version == 4 && err != nil {
            err = database.QueryRowContext(ctx, "SELECT series FROM compatibility WHERE singleton=1").Scan(&series)
        }
        return fail(&fault.LocalSchemaMismatch{
            Path: path, Actual: version, Expected: SchemaVersion,
            Development: err == nil && series == "development" && !wire.StableV1(wire.Version),
        })
    }
    if err != nil {
        return fail(err)
    }
    if series != wire.StateSeries(wire.Version) {
        return fail(errors.New("unsupported state compatibility series: " + series))
    }
    if write {
        var journal string
        if err = database.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
            return fail(err)
        }
        if journal != "wal" {
            if initLock == nil {
                initLock, err = lockInitialization(ctx, path, write)
                if err != nil {
                    return fail(err)
                }
            }
            if err = database.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil {
                return fail(err)
            }
            if journal != "wal" {
                return fail(errors.New("state requires WAL journaling"))
            }
        }
        if _, err = database.ExecContext(ctx, "PRAGMA synchronous=FULL"); err != nil {
            return fail(err)
        }
        conn, err := database.Conn(ctx)
        if err != nil {
            return fail(err)
        }
        err = conn.Raw(func(raw any) error {
            _, err := raw.(sqlite.FileControl).FileControlPersistWAL("main", 1)
            return err
        })
        _ = conn.Close()
        if err != nil {
            return fail(err)
        }
    }
    if !write {
        if _, err = database.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
            return fail(err)
        }
    }
    if created {
        if err = privatefs.SyncParent(path); err != nil {
            return fail(err)
        }
    }
    return database, nil
}

func lockInitialization(ctx context.Context, path string, write bool) (*os.File, error) {
    name := path + ".init.lock"
    if !write {
        // Readers can wait for a writer, but must not create a lock file.
        if _, err := os.Lstat(name); os.IsNotExist(err) {
            return nil, nil
        } else if err != nil {
            return nil, err
        }
    }
    return filelock.Acquire(ctx, name, 2*time.Second)
}
