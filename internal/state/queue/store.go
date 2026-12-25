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

const SchemaVersion = 4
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
    id TEXT PRIMARY KEY,
    run_id TEXT NOT NULL UNIQUE,
    state TEXT NOT NULL,
    sequence INTEGER NOT NULL,
    slot_index INTEGER,
    public BLOB NOT NULL,
    execution BLOB NOT NULL,
    attempted INTEGER NOT NULL CHECK(attempted IN(0,1))
);
CREATE UNIQUE INDEX queue_sequence ON queue_requests(sequence) WHERE sequence>0;
CREATE INDEX queue_state ON queue_requests(state,sequence);
PRAGMA application_id=1280394581;
PRAGMA user_version=4;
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
    Execution queue.Execution
    Attempted bool
}

type rebindMode int

const (
    rebindNever rebindMode = iota
    rebindIfIdle
    rebindIfEmpty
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

// OpenAutoRebindIfEmpty lets a machine query adopt an existing clone only when
// it has no unfinished requests to inherit.
func OpenAutoRebindIfEmpty(ctx context.Context, path string, identity Identity) (*Store, error) {
    return open(ctx, path, identity, true, rebindIfEmpty)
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
    if write && rebind != rebindIfEmpty {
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
    if write && rebind != rebindIfEmpty {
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
    if version == 0 && app == 0 && write && rebind != rebindIfEmpty {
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
    if hostChanged && (rebind == rebindIfIdle || rebind == rebindIfEmpty) {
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

const unfinishedQuery = "SELECT EXISTS(SELECT 1 FROM queue_requests WHERE state IN('dispatching','unconfirmed','submitted','preparing','queued'))"

// HasUnfinished includes inputs still being prepared, not just admitted Runs.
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
    rows, err := tx.QueryContext(ctx, `SELECT public,execution,attempted FROM queue_requests
        WHERE state IN('dispatching','unconfirmed','submitted') OR (? AND state IN('preparing','queued'))`, hostChanged)
    if err != nil {
        return err
    }
    var stale []Entry
    for rows.Next() {
        e, err := entry(rows)
        if err != nil {
            rows.Close()
            return err
        }
        stale = append(stale, e)
    }
    if err = rows.Err(); err != nil {
        rows.Close()
        return err
    }
    rows.Close()
    now := time.Now().UTC()
    for _, e := range stale {
        switch e.Request.State {
        case "preparing", "queued":
            e.Request.State = "canceled"
        default:
            e.Request.State = "completed"
        }
        e.Request.ReasonCode = "HOST_REBOUND"
        e.Request.SlotIndex = nil
        e.Request.GPUIDs = nil
        e.Request.UpdatedAt = now
        if err = saveEntry(ctx, tx, &e); err != nil {
            return err
        }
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

// Disable leaves history readable. A zero capacity rejects new preparations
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

// Prepare durably binds one request and Run before any source side effect.
func (s *Store) Prepare(ctx context.Context, r queue.Request, e queue.Execution) (Entry, error) {
    if r.FormatVersion != queue.Version || !idPattern.MatchString(r.ID) || !idPattern.MatchString(r.RunID) || !idPattern.MatchString(r.ProjectID) || r.TargetID != s.TargetID || r.CreatedAt.IsZero() || !path.IsAbs(e.Root) || e.Version == "" {
        return Entry{}, errors.New("QUEUE_BAD_REQUEST")
    }
    r.State = "preparing"
    r.Sequence = 0
    r.Position, r.Ahead = nil, nil
    r.UpdatedAt = r.CreatedAt
    r.AttemptedAt = nil
    r.SlotIndex = nil
    r.GPUIDs = nil
    public, _ := json.Marshal(r)
    execution, err := json.Marshal(e)
    if err != nil || len(execution) > 900<<10 {
        return Entry{}, errors.New("QUEUE_BAD_REQUEST")
    }
    tx, err := s.database.BeginTx(ctx, nil)
    if err != nil {
        return Entry{}, err
    }
    defer tx.Rollback()
    var slots int
    if err := tx.QueryRowContext(ctx, "SELECT slots FROM queue_owner WHERE singleton=1").Scan(&slots); err != nil {
        return Entry{}, err
    }
    if slots == 0 {
        return Entry{}, errors.New("QUEUE_NOT_ENABLED")
    }
    existing, err := entry(tx.QueryRowContext(ctx, "SELECT public,execution,attempted FROM queue_requests WHERE id=?", r.ID))
    if err == nil {
        old, _ := json.Marshal(existing.Execution)
        if existing.Request.RunID != r.RunID || existing.Request.ProjectID != r.ProjectID || existing.Request.Name != r.Name || !slices.Equal(existing.Request.Tags, r.Tags) || !existing.Request.CreatedAt.Equal(r.CreatedAt) || string(old) != string(execution) {
            return Entry{}, errors.New("QUEUE_REQUEST_EXISTS")
        }
        return existing, nil
    }
    if !errors.Is(err, sql.ErrNoRows) {
        return Entry{}, err
    }
    _, err = tx.ExecContext(ctx, "INSERT INTO queue_requests(id,run_id,state,sequence,slot_index,public,execution,attempted) VALUES(?,?,?,?,NULL,?,?,0)",
        r.ID, r.RunID, r.State, r.Sequence, public, execution)
    if err != nil {
        return Entry{}, err
    }
    if err = tx.Commit(); err != nil {
        return Entry{}, err
    }
    return Entry{Request: r, Execution: e}, nil
}

type row interface{ Scan(...any) error }

func entry(r row, extra ...any) (Entry, error) {
    var e Entry
    var public, private []byte
    if err := r.Scan(append([]any{&public, &private, &e.Attempted}, extra...)...); err != nil {
        return e, err
    }
    if json.Unmarshal(public, &e.Request) != nil || json.Unmarshal(private, &e.Execution) != nil || e.Request.FormatVersion != queue.Version {
        return Entry{}, errors.New("QUEUE_BAD_SCHEMA")
    }
    e.Request.Position, e.Request.Ahead = nil, nil
    return e, nil
}

// Positions are derived from the same database snapshot as the returned request.
const aheadColumn = `CASE WHEN q.state='queued' THEN
    (SELECT count(*) FROM queue_requests preceding WHERE preceding.state='queued' AND preceding.sequence>0 AND preceding.sequence<q.sequence) END`

func rankedEntry(r row) (Entry, error) {
    var ahead sql.NullInt64
    e, err := entry(r, &ahead)
    if err == nil && ahead.Valid {
        n := int(ahead.Int64)
        e.Request.Ahead, e.Request.Position = &n, new(n+1)
    }
    return e, err
}

func (s *Store) Entry(ctx context.Context, id string) (Entry, error) {
    return rankedEntry(s.database.QueryRowContext(ctx, "SELECT public,execution,attempted,"+aheadColumn+" FROM queue_requests q WHERE id=?", id))
}
func (s *Store) Run(ctx context.Context, id string) (Entry, error) {
    return rankedEntry(s.database.QueryRowContext(ctx, "SELECT public,execution,attempted,"+aheadColumn+" FROM queue_requests q WHERE run_id=?", id))
}

// List returns live work before history, across project aliases.
func (s *Store) List(ctx context.Context, limit int) ([]Entry, bool, error) {
    if limit < 1 || limit > 1000 {
        return nil, false, errors.New("QUEUE_BAD_REQUEST")
    }
    rows, err := s.database.QueryContext(ctx, `SELECT public,execution,attempted,`+aheadColumn+` FROM queue_requests q ORDER BY
        CASE WHEN state IN('dispatching','unconfirmed','submitted') THEN 0 WHEN state='queued' THEN 1 WHEN state='preparing' THEN 2 ELSE 3 END,
        CASE WHEN state IN('dispatching','unconfirmed','submitted','queued') THEN sequence ELSE 0 END,
        julianday(json_extract(public,'$.updated_at')) DESC,id LIMIT ?`, limit+1)
    if err != nil {
        return nil, false, err
    }
    defer rows.Close()
    result := []Entry{}
    for rows.Next() {
        if len(result) == limit {
            return result, true, nil
        }
        e, err := rankedEntry(rows)
        if err != nil {
            return result, false, err
        }
        result = append(result, e)
    }
    return result, false, rows.Err()
}

func saveEntry(ctx context.Context, tx *sql.Tx, e *Entry) error {
    e.Request.Position, e.Request.Ahead = nil, nil
    b, err := json.Marshal(e.Request)
    if err != nil {
        return err
    }
    var slot any
    if e.Request.SlotIndex != nil {
        slot = *e.Request.SlotIndex
    }
    scrubBearer := e.Execution.WebhookBearer != "" && (e.Request.State == "completed" || e.Request.State == "canceled")
    if scrubBearer {
        e.Execution.WebhookBearer = ""
    }
    _, err = tx.ExecContext(ctx, `UPDATE queue_requests SET state=?,sequence=?,slot_index=?,public=?,attempted=?,
        execution=CASE WHEN ? THEN CAST(json_remove(execution,'$.webhook_bearer') AS BLOB) ELSE execution END WHERE id=?`,
        e.Request.State, e.Request.Sequence, slot, b, e.Attempted, scrubBearer, e.Request.ID)
    return err
}

// Admit confirms immutable prepared input and assigns a remote FIFO sequence.
func (s *Store) Admit(ctx context.Context, id string) (Entry, error) {
    tx, err := s.database.BeginTx(ctx, nil)
    if err != nil {
        return Entry{}, err
    }
    defer tx.Rollback()
    e, err := entry(tx.QueryRowContext(ctx, "SELECT public,execution,attempted FROM queue_requests WHERE id=?", id))
    if err != nil {
        return e, err
    }
    if e.Request.State == "queued" {
        return e, nil
    }
    if e.Request.State != "preparing" {
        return e, errors.New("QUEUE_NOT_PREPARING")
    }
    if err = tx.QueryRowContext(ctx, "SELECT coalesce(max(sequence),0)+1 FROM queue_requests").Scan(&e.Request.Sequence); err != nil {
        return e, err
    }
    e.Request.State = "queued"
    e.Request.UpdatedAt = time.Now().UTC()
    if err = saveEntry(ctx, tx, &e); err != nil {
        return e, err
    }
    err = tx.Commit()
    return e, err
}

// Reserve assigns the oldest queued requests to free slots in one transaction.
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
    rows, err := tx.QueryContext(ctx, `SELECT public,execution,attempted FROM queue_requests
        WHERE state='queued' ORDER BY sequence ASC, id ASC LIMIT ?`, availableSlots)
    if err != nil {
        return nil, err
    }
    selected := make([]Entry, 0, availableSlots)
    for rows.Next() {
        e, err := entry(rows)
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
    rows, err := s.database.QueryContext(ctx, "SELECT public,execution,attempted FROM queue_requests WHERE state IN('dispatching','unconfirmed','submitted') ORDER BY sequence,id")
    if err != nil {
        return nil, err
    }
    defer rows.Close()
    result := []Entry{}
    for rows.Next() {
        e, err := entry(rows)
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
    e, err := entry(tx.QueryRowContext(ctx, "SELECT public,execution,attempted FROM queue_requests WHERE id=?", id))
    if err != nil {
        return e, err
    }
    if e.Request.State != "dispatching" || e.Attempted {
        return e, errors.New("QUEUE_DISPATCH_ALREADY_ATTEMPTED")
    }
    now := time.Now().UTC()
    e.Attempted = true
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
    tx, err := s.database.BeginTx(ctx, nil)
    if err != nil {
        return err
    }
    defer tx.Rollback()
    e, err := entry(tx.QueryRowContext(ctx, "SELECT public,execution,attempted FROM queue_requests WHERE run_id=?", runID))
    if errors.Is(err, sql.ErrNoRows) {
        return nil
    }
    if err != nil {
        return err
    }
    if e.Request.State == "completed" || e.Request.State == "canceled" {
        return nil
    }
    e.Request.State = "completed"
    if !e.Attempted {
        e.Request.State = "canceled"
    }
    e.Request.ReasonCode = reason
    e.Request.SlotIndex = nil
    e.Request.GPUIDs = nil
    e.Request.UpdatedAt = time.Now().UTC()
    if err = saveEntry(ctx, tx, &e); err != nil {
        return err
    }
    return tx.Commit()
}

func (s *Store) outcome(ctx context.Context, id string, terminal bool, code string) (Entry, error) {
    tx, err := s.database.BeginTx(ctx, nil)
    if err != nil {
        return Entry{}, err
    }
    defer tx.Rollback()
    e, err := entry(tx.QueryRowContext(ctx, "SELECT public,execution,attempted FROM queue_requests WHERE id=?", id))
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

// CancelUnprepared creates a no-start tombstone even if the first prepare never arrived.
func (s *Store) CancelUnprepared(ctx context.Context, r queue.Request, e queue.Execution) (Entry, error) {
    if r.FormatVersion != queue.Version || !idPattern.MatchString(r.ID) || !idPattern.MatchString(r.RunID) || !idPattern.MatchString(r.ProjectID) || r.TargetID != s.TargetID || r.CreatedAt.IsZero() || !path.IsAbs(e.Root) || e.Version == "" {
        return Entry{}, errors.New("QUEUE_BAD_REQUEST")
    }
    return s.cancel(ctx, r.ID, &Entry{Request: r, Execution: e})
}

func (s *Store) cancel(ctx context.Context, id string, fallback *Entry) (Entry, error) {
    tx, err := s.database.BeginTx(ctx, nil)
    if err != nil {
        return Entry{}, err
    }
    defer tx.Rollback()
    e, err := entry(tx.QueryRowContext(ctx, "SELECT public,execution,attempted FROM queue_requests WHERE id=?", id))
    if errors.Is(err, sql.ErrNoRows) && fallback != nil {
        e = *fallback
        e.Request.State = "preparing"
        e.Request.Sequence = 0
        e.Request.AttemptedAt = nil
        e.Attempted = false
        public, _ := json.Marshal(e.Request)
        execution, _ := json.Marshal(e.Execution)
        _, err = tx.ExecContext(ctx, "INSERT INTO queue_requests(id,run_id,state,sequence,slot_index,public,execution,attempted) VALUES(?,?,?,?,NULL,?,?,0)",
            e.Request.ID, e.Request.RunID, "preparing", 0, public, execution)
    }
    if err != nil {
        return e, err
    }
    if fallback != nil && (e.Request.RunID != fallback.Request.RunID || e.Request.ProjectID != fallback.Request.ProjectID || e.Execution.Root != fallback.Execution.Root) {
        return e, errors.New("QUEUE_IDENTITY_MISMATCH")
    }
    if e.Request.State == "canceled" {
        return e, nil
    }
    if e.Request.State != "preparing" && e.Request.State != "queued" {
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
    case "QUEUE_NOT_ENABLED", "BAD_FORMAT", "BAD_COMMAND", "BAD_ENV", "UNSAFE_PATH", "PROJECT_BUSY", "SYNC_INCOMPLETE", "RUN_NOT_FOUND", "RUN_EXISTS", "WRITE_FAILED", "CLEAN_BUSY", "CLEAN_UNSAFE", "VERSION_MISMATCH", "QUEUE_IDENTITY_MISMATCH", "QUEUE_UNSAFE_STATE", "QUEUE_BAD_SCHEMA", "QUEUE_WRITE_FAILED", "QUEUE_INVALID_SLOTS", "QUEUE_CAPACITY_BUSY", "QUEUE_BAD_REQUEST", "QUEUE_REQUEST_EXISTS", "QUEUE_NOT_PREPARING", "QUEUE_NOT_ACTIVE", "QUEUE_NOT_CANCELABLE", "QUEUE_DISPATCH_ALREADY_ATTEMPTED", "QUEUE_INPUT_NOT_PREPARED", "QUEUE_COORDINATOR_UNCONFIRMED", "QUEUE_CLEAN_UNCONFIRMED", "QUEUE_NO_START":
        return err
    }
    return errors.New("QUEUE_WRITE_FAILED")
}
