// Package queuestate owns the private machine/user admission ledger and GPU slot allocation.
// Transactions never span input copies, process starts or observations.
package queuestate

import (
    "context"
    "database/sql"
    "encoding/json"
    "errors"
    "net/url"
    "os"
    "path"
    "path/filepath"
    "regexp"
    "slices"
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/localpath"
    "github.com/elebirds/loaf/internal/privatefs"
    "github.com/elebirds/loaf/internal/queue"
    "github.com/elebirds/loaf/internal/wire"
    "modernc.org/sqlite"
)

const SchemaVersion = 6
const applicationID = 0x4c514555

const schema = `
CREATE TABLE queue_owner(
    singleton INTEGER PRIMARY KEY CHECK(singleton=1),
    host_identity TEXT NOT NULL,
    host_binding TEXT NOT NULL,
    software_version TEXT NOT NULL,
    compatibility_series TEXT NOT NULL,
    target_id TEXT NOT NULL UNIQUE,
    slots INTEGER NOT NULL CHECK(slots BETWEEN 0 AND 64),
    gpus TEXT NOT NULL DEFAULT '[]',
    gpus_per_slot INTEGER NOT NULL DEFAULT 1 CHECK(gpus_per_slot BETWEEN 1 AND 64),
    idle_shutdown_millis INTEGER NOT NULL DEFAULT 0 CHECK(idle_shutdown_millis >= 0),
    paused INTEGER NOT NULL CHECK(paused IN (0,1))
);
CREATE TABLE queue_requests(
    sequence INTEGER PRIMARY KEY,
    run_id TEXT NOT NULL UNIQUE,
    project_id TEXT NOT NULL,
    root TEXT NOT NULL,
    version TEXT NOT NULL,
    priority INTEGER NOT NULL,
    state TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    attempted_at DATETIME,
    slot_index INTEGER,
    gpu_ids TEXT,
    reason_code TEXT NOT NULL DEFAULT '',
    execution BLOB
);
CREATE INDEX queue_state ON queue_requests(state,priority DESC,sequence);
PRAGMA application_id=1280394581;
PRAGMA user_version=6;
`

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,95}$`)

// Identity is the independently observed host/user identity and optional frozen
// cloud instance binding.
type Identity struct{ Host, Binding, Version string }

// Store is one bounded SQLite connection; OS ownership locks remain external.
type Store struct {
    database *sql.DB
    Path     string
    TargetID string
}

// Entry retains the private frozen input separately from its public request.
type Entry struct {
    Request   queue.Request
    Execution wire.Request
}

type rebindMode int

const (
    rebindNever rebindMode = iota
    rebindIfIdle
    rebindReset
)

// Open opens or initializes a queue ledger with strict host identity verification.
func Open(ctx context.Context, path string, identity Identity, write bool) (*Store, error) {
    return open(ctx, path, identity, write, rebindNever)
}

// OpenAutoRebind allows automatically adopting a cloned ledger with no unfinished work.
func OpenAutoRebind(ctx context.Context, path string, identity Identity, write bool) (*Store, error) {
    return open(ctx, path, identity, write, rebindIfIdle)
}

// OpenForReset opens a writable queue ledger for an explicit host rebind/reset,
// allowing caller target verification before clearing stale reservations.
func OpenForReset(ctx context.Context, path string, identity Identity) (*Store, error) {
    return open(ctx, path, identity, true, rebindReset)
}

func open(ctx context.Context, path string, identity Identity, write bool, rebind rebindMode) (*Store, error) {
    if !filepath.IsAbs(path) || write && identity.Host == "" {
        return nil, errors.New("QUEUE_IDENTITY_MISMATCH")
    }
    if write {
        if err := privatefs.MkdirAll(filepath.Dir(path)); err != nil {
            return nil, err
        }
    }
    if err := privatefs.Check(filepath.Dir(path), true); err != nil {
        if errors.Is(err, privatefs.ErrUnsafe) {
            return nil, errors.New("QUEUE_UNSAFE_STATE")
        }
        return nil, err
    }
    if write {
        file, err := privatefs.Create(path)
        if err == nil {
            err = file.Close()
        }
        if err != nil && !errors.Is(err, os.ErrExist) {
            return nil, err
        }
    }
    for _, name := range []string{filepath.Dir(path), path, path + "-wal", path + "-shm"} {
        err := privatefs.Check(name, name == filepath.Dir(path))
        if errors.Is(err, os.ErrNotExist) && (name == path+"-wal" || name == path+"-shm") {
            continue
        }
        if errors.Is(err, privatefs.ErrUnsafe) {
            return nil, errors.New("QUEUE_UNSAFE_STATE")
        }
        if err != nil {
            return nil, err
        }
    }
    u := localpath.FileURL(path)
    mode := "ro"
    if write {
        mode = "rw"
    }
    q := url.Values{"mode": {mode}, "_pragma": {"busy_timeout(2000)", "foreign_keys(1)"}, "_txlock": {"immediate"}}
    u.RawQuery = q.Encode()
    database, err := sql.Open("sqlite", u.String())
    if err != nil {
        return nil, err
    }
    database.SetMaxOpenConns(1)
    s := &Store{database: database, Path: path}
    fail := func(err error) (*Store, error) { database.Close(); return nil, err }
    var version, app int
    if err = database.QueryRowContext(ctx, "SELECT user_version, application_id FROM pragma_user_version, pragma_application_id").Scan(&version, &app); err != nil {
        return fail(err)
    }
    if version == 0 && app == 0 && write {
        tx, err := database.BeginTx(ctx, nil)
        if err != nil {
            return fail(err)
        }
        var count int
        err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version)
        if err == nil && version == 0 {
            err = tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master").Scan(&count)
            if err == nil && count != 0 {
                err = errors.New("QUEUE_BAD_SCHEMA")
            }
            if err == nil {
                _, err = tx.ExecContext(ctx, schema)
            }
            if err == nil {
                _, err = tx.ExecContext(ctx, "INSERT INTO queue_owner VALUES(1,?,?,?,?,'target_'||lower(hex(randomblob(12))),1,'[]',1,0,0)", identity.Host, identity.Binding, identity.Version, wire.StateSeries(wire.Version))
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
        if err = database.QueryRowContext(ctx, "SELECT user_version, application_id FROM pragma_user_version, pragma_application_id").Scan(&version, &app); err != nil {
            return fail(err)
        }
    }
    if version != SchemaVersion || app != applicationID {
        return fail(errors.New("QUEUE_BAD_SCHEMA"))
    }
    var savedHost, savedBinding, savedVersion, series string
    if err = database.QueryRowContext(ctx, "SELECT host_identity,host_binding,software_version,compatibility_series,target_id FROM queue_owner WHERE singleton=1").Scan(&savedHost, &savedBinding, &savedVersion, &series, &s.TargetID); err != nil {
        return fail(err)
    }
    if series != wire.StateSeries(wire.Version) {
        return fail(errors.New("QUEUE_BAD_SCHEMA"))
    }
    if identity.Version != "" && !wire.CompatibleVersion(identity.Version, savedVersion) {
        return fail(errors.New("VERSION_MISMATCH"))
    }
    hostChanged := differentHost(savedHost, savedBinding, identity)
    if hostChanged && (!write || rebind == rebindNever) {
        return fail(errors.New("QUEUE_IDENTITY_MISMATCH"))
    }
    if write {
        var journal string
        if err = database.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil {
            return fail(errors.New("QUEUE_WRITE_FAILED"))
        }
        if !strings.EqualFold(journal, "wal") {
            if err = database.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil || !strings.EqualFold(journal, "wal") {
                return fail(errors.New("QUEUE_WRITE_FAILED"))
            }
        }
        if _, err = database.ExecContext(ctx, "PRAGMA synchronous=FULL"); err != nil {
            return fail(err)
        }
        conn, err := database.Conn(ctx)
        if err != nil {
            return fail(errors.New("QUEUE_WRITE_FAILED"))
        }
        err = conn.Raw(func(raw any) error { _, err := raw.(sqlite.FileControl).FileControlPersistWAL("main", 1); return err })
        _ = conn.Close()
        if err != nil {
            return fail(errors.New("QUEUE_WRITE_FAILED"))
        }
    }
    if hostChanged && rebind == rebindIfIdle {
        if err = s.rebindIfIdle(ctx, identity); err != nil {
            return fail(err)
        }
    }
    return s, nil
}

func differentHost(host, binding string, identity Identity) bool {
    return (identity.Host != "" && host != identity.Host) || (identity.Binding != "" && binding != "" && binding != identity.Binding)
}

// HostChanged distinguishes clone adoption from a same-host reset.
func (s *Store) HostChanged(ctx context.Context, identity Identity) (bool, error) {
    var host, binding string
    err := s.database.QueryRowContext(ctx, "SELECT host_identity,host_binding FROM queue_owner WHERE singleton=1").Scan(&host, &binding)
    return differentHost(host, binding, identity), err
}

const unfinishedQuery = "SELECT EXISTS(SELECT 1 FROM queue_requests WHERE state IN('dispatching','unconfirmed','submitted','queued'))"

// HasUnfinished reports waiting or reserved work.
func (s *Store) HasUnfinished(ctx context.Context) (bool, error) {
    var busy bool
    err := s.database.QueryRowContext(ctx, unfinishedQuery).Scan(&busy)
    return busy, err
}

func (s *Store) rebindIfIdle(ctx context.Context, identity Identity) error {
    tx, err := s.database.BeginTx(ctx, nil)
    if err != nil {
        return err
    }
    defer tx.Rollback()
    var busy bool
    if err = tx.QueryRowContext(ctx, unfinishedQuery).Scan(&busy); err != nil {
        return err
    }
    if busy {
        return errors.New("QUEUE_IDENTITY_MISMATCH")
    }
    if _, err = tx.ExecContext(ctx, "UPDATE queue_owner SET host_identity=?, host_binding=?, software_version=? WHERE singleton=1",
        identity.Host, identity.Binding, identity.Version); err != nil {
        return err
    }
    return tx.Commit()
}

func (s *Store) rebindIdentity(ctx context.Context, identity Identity) error {
    tx, err := s.database.BeginTx(ctx, nil)
    if err != nil {
        return err
    }
    defer tx.Rollback()
    var host, binding string
    if err = tx.QueryRowContext(ctx, "SELECT host_identity,host_binding FROM queue_owner WHERE singleton=1").Scan(&host, &binding); err != nil {
        return err
    }
    hostChanged := differentHost(host, binding, identity)
    if _, err = tx.ExecContext(ctx, "UPDATE queue_owner SET host_identity=?, host_binding=?, software_version=? WHERE singleton=1",
        identity.Host, identity.Binding, identity.Version); err != nil {
        return err
    }
    // A clone may retain history but must never submit its donor's backlog.
    _, err = tx.ExecContext(ctx, `UPDATE queue_requests SET
        state=CASE WHEN state='queued' THEN 'canceled' ELSE 'completed' END,
        reason_code='HOST_REBOUND', slot_index=NULL, gpu_ids=NULL, execution=NULL, updated_at=?
        WHERE state IN('dispatching','unconfirmed','submitted') OR (? AND state='queued')`, time.Now().UTC(), hostChanged)
    if err != nil {
        return err
    }
    return tx.Commit()
}

// Reset explicitly rebinds host identity and clears stuck active reservations.
func (s *Store) Reset(ctx context.Context, identity Identity) (queue.Status, error) {
    if err := s.rebindIdentity(ctx, identity); err != nil {
        return queue.Status{}, err
    }
    return s.Status(ctx)
}

func (s *Store) Close() error { return s.database.Close() }

// Status observes configured and reserved capacity including GPU settings.
func (s *Store) Status(ctx context.Context) (queue.Status, error) {
    result := queue.Status{TargetID: s.TargetID}
    var gpusRaw string
    err := s.database.QueryRowContext(ctx, `SELECT slots,gpus,gpus_per_slot,idle_shutdown_millis,paused,
        (SELECT count(*) FROM queue_requests WHERE state IN('dispatching','unconfirmed','submitted')),
        (SELECT count(*) FROM queue_requests WHERE state='queued')
        FROM queue_owner WHERE singleton=1`).Scan(
        &result.Slots, &gpusRaw, &result.GPUsPerSlot, &result.IdleShutdownMillis, &result.Paused, &result.Reserved, &result.Queued,
    )
    if err != nil {
        return result, err
    }
    if gpusRaw != "" {
        if err = json.Unmarshal([]byte(gpusRaw), &result.GPUs); err != nil {
            return result, errors.New("QUEUE_BAD_SCHEMA")
        }
    }
    return result, nil
}

// ConfigureOptions updates slot count, optional GPU pool, gpus-per-slot, and idle-shutdown.
func (s *Store) ConfigureOptions(ctx context.Context, slots int, gpus []string, gpusPerSlot int, idleShutdownMillis *int64) (queue.Status, error) {
    if slots < 1 || slots > 64 {
        return queue.Status{}, errors.New("QUEUE_INVALID_SLOTS")
    }
    if gpusPerSlot < 0 || gpusPerSlot > 64 {
        return queue.Status{}, errors.New("QUEUE_INVALID_SLOTS")
    }
    if idleShutdownMillis != nil && *idleShutdownMillis < 0 {
        return queue.Status{}, errors.New("QUEUE_BAD_REQUEST")
    }
    tx, err := s.database.BeginTx(ctx, nil)
    if err != nil {
        return queue.Status{}, err
    }
    defer tx.Rollback()
    var reserved int
    var curGPUsRaw string
    var curGPUsPerSlot int
    var curIdle int64
    if err = tx.QueryRowContext(ctx, "SELECT gpus,gpus_per_slot,idle_shutdown_millis,(SELECT count(*) FROM queue_requests WHERE state IN('dispatching','unconfirmed','submitted')) FROM queue_owner WHERE singleton=1").Scan(&curGPUsRaw, &curGPUsPerSlot, &curIdle, &reserved); err != nil {
        return queue.Status{}, err
    }
    var curGPUs []string
    if curGPUsRaw != "" {
        if err = json.Unmarshal([]byte(curGPUsRaw), &curGPUs); err != nil {
            return queue.Status{}, errors.New("QUEUE_BAD_SCHEMA")
        }
    }
    if slots < reserved {
        return queue.Status{}, errors.New("QUEUE_CAPACITY_BUSY")
    }
    effectiveGPUs := curGPUs
    if gpus != nil {
        if reserved > 0 && !slices.Equal(curGPUs, gpus) {
            return queue.Status{}, errors.New("QUEUE_CAPACITY_BUSY")
        }
        encoded, err := json.Marshal(gpus)
        if err != nil {
            return queue.Status{}, errors.New("QUEUE_BAD_REQUEST")
        }
        effectiveGPUs = gpus
        curGPUsRaw = string(encoded)
    }
    if gpusPerSlot > 0 {
        if reserved > 0 && gpusPerSlot != curGPUsPerSlot {
            return queue.Status{}, errors.New("QUEUE_CAPACITY_BUSY")
        }
        curGPUsPerSlot = gpusPerSlot
    }
    if len(effectiveGPUs) > 0 && curGPUsPerSlot > 1 && slots*curGPUsPerSlot > len(effectiveGPUs) {
        return queue.Status{}, errors.New("QUEUE_INVALID_SLOTS")
    }
    if idleShutdownMillis != nil {
        curIdle = *idleShutdownMillis
    }
    if _, err = tx.ExecContext(ctx, "UPDATE queue_owner SET slots=?,gpus=?,gpus_per_slot=?,idle_shutdown_millis=? WHERE singleton=1",
        slots, curGPUsRaw, curGPUsPerSlot, curIdle); err != nil {
        return queue.Status{}, err
    }
    if err = tx.Commit(); err != nil {
        return queue.Status{}, err
    }
    return s.Status(ctx)
}

// Disable leaves history readable. A zero capacity rejects new admissions
// and cancels idle shutdown without affecting other machine settings.
func (s *Store) Disable(ctx context.Context) error {
    result, err := s.database.ExecContext(ctx, "UPDATE queue_owner SET slots=0, paused=0, idle_shutdown_millis=0 WHERE singleton=1 AND NOT ("+unfinishedQuery+")")
    if err != nil {
        return err
    }
    if n, err := result.RowsAffected(); err != nil || n != 1 {
        return errors.New("QUEUE_CAPACITY_BUSY")
    }
    return nil
}

func (s *Store) SetPaused(ctx context.Context, paused bool) (queue.Status, error) {
    result, err := s.database.ExecContext(ctx, "UPDATE queue_owner SET paused=? WHERE singleton=1 AND slots>0", paused)
    if err != nil {
        return queue.Status{}, err
    }
    if n, err := result.RowsAffected(); err != nil {
        return queue.Status{}, err
    } else if n == 0 {
        return queue.Status{}, errors.New("QUEUE_NOT_ENABLED")
    }
    return s.Status(ctx)
}

func (s *Store) validRequest(r queue.Request, e wire.Request) bool {
    return r.FormatVersion == queue.Version && idPattern.MatchString(r.RunID) && idPattern.MatchString(r.ProjectID) &&
        r.TargetID == s.TargetID && !r.CreatedAt.IsZero() && path.IsAbs(e.Root) && e.Version != ""
}

// Enqueue assigns the remote sequence only after the Run copy is ready.
// The insert checks capacity and cannot overwrite a prior cancellation.
func (s *Store) Enqueue(ctx context.Context, r queue.Request, e wire.Request) (Entry, error) {
    if !s.validRequest(r, e) {
        return Entry{}, errors.New("QUEUE_BAD_REQUEST")
    }
    root, version := e.Root, e.Version
    e.Root, e.Version, e.ProjectID, e.RunID = "", "", "", ""
    execution, err := json.Marshal(e)
    if err != nil || len(execution) > 900<<10 {
        return Entry{}, errors.New("QUEUE_BAD_REQUEST")
    }
    tx, err := s.database.BeginTx(ctx, nil)
    if err != nil {
        return Entry{}, err
    }
    defer tx.Rollback()
    err = tx.QueryRowContext(ctx, `INSERT INTO queue_requests(run_id,project_id,root,version,priority,state,created_at,updated_at,execution)
        SELECT ?,?,?,?,?,'queued',?,?,? FROM queue_owner WHERE slots>0
        ON CONFLICT(run_id) DO NOTHING RETURNING sequence`,
        r.RunID, r.ProjectID, root, version, r.Priority, r.CreatedAt.UTC(), time.Now().UTC(), execution).Scan(&r.Sequence)
    if err != nil && !errors.Is(err, sql.ErrNoRows) {
        return Entry{}, err
    }
    saved, readErr := s.entry(tx.QueryRowContext(ctx, selectRanked+" WHERE run_id=?", r.RunID))
    if errors.Is(readErr, sql.ErrNoRows) {
        return Entry{}, errors.New("QUEUE_NOT_ENABLED")
    }
    if readErr != nil {
        return Entry{}, readErr
    }
    if err != nil {
        return saved, errors.New("QUEUE_REQUEST_EXISTS")
    }
    return saved, tx.Commit()
}

type row interface{ Scan(...any) error }

const columns = "run_id,project_id,root,version,priority,state,sequence,created_at,updated_at,attempted_at,slot_index,gpu_ids,reason_code"
const selectEntry = "SELECT " + columns + ",execution,NULL FROM queue_requests"
const dispatchOrder = "priority DESC,sequence"

// Position uses the same snapshot and ordering as dispatch.
const selectRanked = "SELECT " + columns + `,execution,CASE WHEN q.state='queued' THEN
    (SELECT 1+count(*) FROM queue_requests p WHERE p.state='queued'
     AND (p.priority>q.priority OR (p.priority=q.priority AND p.sequence<q.sequence))) END
    FROM queue_requests q`

func (s *Store) entry(row row) (Entry, error) {
    var e Entry
    var gpus, private []byte
    var root, version string
    r := &e.Request
    r.FormatVersion, r.TargetID = queue.Version, s.TargetID
    if err := row.Scan(&r.RunID, &r.ProjectID, &root, &version,
        &r.Priority, &r.State, &r.Sequence, &r.CreatedAt, &r.UpdatedAt, &r.AttemptedAt,
        &r.SlotIndex, &gpus, &r.ReasonCode, &private, &r.Position); err != nil {
        return Entry{}, err
    }
    if gpus != nil && json.Unmarshal(gpus, &r.GPUIDs) != nil ||
        private != nil && json.Unmarshal(private, &e.Execution) != nil {
        return Entry{}, errors.New("QUEUE_BAD_SCHEMA")
    }
    e.Execution.Root, e.Execution.Version = root, version
    return e, nil
}

func (s *Store) Run(ctx context.Context, id string) (Entry, error) {
    return s.entry(s.database.QueryRowContext(ctx, selectRanked+" WHERE run_id=?", id))
}

// WaitForDispatch keeps the wait on the remote machine. Each read releases
// the database before sleeping. Only the final snapshot needs a queue rank.
func (s *Store) WaitForDispatch(ctx context.Context, id string, wait time.Duration) error {
    deadline := time.Now().Add(wait)
    for time.Now().Before(deadline) {
        var state string
        if err := s.database.QueryRowContext(ctx, "SELECT state FROM queue_requests WHERE run_id=?", id).Scan(&state); err != nil {
            return err
        }
        if state != "queued" && state != "dispatching" {
            return nil
        }
        select {
        case <-ctx.Done():
            return ctx.Err()
        case <-time.After(min(time.Second, time.Until(deadline))):
        }
    }
    return nil
}

// List returns only live work, across project aliases.
func (s *Store) List(ctx context.Context, limit int) ([]Entry, bool, error) {
    if limit < 1 || limit > 1000 {
        return nil, false, errors.New("QUEUE_BAD_REQUEST")
    }
    rows, err := s.database.QueryContext(ctx, "SELECT "+columns+`,NULL,NULL FROM queue_requests
        WHERE state IN('dispatching','unconfirmed','submitted','queued')
        ORDER BY state='queued',`+dispatchOrder+" LIMIT ?", limit+1)
    if err != nil {
        return nil, false, err
    }
    defer rows.Close()
    result := []Entry{}
    position := 0
    for rows.Next() {
        if len(result) == limit {
            return result, true, nil
        }
        e, err := s.entry(rows)
        if err != nil {
            return result, false, err
        }
        if e.Request.State == "queued" {
            position++
            e.Request.Position = new(position)
        }
        result = append(result, e)
    }
    return result, false, rows.Err()
}

func saveEntry(ctx context.Context, tx *sql.Tx, e *Entry) error {
    r := &e.Request
    r.Position = nil
    gpus, _ := json.Marshal(r.GPUIDs)
    // Once accepted the Run owns the execution payload. The queue only
    // needs the binding and attempt time to observe it and release the slot.
    release := r.State == "submitted" || r.State == "completed" || r.State == "canceled"
    if release {
        e.Execution = wire.Request{Root: e.Execution.Root, Version: e.Execution.Version}
    }
    _, err := tx.ExecContext(ctx, `UPDATE queue_requests SET state=?,updated_at=?,attempted_at=?,
        slot_index=?,gpu_ids=?,reason_code=?,execution=CASE WHEN ? THEN NULL ELSE execution END WHERE run_id=?`,
        r.State, r.UpdatedAt, r.AttemptedAt, r.SlotIndex, string(gpus), r.ReasonCode, release, r.RunID)
    return err
}

// Reserve assigns the highest priority waiting requests to free slots.
func (s *Store) Reserve(ctx context.Context) ([]Entry, error) {
    tx, err := s.database.BeginTx(ctx, nil)
    if err != nil {
        return nil, err
    }
    defer tx.Rollback()
    var slots, gpusPerSlot int
    var gpusRaw string
    var paused bool
    if err = tx.QueryRowContext(ctx, `SELECT slots,gpus,gpus_per_slot,paused FROM queue_owner WHERE singleton=1`).Scan(&slots, &gpusRaw, &gpusPerSlot, &paused); err != nil {
        return nil, err
    }
    if paused {
        return []Entry{}, nil
    }
    usedSlots := map[int]bool{}
    reserved := 0
    activeRows, err := tx.QueryContext(ctx, "SELECT slot_index FROM queue_requests WHERE state IN('dispatching','unconfirmed','submitted')")
    if err != nil {
        return nil, err
    }
    for activeRows.Next() {
        var slot sql.NullInt64
        if err = activeRows.Scan(&slot); err != nil {
            activeRows.Close()
            return nil, err
        }
        reserved++
        if slot.Valid {
            usedSlots[int(slot.Int64)] = true
        }
    }
    if err = activeRows.Err(); err != nil {
        activeRows.Close()
        return nil, err
    }
    activeRows.Close()
    availableSlots := slots - reserved
    if availableSlots <= 0 {
        return []Entry{}, nil
    }
    var gpus []string
    if gpusRaw != "" {
        if err = json.Unmarshal([]byte(gpusRaw), &gpus); err != nil {
            return nil, errors.New("QUEUE_BAD_SCHEMA")
        }
    }
    freeSlots := make([]int, 0, availableSlots)
    for i := 0; i < slots && len(freeSlots) < availableSlots; i++ {
        if !usedSlots[i] {
            freeSlots = append(freeSlots, i)
        }
    }
    rows, err := tx.QueryContext(ctx, selectEntry+" WHERE state='queued' ORDER BY "+dispatchOrder+" LIMIT ?", availableSlots)
    if err != nil {
        return nil, err
    }
    selected := make([]Entry, 0, availableSlots)
    for rows.Next() {
        e, err := s.entry(rows)
        if err != nil {
            rows.Close()
            return nil, err
        }
        selected = append(selected, e)
    }
    err = rows.Err()
    rows.Close()
    if err != nil {
        return nil, err
    }
    now := time.Now().UTC()
    for i := range selected {
        e := &selected[i]
        slot := freeSlots[i]
        e.Request.State = "dispatching"
        e.Request.UpdatedAt = now
        e.Request.SlotIndex = &slot
        if gpusPerSlot > 0 && gpusPerSlot <= len(gpus) {
            assigned := make([]string, gpusPerSlot)
            for k := range assigned {
                assigned[k] = gpus[(slot*gpusPerSlot+k)%len(gpus)]
            }
            e.Request.GPUIDs = assigned
        }
        if err = saveEntry(ctx, tx, e); err != nil {
            return nil, err
        }
    }
    if err = tx.Commit(); err != nil {
        return nil, err
    }
    return selected, nil
}

// Active includes uncertain reservations so absence of a response never frees capacity silently.
func (s *Store) Active(ctx context.Context) ([]Entry, error) {
    rows, err := s.database.QueryContext(ctx, selectEntry+" WHERE state IN('dispatching','unconfirmed','submitted') ORDER BY "+dispatchOrder)
    if err != nil {
        return nil, err
    }
    defer rows.Close()
    result := []Entry{}
    for rows.Next() {
        e, err := s.entry(rows)
        if err != nil {
            return result, err
        }
        result = append(result, e)
    }
    return result, rows.Err()
}

// MarkAttempted is durable before the single process-launch boundary.
func (s *Store) MarkAttempted(ctx context.Context, id string) (Entry, error) {
    tx, err := s.database.BeginTx(ctx, nil)
    if err != nil {
        return Entry{}, err
    }
    defer tx.Rollback()
    e, err := s.entry(tx.QueryRowContext(ctx, selectEntry+" WHERE run_id=?", id))
    if err != nil {
        return e, err
    }
    if e.Request.State != "dispatching" || e.Request.AttemptedAt != nil {
        return e, errors.New("QUEUE_DISPATCH_ALREADY_ATTEMPTED")
    }
    now := time.Now().UTC()
    e.Request.AttemptedAt = &now
    e.Request.UpdatedAt = now
    if err = saveEntry(ctx, tx, &e); err != nil {
        return e, err
    }
    err = tx.Commit()
    return e, err
}

// Confirm records actual acceptance or terminal completion of the original Run.
func (s *Store) Confirm(ctx context.Context, id string, terminal bool) (Entry, error) {
    return s.outcome(ctx, id, terminal, "")
}

// Unconfirmed retains the reservation until resolved or lost.
func (s *Store) Unconfirmed(ctx context.Context, id, code string) (Entry, error) {
    return s.outcome(ctx, id, false, code)
}

// Fail records a permanent non-retryable rejection or loss and releases the slot.
func (s *Store) Fail(ctx context.Context, id, code string) (Entry, error) {
    return s.outcome(ctx, id, true, code)
}

// CompleteByRunID releases any held slot for a run that reached a terminal or forced-clean state.
func (s *Store) CompleteByRunID(ctx context.Context, runID, reason string) error {
    _, err := s.database.ExecContext(ctx, `UPDATE queue_requests SET
        state=CASE WHEN attempted_at IS NULL THEN 'canceled' ELSE 'completed' END,
        reason_code=?,slot_index=NULL,gpu_ids=NULL,execution=NULL,updated_at=?
        WHERE run_id=? AND state NOT IN('completed','canceled')`, reason, time.Now().UTC(), runID)
    return err
}

func (s *Store) outcome(ctx context.Context, id string, terminal bool, code string) (Entry, error) {
    tx, err := s.database.BeginTx(ctx, nil)
    if err != nil {
        return Entry{}, err
    }
    defer tx.Rollback()
    e, err := s.entry(tx.QueryRowContext(ctx, selectEntry+" WHERE run_id=?", id))
    if err != nil {
        return e, err
    }
    if terminal && e.Request.State == "completed" {
        return e, nil
    }
    switch e.Request.State {
    case "dispatching", "unconfirmed", "submitted":
    default:
        return e, errors.New("QUEUE_NOT_ACTIVE")
    }
    previousState, previousCode := e.Request.State, e.Request.ReasonCode
    e.Request.State = "submitted"
    e.Request.ReasonCode = ""
    if terminal {
        e.Request.State = "completed"
        e.Request.SlotIndex = nil
        e.Request.GPUIDs = nil
        e.Request.ReasonCode = code
    } else if code != "" {
        if previousState == "submitted" {
            e.Request.State = "submitted"
        } else {
            e.Request.State = "unconfirmed"
        }
        e.Request.ReasonCode = code
    }
    if e.Request.State == previousState && e.Request.ReasonCode == previousCode {
        return e, nil
    }
    e.Request.UpdatedAt = time.Now().UTC()
    if err = saveEntry(ctx, tx, &e); err != nil {
        return e, err
    }
    err = tx.Commit()
    return e, err
}

// Cancel is the durable no-start transition serialized with reservation.
func (s *Store) Cancel(ctx context.Context, id string) (Entry, error) { return s.cancel(ctx, id, nil) }

// CancelUnprepared creates a no-start tombstone even if enqueue has not arrived.
func (s *Store) CancelUnprepared(ctx context.Context, r queue.Request, e wire.Request) (Entry, error) {
    if !s.validRequest(r, e) {
        return Entry{}, errors.New("QUEUE_BAD_REQUEST")
    }
    return s.cancel(ctx, r.RunID, &Entry{Request: r, Execution: e})
}

func (s *Store) cancel(ctx context.Context, id string, fallback *Entry) (Entry, error) {
    tx, err := s.database.BeginTx(ctx, nil)
    if err != nil {
        return Entry{}, err
    }
    defer tx.Rollback()
    e, err := s.entry(tx.QueryRowContext(ctx, selectEntry+" WHERE run_id=?", id))
    if errors.Is(err, sql.ErrNoRows) && fallback != nil {
        e = *fallback
        r := &e.Request
        r.State, r.UpdatedAt = "canceled", time.Now().UTC()
        err = tx.QueryRowContext(ctx, `INSERT INTO queue_requests(run_id,project_id,root,version,priority,state,created_at,updated_at)
            VALUES(?,?,?,?,0,'canceled',?,?) RETURNING sequence`,
            id, r.ProjectID, e.Execution.Root, e.Execution.Version, r.CreatedAt.UTC(), r.UpdatedAt).Scan(&r.Sequence)
        if err != nil {
            return Entry{}, err
        }
        return e, tx.Commit()
    }
    if err != nil {
        return e, err
    }
    if fallback != nil && (e.Request.TargetID != fallback.Request.TargetID || e.Request.ProjectID != fallback.Request.ProjectID || e.Execution.Root != fallback.Execution.Root) {
        return e, errors.New("QUEUE_IDENTITY_MISMATCH")
    }
    if e.Request.State == "canceled" {
        return e, nil
    }
    if e.Request.State != "queued" {
        return e, errors.New("QUEUE_NOT_CANCELABLE")
    }
    e.Request.State = "canceled"
    e.Request.SlotIndex = nil
    e.Request.GPUIDs = nil
    e.Request.UpdatedAt = time.Now().UTC()
    if err = saveEntry(ctx, tx, &e); err != nil {
        return e, err
    }
    err = tx.Commit()
    return e, err
}

// ErrorCode bounds persistence errors before they cross the remote boundary.
func ErrorCode(err error) error {
    if err == nil {
        return nil
    }
    if errors.Is(err, sql.ErrNoRows) {
        return errors.New("QUEUE_NOT_FOUND")
    }
    switch err.Error() {
    case "QUEUE_NOT_ENABLED", "BAD_FORMAT", "BAD_COMMAND", "BAD_ENV", "UNSAFE_PATH", "PROJECT_BUSY", "SYNC_INCOMPLETE", "RUN_NOT_FOUND", "RUN_EXISTS", "WRITE_FAILED", "CLEAN_BUSY", "CLEAN_UNSAFE", "VERSION_MISMATCH", "QUEUE_IDENTITY_MISMATCH", "QUEUE_UNSAFE_STATE", "QUEUE_BAD_SCHEMA", "QUEUE_WRITE_FAILED", "QUEUE_INVALID_SLOTS", "QUEUE_CAPACITY_BUSY", "QUEUE_BAD_REQUEST", "QUEUE_REQUEST_EXISTS", "QUEUE_NOT_ACTIVE", "QUEUE_NOT_CANCELABLE", "QUEUE_DISPATCH_ALREADY_ATTEMPTED", "QUEUE_INPUT_NOT_PREPARED", "QUEUE_COORDINATOR_UNCONFIRMED", "QUEUE_CLEAN_UNCONFIRMED", "QUEUE_NO_START":
        return err
    }
    return errors.New("QUEUE_WRITE_FAILED")
}
