// Package remotestate stores the private control state of one remote project.
// Payload directories and OS locks remain outside the database.
package remotestate

import (
    "context"
    "database/sql"
    "encoding/json"
    "errors"
    "fmt"
    "os"
    "path/filepath"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/filelock"
    "github.com/elebirds/loaf/internal/localpath"
    "github.com/elebirds/loaf/internal/privatefs"
    "github.com/elebirds/loaf/internal/wire"
    "modernc.org/sqlite"
)

const SchemaVersion = 6
const applicationID = 0x4c4f4152

// Path returns the database path without touching the filesystem.
func Path(root string) string {
    dir := filepath.FromSlash(wire.ProjectStateDir(filepath.ToSlash(root)))
    return filepath.Join(dir, "state.sqlite3")
}

// Store is a bounded connection to one project's authoritative state.
// Callers hold lifecycle locks, never a SQL transaction across work.
type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE ownership (singleton INTEGER PRIMARY KEY CHECK(singleton=1), project_id TEXT NOT NULL, compatibility_series TEXT NOT NULL);
CREATE TABLE runs (
    run_id TEXT PRIMARY KEY,
    version TEXT NOT NULL,
    format_version INTEGER NOT NULL,
    request TEXT,
    status TEXT NOT NULL,
    phase TEXT NOT NULL,
    created_at TEXT NOT NULL,
    completed_at TEXT,
    supervisor_pid INTEGER NOT NULL DEFAULT 0,
    supervisor_start TEXT NOT NULL DEFAULT '',
    boot_id TEXT NOT NULL DEFAULT '',
    child_pid INTEGER NOT NULL DEFAULT 0,
    exit_code INTEGER,
    signal TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    copy_millis INTEGER NOT NULL DEFAULT 0,
    stop_grace_millis INTEGER,
    stop_requested_grace INTEGER,
    no_start_at TEXT,
    cleaned_at TEXT,
    cleanup_forced INTEGER NOT NULL DEFAULT 0,
    cleanup_root TEXT NOT NULL DEFAULT '',
    cleanup_project_id TEXT NOT NULL DEFAULT '',
    cleanup_summary TEXT,
    cleanup_device TEXT NOT NULL DEFAULT '0',
    cleanup_inode TEXT NOT NULL DEFAULT '0'
);
PRAGMA application_id=1280262482;
PRAGMA user_version=6;`

// Initialize claims an empty project directory. Existing projects are verified,
// never imported or converted from another format.
func Initialize(root, project, directoryID string) error {
    name := filepath.Base(root)
    if strings.HasPrefix(name, ".") {
        return errors.New("UNSAFE_PATH")
    }
    finalDir := filepath.Dir(Path(root))
    parent := filepath.Dir(finalDir)
    if err := privatefs.Mkdir(parent); err != nil && !errors.Is(err, os.ErrExist) {
        return errors.New("WRITE_FAILED")
    }
    if err := privatefs.Check(parent, true); err != nil {
        return errors.New("BAD_FORMAT")
    }
    verify := func() error {
        s, err := Open(root, false)
        if err != nil {
            return err
        }
        defer s.Close()
        if err := s.VerifyProject(project); err != nil {
            return err
        }
        return CheckCheckout(root, directoryID)
    }
    if _, err := os.Lstat(finalDir); !errors.Is(err, os.ErrNotExist) {
        return verify()
    }
    // Only initialization uses this lock. Transfers have their own project lock.
    lock, err := filelock.Acquire(context.Background(), filepath.Join(parent, "."+name+".lock"), 15*time.Second)
    if err != nil {
        if errors.Is(err, filelock.ErrBusy) {
            return errors.New("PROJECT_BUSY")
        }
        return errors.New("WRITE_FAILED")
    }
    defer lock.Close()
    if _, err := os.Lstat(finalDir); !errors.Is(err, os.ErrNotExist) {
        return verify()
    }
    entries, err := os.ReadDir(root)
    if err != nil {
        return errors.New("WRITE_FAILED")
    }
    if len(entries) != 0 {
        return errors.New("PROJECT_UNOWNED")
    }
    stageDir := filepath.Join(parent, "."+name+".init")
    if err := os.RemoveAll(stageDir); err != nil {
        return errors.New("WRITE_FAILED")
    }
    if err := privatefs.Mkdir(stageDir); err != nil {
        return errors.New("WRITE_FAILED")
    }
    cleanupStage := true
    defer func() {
        if cleanupStage {
            _ = os.RemoveAll(stageDir)
        }
    }()
    if err := writeCheckout(stageDir, directoryID, "-"); err != nil {
        return errors.New("WRITE_FAILED")
    }
    stageDB := filepath.Join(stageDir, "state.sqlite3")
    file, err := privatefs.Create(stageDB)
    if err != nil {
        return errors.New("WRITE_FAILED")
    }
    if err := file.Close(); err != nil {
        return errors.New("WRITE_FAILED")
    }
    s, err := openAt(stageDir, stageDB, true, true)
    if err != nil {
        return err
    }
    tx, err := s.db.Begin()
    if err != nil {
        s.Close()
        return errors.New("WRITE_FAILED")
    }
    if _, err := tx.Exec(schema); err != nil {
        _ = tx.Rollback()
        s.Close()
        return errors.New("WRITE_FAILED")
    }
    if _, err := tx.Exec("INSERT INTO ownership VALUES (1, ?, ?)", project, wire.StateSeries(wire.Version)); err != nil {
        _ = tx.Rollback()
        s.Close()
        return errors.New("WRITE_FAILED")
    }
    if err := tx.Commit(); err != nil {
        s.Close()
        return errors.New("WRITE_FAILED")
    }
    if err := s.Close(); err != nil {
        return errors.New("WRITE_FAILED")
    }
    if err := privatefs.SyncAncestors(stageDB, parent); err != nil {
        return errors.New("WRITE_FAILED")
    }
    if err := os.Rename(stageDir, finalDir); err != nil {
        return errors.New("WRITE_FAILED")
    }
    cleanupStage = false
    if err := privatefs.SyncAncestors(Path(root), filepath.Dir(root)); err != nil {
        return errors.New("WRITE_FAILED")
    }
    return nil
}

// The editable directory can be replaced independently of the database. Bind
// writes to its original device and inode, while keeping old runs readable.
func CheckCheckout(root, directoryID string) error {
    name := filepath.Join(filepath.Dir(Path(root)), "checkout")
    if err := privatefs.Check(name, false); err != nil {
        return errors.New("UNSAFE_PATH")
    }
    data, err := os.ReadFile(name)
    if err != nil {
        return errors.New("UNSAFE_PATH")
    }
    id, _, ok := strings.Cut(string(data), " ")
    if !ok || id != directoryID {
        return errors.New("PROJECT_UNOWNED")
    }
    return nil
}

// MarkPushed lets a foreground SSH session check the full project ID without
// opening SQLite. A dash means only a run or data upload has taken place.
func MarkPushed(root, directoryID, project string) error {
    return writeCheckout(filepath.Dir(Path(root)), directoryID, project)
}

func writeCheckout(dir, directoryID, owner string) error {
    return privatefs.WriteFileAtomic(filepath.Join(dir, "checkout"), []byte(directoryID+" "+owner+"\n"))
}

// Open never creates a project or database, even for a writable connection.
func Open(root string, writable bool) (*Store, error) {
    db := Path(root)
    return openAt(filepath.Dir(db), db, writable, false)
}

func openAt(dir, dbPath string, writable, fresh bool) (*Store, error) {
    for _, name := range []string{filepath.Dir(dir), dir, dbPath, dbPath + "-wal", dbPath + "-shm"} {
        err := privatefs.Check(name, name == dir || name == filepath.Dir(dir))
        if errors.Is(err, os.ErrNotExist) && (name == dbPath+"-wal" || name == dbPath+"-shm") {
            continue
        }
        if errors.Is(err, privatefs.ErrUnsafe) {
            return nil, errors.New("BAD_FORMAT")
        }
        if err != nil {
            return nil, errors.New("PROJECT_MISMATCH")
        }
    }
    mode := "ro"
    if writable {
        mode = "rw"
    }
    uri := localpath.FileURL(dbPath)
    uri.RawQuery = "mode=" + mode + "&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate"
    db, err := sql.Open("sqlite", uri.String())
    if err != nil {
        return nil, errors.New("BAD_FORMAT")
    }
    db.SetMaxOpenConns(1)
    fail := func(code string) (*Store, error) { db.Close(); return nil, errors.New(code) }
    var version, app int
    if err := db.QueryRow("SELECT user_version, application_id FROM pragma_user_version, pragma_application_id").Scan(&version, &app); err != nil {
        return fail("BAD_FORMAT")
    }
    if (!fresh && (version != SchemaVersion || app != applicationID)) || (fresh && (version != 0 || app != 0)) {
        return fail("BAD_FORMAT")
    }
    if !fresh {
        var series string
        if db.QueryRow("SELECT compatibility_series FROM ownership WHERE singleton=1").Scan(&series) != nil || series != wire.StateSeries(wire.Version) {
            return fail("BAD_FORMAT")
        }
    }
    if writable {
        var journal string
        if db.QueryRow("PRAGMA journal_mode").Scan(&journal) != nil {
            return fail("WRITE_FAILED")
        }
        if !strings.EqualFold(journal, "wal") {
            if db.QueryRow("PRAGMA journal_mode=WAL").Scan(&journal) != nil || !strings.EqualFold(journal, "wal") {
                return fail("WRITE_FAILED")
            }
        }
        if _, err := db.Exec("PRAGMA synchronous=FULL"); err != nil {
            return fail("WRITE_FAILED")
        }
        conn, err := db.Conn(context.Background())
        if err != nil {
            return fail("WRITE_FAILED")
        }
        err = conn.Raw(func(raw any) error { _, err := raw.(sqlite.FileControl).FileControlPersistWAL("main", 1); return err })
        conn.Close()
        if err != nil {
            return fail("WRITE_FAILED")
        }
    } else if _, err := db.Exec("PRAGMA query_only=ON"); err != nil {
        return fail("BAD_FORMAT")
    }
    return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) VerifyProject(project string) error {
    var actual string
    if s.db.QueryRow("SELECT project_id FROM ownership WHERE singleton=1").Scan(&actual) != nil {
        return errors.New("BAD_FORMAT")
    }
    if actual != project {
        return errors.New("PROJECT_MISMATCH")
    }
    return nil
}

const runColumns = "format_version,request,status,phase,created_at,completed_at,supervisor_pid,supervisor_start,boot_id,child_pid,exit_code,signal,reason,copy_millis,stop_grace_millis"

var errRunNotFound = errors.New("RUN_NOT_FOUND")

func scanRunRecord(scan func(...any) error) (*wire.RunRecord, error) {
    var r wire.RunRecord
    var id string
    var request sql.NullString
    var created string
    var completed sql.NullString
    err := scan(&id, &r.FormatVersion, &request, &r.Status, &r.Phase, &created, &completed, &r.SupervisorPID, &r.SupervisorStart, &r.BootID, &r.ChildPID, &r.ExitCode, &r.Signal, &r.Reason, &r.CopyMillis, &r.StopGraceMillis)
    if errors.Is(err, sql.ErrNoRows) {
        return nil, errRunNotFound
    }
    if err != nil {
        return nil, errors.New("BAD_FORMAT")
    }
    if !request.Valid || r.Status == "cleaned" || r.Status == "fenced" {
        return nil, errRunNotFound
    }
    if r.FormatVersion != wire.FormatVersion || json.Unmarshal([]byte(request.String), &r.Request) != nil {
        return nil, errors.New("BAD_FORMAT")
    }
    if !wire.CompatibleVersion(wire.Version, r.Request.Version) {
        return nil, errors.New("VERSION_MISMATCH")
    }
    if r.Request.RunID != id {
        return nil, errors.New("BAD_FORMAT")
    }
    r.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
    if err != nil {
        return nil, errors.New("BAD_FORMAT")
    }
    if completed.Valid {
        t, err := time.Parse(time.RFC3339Nano, completed.String)
        if err != nil {
            return nil, errors.New("BAD_FORMAT")
        }
        r.CompletedAt = &t
    }
    return &r, nil
}

// Run returns authoritative execution state for an uncleaned run.
func (s *Store) Run(id string) (*wire.RunRecord, error) {
    return scanRunRecord(s.db.QueryRow("SELECT run_id,"+runColumns+" FROM runs WHERE run_id=?", id).Scan)
}

func timeValue(t *time.Time) any {
    if t == nil {
        return nil
    }
    return t.UTC().Format(time.RFC3339Nano)
}

func runValues(r *wire.RunRecord) ([]any, error) {
    request, err := json.Marshal(r.Request)
    if err != nil {
        return nil, err
    }
    return []any{r.Request.RunID, r.Request.Version, r.FormatVersion, string(request), r.Status, r.Phase, r.CreatedAt.UTC().Format(time.RFC3339Nano), timeValue(r.CompletedAt), r.SupervisorPID, r.SupervisorStart, r.BootID, r.ChildPID, r.ExitCode, r.Signal, r.Reason, r.CopyMillis, r.StopGraceMillis}, nil
}

// CreateRun atomically claims an ID before any payload side effect.
// A retained claim is never reused, including after cleanup or fencing.
func (s *Store) CreateRun(r *wire.RunRecord) error {
    values, err := runValues(r)
    if err != nil {
        return errors.New("WRITE_FAILED")
    }
    result, err := s.db.Exec("INSERT INTO runs(run_id,version,"+runColumns+") VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(run_id) DO NOTHING", values...)
    if err != nil {
        return errors.New("WRITE_FAILED")
    }
    count, err := result.RowsAffected()
    if err != nil {
        return errors.New("WRITE_FAILED")
    }
    if count == 0 {
        return errors.New("RUN_EXISTS")
    }
    return nil
}

// SaveRun updates a live run without regressing a published terminal outcome.
func (s *Store) SaveRun(r *wire.RunRecord) error {
    values, err := runValues(r)
    if err != nil {
        return errors.New("WRITE_FAILED")
    }
    args := append(values[2:], r.Request.RunID)
    result, err := s.db.Exec(`UPDATE runs SET format_version=?,request=?,status=?,phase=?,created_at=?,completed_at=?,supervisor_pid=?,supervisor_start=?,boot_id=?,child_pid=?,exit_code=?,signal=?,reason=?,copy_millis=?,stop_grace_millis=? WHERE run_id=? AND status NOT IN ('succeeded','failed','stopped','lost','cleaned','fenced')`, args...)
    if err != nil {
        return errors.New("WRITE_FAILED")
    }
    n, err := result.RowsAffected()
    if err != nil {
        return errors.New("WRITE_FAILED")
    }
    if n == 0 {
        return errors.New("RUN_EXISTS")
    }
    return nil
}

// MarkLost transitions a non-terminal run to terminal lost after verified host reboot.
func (s *Store) MarkLost(id, reason string, at time.Time) error {
    _, err := s.db.Exec(`UPDATE runs SET status='lost', reason=?, completed_at=?,
        request=CASE WHEN request IS NOT NULL THEN json_remove(request,'$.webhook_bearer') ELSE request END
        WHERE run_id=? AND status NOT IN ('succeeded','failed','stopped','lost','cleaned','fenced')`, reason, at.UTC().Format(time.RFC3339Nano), id)
    if err != nil {
        return errors.New("WRITE_FAILED")
    }
    return nil
}

func (s *Store) Stop(id string) (*int64, error) {
    var grace sql.NullInt64
    err := s.db.QueryRow("SELECT stop_requested_grace FROM runs WHERE run_id=?", id).Scan(&grace)
    if errors.Is(err, sql.ErrNoRows) || !grace.Valid {
        return nil, nil
    }
    if err != nil || grace.Int64 < 0 || grace.Int64 > wire.MaxStopGrace.Milliseconds() {
        return nil, errors.New("BAD_FORMAT")
    }
    v := grace.Int64
    return &v, nil
}

// AcceptStop keeps the first accepted stop policy for a run.
func (s *Store) AcceptStop(id string, grace int64) error {
    _, err := s.db.Exec("UPDATE runs SET stop_requested_grace=COALESCE(stop_requested_grace, ?) WHERE run_id=?", grace, id)
    if err != nil {
        return errors.New("WRITE_FAILED")
    }
    return nil
}

// Cleanup returns the cleanup or no-start fence receipt for a run, if any.
func (s *Store) Cleanup(id string) (*wire.CleanupReceipt, error) {
    r := &wire.CleanupReceipt{FormatVersion: 1, RunID: id}
    var summary, cleaned, noStart sql.NullString
    var device, inode string
    var forced bool
    err := s.db.QueryRow("SELECT version,cleanup_root,cleanup_project_id,cleanup_summary,no_start_at,cleaned_at,cleanup_forced,cleanup_device,cleanup_inode FROM runs WHERE run_id=?", id).Scan(
        &r.Version, &r.Root, &r.ProjectID, &summary, &noStart, &cleaned, &forced, &device, &inode,
    )
    if errors.Is(err, sql.ErrNoRows) {
        return nil, nil
    }
    if err != nil {
        return nil, errors.New("BAD_FORMAT")
    }
    if !summary.Valid && !noStart.Valid && !cleaned.Valid {
        return nil, nil
    }
    r.Forced = forced
    if summary.Valid && summary.String != "" {
        if json.Unmarshal([]byte(summary.String), &r.Summary) != nil {
            return nil, errors.New("BAD_FORMAT")
        }
    }
    if _, err := fmt.Sscan(device, &r.Device); err != nil {
        return nil, errors.New("BAD_FORMAT")
    }
    if _, err := fmt.Sscan(inode, &r.Inode); err != nil {
        return nil, errors.New("BAD_FORMAT")
    }
    if !wire.CompatibleVersion(wire.Version, r.Version) {
        return nil, errors.New("VERSION_MISMATCH")
    }
    if noStart.Valid {
        t, err := time.Parse(time.RFC3339Nano, noStart.String)
        if err != nil {
            return nil, errors.New("BAD_FORMAT")
        }
        r.NoStartAt = &t
    }
    if cleaned.Valid {
        t, err := time.Parse(time.RFC3339Nano, cleaned.String)
        if err != nil {
            return nil, errors.New("BAD_FORMAT")
        }
        r.CleanedAt = &t
    }
    return r, nil
}

// SaveCleanup publishes a cleanup or no-start fence tombstone while erasing private request data.
func (s *Store) SaveCleanup(r *wire.CleanupReceipt) error {
    summary, err := json.Marshal(r.Summary)
    if err != nil {
        return errors.New("CLEAN_UNCONFIRMED")
    }
    status := "cleaned"
    if r.NoStartAt != nil && r.CleanedAt == nil {
        status = "fenced"
    }
    now := time.Now().UTC().Format(time.RFC3339Nano)
    _, err = s.db.Exec(`INSERT INTO runs(run_id,version,format_version,request,status,phase,created_at,stop_requested_grace,no_start_at,cleaned_at,cleanup_forced,cleanup_root,cleanup_project_id,cleanup_summary,cleanup_device,cleanup_inode)
        VALUES(?,?,?,NULL,?,?,?,NULL,?,?,?,?,?,?,?,?)
        ON CONFLICT(run_id) DO UPDATE SET
            request=NULL,
            status=CASE WHEN runs.status='cleaned' OR runs.cleaned_at IS NOT NULL THEN 'cleaned' ELSE excluded.status END,
            stop_requested_grace=NULL,
            no_start_at=COALESCE(runs.no_start_at,excluded.no_start_at),
            cleaned_at=COALESCE(runs.cleaned_at,excluded.cleaned_at),
            cleanup_forced=MAX(runs.cleanup_forced,excluded.cleanup_forced),
            cleanup_root=CASE WHEN runs.cleanup_root='' THEN excluded.cleanup_root ELSE runs.cleanup_root END,
            cleanup_project_id=CASE WHEN runs.cleanup_project_id='' THEN excluded.cleanup_project_id ELSE runs.cleanup_project_id END,
            cleanup_summary=COALESCE(runs.cleanup_summary,excluded.cleanup_summary),
            cleanup_device=CASE WHEN runs.cleanup_device='0' THEN excluded.cleanup_device ELSE runs.cleanup_device END,
            cleanup_inode=CASE WHEN runs.cleanup_inode='0' THEN excluded.cleanup_inode ELSE runs.cleanup_inode END`,
        r.RunID, r.Version, wire.FormatVersion, status, "cleaned", now,
        timeValue(r.NoStartAt), timeValue(r.CleanedAt), r.Forced, r.Root, r.ProjectID, string(summary), fmt.Sprint(r.Device), fmt.Sprint(r.Inode),
    )
    if err != nil {
        return errors.New("CLEAN_UNCONFIRMED")
    }
    return nil
}
