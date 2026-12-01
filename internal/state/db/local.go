// Package db owns the local SQLite schema and connection policy.
package db

import (
    "context"
    "database/sql"
    "errors"
    "fmt"
    "net/url"
    "os"
    "path/filepath"
    "runtime"
    "sync"
    "time"

    "github.com/elebirds/loaf/internal/filelock"
    "github.com/elebirds/loaf/internal/localpath"
    "github.com/elebirds/loaf/internal/privatefs"
    "github.com/elebirds/loaf/internal/wire"
    "modernc.org/sqlite"
)

const applicationID = 0x4c4f4146
const SchemaVersion = 6

const localSchema = `
CREATE TABLE meta (singleton INTEGER PRIMARY KEY CHECK(singleton=1), series TEXT NOT NULL);
CREATE TABLE projects (root TEXT PRIMARY KEY, id TEXT NOT NULL UNIQUE, target TEXT NOT NULL);
CREATE TABLE runs (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL,
    created_at TEXT NOT NULL,
    attempted_at TEXT,
    submission TEXT NOT NULL,
    queue_request_id TEXT NOT NULL DEFAULT '',
    data BLOB NOT NULL,
    metadata BLOB,
    observation BLOB
);
CREATE INDEX runs_project ON runs(project_id, created_at DESC, id);
CREATE UNIQUE INDEX runs_queue_request ON runs(queue_request_id) WHERE queue_request_id != '';
CREATE TABLE job_keys (
    project_id TEXT NOT NULL,
    job_key TEXT NOT NULL,
    run_id TEXT NOT NULL UNIQUE REFERENCES runs(id),
    PRIMARY KEY(project_id, job_key)
);
CREATE TABLE cloud_requests (id TEXT PRIMARY KEY, created_at TEXT NOT NULL, data BLOB NOT NULL);
PRAGMA application_id=1280262470;
PRAGMA user_version=6;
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
    created := false
    initializationLocked := false
    var unlockInit func()
    defer func() {
        if unlockInit != nil {
            unlockInit()
        }
    }()
    info, err := os.Lstat(path)
    if os.IsNotExist(err) && write {
        unlock, lockErr := lockInitialization(ctx, path+".init.lock")
        if lockErr != nil {
            return nil, lockErr
        }
        unlockInit = unlock
        initializationLocked = true
        info, err = os.Lstat(path)
        if os.IsNotExist(err) {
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
    if write && version == 0 && app == 0 && !initializationLocked {
        unlock, err := lockInitialization(ctx, path+".init.lock")
        if err != nil {
            return fail(err)
        }
        unlockInit = unlock
        initializationLocked = true
        if err = readSchema(); err != nil {
            return fail(err)
        }
    } else if !write && version == 0 && app == 0 {
        if lockInfo, statErr := os.Lstat(path + ".init.lock"); statErr == nil && lockInfo.Mode().IsRegular() {
            unlock, lockErr := lockInitialization(ctx, path+".init.lock")
            if lockErr != nil {
                return fail(lockErr)
            }
            unlock()
            if err = readSchema(); err != nil {
                return fail(err)
            }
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
    if version != SchemaVersion || app != applicationID {
        return fail(fmt.Errorf("unsupported state schema: %d", version))
    }
    var series string
    if err = database.QueryRowContext(ctx, "SELECT series FROM meta WHERE singleton=1").Scan(&series); err != nil {
        return fail(errors.New("invalid state compatibility series"))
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
            if !initializationLocked {
                unlock, err := lockInitialization(ctx, path+".init.lock")
                if err != nil {
                    return fail(err)
                }
                defer unlock()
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

func lockInitialization(ctx context.Context, path string) (func(), error) {
    file, err := filelock.Acquire(ctx, path, 2*time.Second)
    if err != nil {
        return nil, err
    }
    return func() { _ = file.Close() }, nil
}
