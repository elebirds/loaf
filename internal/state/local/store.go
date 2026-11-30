// Package local persists project choices and client-side run facts in SQLite.
package local

import (
    "context"
    "crypto/rand"
    "database/sql"
    "encoding/hex"
    "encoding/json"
    "errors"
    "os"
    "path/filepath"
    "reflect"
    "slices"
    "sync"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/state/db"
    "github.com/elebirds/loaf/internal/task"
    "github.com/elebirds/loaf/internal/wire"
)

// Store owns local state, independently of TOML configuration and credentials.
// It caches an open SQLite handle across calls within a single CLI invocation.
type Store struct {
    Dir, Path string

    mu       sync.Mutex
    conn     *sql.DB
    writable bool
    fileInfo os.FileInfo
}

// New chooses the current state namespace without creating any files.
func New(dir string) *Store {
    return &Store{Dir: dir, Path: filepath.Join(dir, wire.StateNamespace(wire.Version), "state.db")}
}

// Close releases any pooled SQLite connection held by this Store.
func (s *Store) Close() error {
    s.mu.Lock()
    defer s.mu.Unlock()
    if s.conn == nil {
        return nil
    }
    err := s.conn.Close()
    s.conn = nil
    s.writable = false
    s.fileInfo = nil
    return err
}

func (s *Store) open(ctx context.Context, write bool) (*sql.DB, error) {
    s.mu.Lock()
    defer s.mu.Unlock()
    if s.conn != nil && (s.writable || !write) {
        if info, err := os.Stat(s.Path); err == nil && s.fileInfo != nil && os.SameFile(info, s.fileInfo) {
            var version int
            if s.conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version) == nil && version == db.SchemaVersion {
                return s.conn, nil
            }
        }
        _ = s.conn.Close()
        s.conn = nil
        s.writable = false
        s.fileInfo = nil
    }
    database, err := db.Open(ctx, s.Path, write)
    if err != nil {
        return nil, err
    }
    if s.conn != nil {
        _ = s.conn.Close()
    }
    s.conn = database
    s.writable = write
    s.fileInfo, _ = os.Stat(s.Path)
    return database, nil
}

// Existing reads a saved personal project choice, or an empty choice.
func (s *Store) Existing(root string) (config.Project, error) {
    var p config.Project
    database, err := s.open(context.Background(), false)
    if os.IsNotExist(err) {
        return p, nil
    }
    if err != nil {
        return p, stateError(err)
    }
    err = database.QueryRow("SELECT id,root,target FROM projects WHERE root=?", root).Scan(&p.ID, &p.Root, &p.Target)
    if errors.Is(err, sql.ErrNoRows) {
        return p, nil
    }
    return p, stateError(err)
}

// Select atomically establishes the stable project identity and optional target.
func (s *Store) Select(ctx context.Context, root, target string) (config.Project, error) {
    var p config.Project
    if !filepath.IsAbs(root) || (target != "" && !config.ValidName(target)) {
        return p, fault.New("BAD_CONFIG", "invalid_target", nil)
    }
    database, err := s.open(ctx, true)
    if err != nil {
        return p, stateError(err)
    }
    tx, err := database.BeginTx(ctx, nil)
    if err != nil {
        return p, stateError(err)
    }
    defer tx.Rollback()
    var id [12]byte
    if _, err = rand.Read(id[:]); err != nil {
        return p, err
    }
    _, err = tx.ExecContext(ctx, "INSERT INTO projects(root,id,target) VALUES(?,?,?) ON CONFLICT(root) DO NOTHING", root, "p_"+hex.EncodeToString(id[:]), target)
    if err == nil && target != "" {
        _, err = tx.ExecContext(ctx, "UPDATE projects SET target=? WHERE root=?", target, root)
    }
    if err == nil {
        err = tx.QueryRowContext(ctx, "SELECT id,root,target FROM projects WHERE root=?", root).Scan(&p.ID, &p.Root, &p.Target)
    }
    if err == nil {
        err = tx.Commit()
    }
    return p, stateError(err)
}

func stateError(err error) error {
    if err == nil {
        return nil
    }
    var f *fault.Error
    if errors.As(err, &f) {
        return err
    }
    return fault.Wrap("BAD_CONFIG", "run_state", err)
}

func loadRun(ctx context.Context, q interface {
    QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (task.RunRef, error) {
    return scanRun(q.QueryRowContext(ctx, "SELECT id,project_id,submission,attempted_at,data,metadata FROM runs WHERE id=?", id).Scan)
}

func scanRun(scan func(...any) error) (task.RunRef, error) {
    var id, projectID, submission string
    var attempted sql.NullString
    var data, meta []byte
    var ref task.RunRef
    if err := scan(&id, &projectID, &submission, &attempted, &data, &meta); err != nil {
        return ref, err
    }
    if json.Unmarshal(data, &ref) != nil || !task.ValidRun(ref) ||
        ref.ID != id || ref.ProjectID != projectID || ref.Submission != submission || attempted.Valid != (ref.AttemptedAt != nil) {
        return task.RunRef{}, fault.New("BAD_CONFIG", "run_state", nil)
    }
    if attempted.Valid {
        stamp, err := time.Parse(time.RFC3339Nano, attempted.String)
        if err != nil || !stamp.Equal(*ref.AttemptedAt) {
            return task.RunRef{}, fault.New("BAD_CONFIG", "run_state", nil)
        }
    }
    if len(meta) > 0 {
        var md task.RunMetadata
        if json.Unmarshal(meta, &md) != nil {
            return task.RunRef{}, fault.New("BAD_CONFIG", "run_state", nil)
        }
        ref.Name = md.Name
        ref.Tags = md.Tags
    }
    return ref, nil
}

func sameBinding(a, b task.RunRef) bool {
    return a.ProjectID == b.ProjectID && a.RemoteDir == b.RemoteDir && a.Runner == b.Runner && a.Target == b.Target && a.Version == b.Version && a.QueueRequestID == b.QueueRequestID && reflect.DeepEqual(a.Connection, b.Connection) && slices.Equal(a.Outputs, b.Outputs)
}

// SaveRun commits the locator and submission intent before remote side effects.
func (s *Store) SaveRun(ctx context.Context, ref task.RunRef) error {
    if !task.ValidRun(ref) {
        return fault.New("BAD_CONFIG", "run_state", nil)
    }
    database, err := s.open(ctx, true)
    if err != nil {
        return stateError(err)
    }
    tx, err := database.BeginTx(ctx, nil)
    if err != nil {
        return stateError(err)
    }
    defer tx.Rollback()
    old, err := loadRun(ctx, tx, ref.ID)
    if err == nil {
        if !sameBinding(old, ref) {
            return stateError(errors.New("RUN_REFERENCE_CONFLICT"))
        }
        if old.Cleanup != nil || old.Submission == "submitted" && ref.Submission != "submitted" {
            ref = old
        } else if old.Submission == "queued" && (ref.Submission == "preparing" || ref.Submission == "uncertain") {
            ref = old
        }
    } else if !errors.Is(err, sql.ErrNoRows) {
        return stateError(err)
    }
    data, err := json.Marshal(ref)
    if err != nil {
        return err
    }
    var attempted any
    if ref.AttemptedAt != nil {
        attempted = ref.AttemptedAt.UTC().Format("2006-01-02T15:04:05.000000000Z")
    }
    created := ref.CreatedAt.UTC().Format("2006-01-02T15:04:05.000000000Z")
    _, err = tx.ExecContext(ctx, `INSERT INTO runs(id,project_id,created_at,attempted_at,submission,queue_request_id,data) VALUES(?,?,?,?,?,?,?)
        ON CONFLICT(id) DO UPDATE SET attempted_at=excluded.attempted_at,submission=excluded.submission,data=excluded.data`,
        ref.ID, ref.ProjectID, created, attempted, ref.Submission, ref.QueueRequestID, data)
    if err == nil {
        err = tx.Commit()
    }
    return stateError(err)
}

// Run reads one explicit project-scoped identity, including preparation attempts.
func (s *Store) Run(projectID, id string) (task.RunRef, error) {
    database, err := s.open(context.Background(), false)
    if os.IsNotExist(err) {
        return task.RunRef{}, fault.New("RUN_NOT_FOUND", "run_not_found", nil)
    }
    if err != nil {
        return task.RunRef{}, stateError(err)
    }
    ref, err := scanRun(database.QueryRow("SELECT id,project_id,submission,attempted_at,data,metadata FROM runs WHERE project_id=? AND id=?", projectID, id).Scan)
    if errors.Is(err, sql.ErrNoRows) {
        return task.RunRef{}, fault.New("RUN_NOT_FOUND", "run_not_found", nil)
    }
    return ref, stateError(err)
}

// Runs returns one project's submitted, uncertain, or queued locators, latest first.
func (s *Store) Runs(projectID string) ([]task.RunRef, error) {
    result := []task.RunRef{}
    database, err := s.open(context.Background(), false)
    if os.IsNotExist(err) {
        return result, nil
    }
    if err != nil {
        return nil, stateError(err)
    }
    rows, err := database.Query("SELECT id,project_id,submission,attempted_at,data,metadata FROM runs WHERE project_id=? AND submission!='preparing' ORDER BY COALESCE(attempted_at, created_at) DESC, id", projectID)
    if err != nil {
        return nil, stateError(err)
    }
    defer rows.Close()
    for rows.Next() {
        ref, err := scanRun(rows.Scan)
        if err != nil {
            return nil, stateError(err)
        }
        result = append(result, ref)
    }
    return result, stateError(rows.Err())
}

// RecordCleanup changes retained availability; late replies cannot undo deletion.
func (s *Store) RecordCleanup(ctx context.Context, ref task.RunRef, cleanup *task.RunCleanup) error {
    if !task.ValidRun(ref) || cleanup != nil && !cleanup.Valid() {
        return fault.New("BAD_CONFIG", "run_state", nil)
    }
    database, err := s.open(ctx, true)
    if err != nil {
        return stateError(err)
    }
    tx, err := database.BeginTx(ctx, nil)
    if err != nil {
        return stateError(err)
    }
    defer tx.Rollback()
    current, err := loadRun(ctx, tx, ref.ID)
    if err != nil {
        return stateError(err)
    }
    if !sameBinding(current, ref) {
        return stateError(errors.New("RUN_REFERENCE_CONFLICT"))
    }
    if current.Cleanup != nil && current.Cleanup.CleanedAt != nil {
        return nil
    }
    if cleanup == nil && (ref.Cleanup == nil || current.Cleanup == nil || !current.Cleanup.RequestedAt.Equal(ref.Cleanup.RequestedAt)) {
        return nil
    }
    if cleanup != nil && cleanup.CleanedAt == nil && current.Cleanup != nil {
        return nil
    }
    current.Cleanup = cleanup
    data, err := json.Marshal(current)
    if err != nil {
        return err
    }
    _, err = tx.ExecContext(ctx, "UPDATE runs SET data=? WHERE id=?", data, ref.ID)
    if err == nil {
        err = tx.Commit()
    }
    return stateError(err)
}

// RunMetadata reads immutable navigation labels for one run.
func (s *Store) RunMetadata(projectID, id string) (task.RunMetadata, error) {
    var out task.RunMetadata
    database, err := s.open(context.Background(), false)
    if os.IsNotExist(err) {
        return out, nil
    }
    if err != nil {
        return out, stateError(err)
    }
    var data []byte
    err = database.QueryRow("SELECT metadata FROM runs WHERE project_id=? AND id=?", projectID, id).Scan(&data)
    if errors.Is(err, sql.ErrNoRows) || len(data) == 0 {
        return out, nil
    }
    if err == nil {
        err = json.Unmarshal(data, &out)
    }
    return out, stateError(err)
}

// SaveRunMetadata binds normalized labels once, before submission.
func (s *Store) SaveRunMetadata(ctx context.Context, projectID, id string, next task.RunMetadata) error {
    next, err := task.NormalizeRunMetadata(next)
    if err != nil {
        return err
    }
    database, err := s.open(ctx, true)
    if err != nil {
        return stateError(err)
    }
    tx, err := database.BeginTx(ctx, nil)
    if err != nil {
        return stateError(err)
    }
    defer tx.Rollback()
    ref, err := loadRun(ctx, tx, id)
    if errors.Is(err, sql.ErrNoRows) || err == nil && ref.ProjectID != projectID {
        return fault.New("RUN_NOT_FOUND", "run_not_found", nil)
    }
    if err != nil {
        return stateError(err)
    }
    var oldData []byte
    err = tx.QueryRowContext(ctx, "SELECT metadata FROM runs WHERE id=?", id).Scan(&oldData)
    if err != nil && !errors.Is(err, sql.ErrNoRows) {
        return stateError(err)
    }
    if len(oldData) > 0 {
        var old task.RunMetadata
        if err = json.Unmarshal(oldData, &old); err != nil {
            return stateError(err)
        }
        if old.Name != next.Name || !slices.Equal(old.Tags, next.Tags) {
            return fault.New("BAD_CONFIG", "run_metadata_immutable", nil)
        }
        return nil
    }
    data, err := json.Marshal(next)
    if err != nil {
        return err
    }
    _, err = tx.ExecContext(ctx, "UPDATE runs SET metadata=? WHERE id=?", data, id)
    if err == nil {
        err = tx.Commit()
    }
    return stateError(err)
}

// RunObservation returns dated public facts and the last query failure.
func (s *Store) RunObservation(projectID, id string) (task.RunObservation, error) {
    var out task.RunObservation
    database, err := s.open(context.Background(), false)
    if os.IsNotExist(err) {
        return out, nil
    }
    if err != nil {
        return out, stateError(err)
    }
    var data []byte
    err = database.QueryRow("SELECT observation FROM runs WHERE project_id=? AND id=?", projectID, id).Scan(&data)
    if errors.Is(err, sql.ErrNoRows) || len(data) == 0 {
        return out, nil
    }
    if err == nil {
        err = json.Unmarshal(data, &out)
    }
    return out, stateError(err)
}

// SaveRunObservation merges independent success/failure observations atomically.
func (s *Store) SaveRunObservation(ctx context.Context, projectID, id string, next task.RunObservation) error {
    database, err := s.open(ctx, true)
    if err != nil {
        return stateError(err)
    }
    tx, err := database.BeginTx(ctx, nil)
    if err != nil {
        return stateError(err)
    }
    defer tx.Rollback()
    ref, err := loadRun(ctx, tx, id)
    if errors.Is(err, sql.ErrNoRows) || err == nil && ref.ProjectID != projectID {
        return fault.New("RUN_NOT_FOUND", "run_not_found", nil)
    }
    if err != nil {
        return stateError(err)
    }
    var data []byte
    var old task.RunObservation
    err = tx.QueryRowContext(ctx, "SELECT observation FROM runs WHERE id=?", id).Scan(&data)
    if err == nil && len(data) > 0 {
        err = json.Unmarshal(data, &old)
    }
    if err != nil && !errors.Is(err, sql.ErrNoRows) {
        return stateError(err)
    }
    if next.Last != nil && (old.Last == nil || next.Last.ObservedAt.After(old.Last.ObservedAt)) {
        if old.Last == nil || !wire.Terminal(old.Last.Status) || sameOutcome(old.Last, next.Last) {
            if old.Last != nil && next.Last.LogTail == "" && old.Last.LogTail != "" {
                merged := *next.Last
                merged.LogTail = old.Last.LogTail
                old.Last = &merged
            } else {
                old.Last = next.Last
            }
        }
    }
    if next.Failure != nil && (old.Failure == nil || next.Failure.ObservedAt.After(old.Failure.ObservedAt)) {
        old.Failure = next.Failure
    }
    data, err = json.Marshal(old)
    if err != nil {
        return err
    }
    _, err = tx.ExecContext(ctx, "UPDATE runs SET observation=? WHERE id=?", data, id)
    if err == nil {
        err = tx.Commit()
    }
    return stateError(err)
}

func sameOutcome(a, b *task.ObservedRun) bool {
    left, right := *a, *b
    left.ObservedAt, right.ObservedAt = time.Time{}, time.Time{}
    left.LogTail, right.LogTail = "", ""
    return reflect.DeepEqual(left, right)
}
