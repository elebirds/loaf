package cloud

import (
    "bytes"
    "context"
    "crypto/rand"
    "encoding/hex"
    "encoding/json"
    "errors"
    "io"
    "path/filepath"
    "regexp"
    "sort"
    "time"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/filelock"
    "github.com/elebirds/loaf/internal/privatefs"
    "github.com/elebirds/loaf/internal/state/db"
    "github.com/elebirds/loaf/internal/state/receipts"
)

// Receipt is a minimal write-ahead intent and current result. It contains no
// token/password, raw API responses, training state machine, or event history.
type Receipt struct {
    FormatVersion      int       `json:"format_version"`
    ID                 string    `json:"request_id"`
    Operation          string    `json:"operation"`
    Account            string    `json:"account"`
    Settings           Account   `json:"account_settings"`
    Target             string    `json:"target,omitempty"`
    RemoteBase         string    `json:"remote_base,omitempty"`
    RemoteBaseExplicit bool      `json:"remote_base_explicit,omitempty"`
    Replace            bool      `json:"replace,omitempty"`
    Plan               Plan      `json:"plan"`
    AllowUnquoted      bool      `json:"allow_unquoted"`
    CreatedAt          time.Time `json:"created_at"`
    Deadline           time.Time `json:"deadline"`
    Attempts           int       `json:"attempts"`
    Status             string    `json:"status"`
    Instance           *Ref      `json:"instance,omitempty"`
    Offer              *Offer    `json:"offer,omitempty"`
}

// Receipts validates cloud intents backed by the shared local SQLite database.
type Receipts struct{ Dir string }

var (
    receiptID             = regexp.MustCompile(`^c_[0-9a-f]{24}$`)
    localName             = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
    lockScope             = regexp.MustCompile(`^[A-Za-z0-9_-]{1,240}$`)
    receiptPruneThreshold = 5000
    receiptPruneTarget    = 4000
    errReceiptLimit       = errors.New("receipt limit exceeded")
)

func (s Receipts) store() receipts.Store {
    return receipts.Store{Path: filepath.Join(s.Dir, "state.db")}
}

func (r Receipt) validate() error {
    if r.FormatVersion != 1 || !receiptID.MatchString(r.ID) || !localName.MatchString(r.Account) || r.Settings.Validate() != nil || r.CreatedAt.IsZero() || (!r.Plan.Continuous && r.Deadline.Before(r.CreatedAt)) || (r.Plan.Continuous && (r.Operation != "acquire" || !r.Deadline.IsZero())) || r.Attempts < 0 {
        return invalid()
    }
    if r.Operation != "acquire" && r.Operation != "start" && r.Operation != "stop" && r.Operation != "release" {
        return invalid()
    }
    switch r.Status {
    case "intent", "uncertain", "created", "ready", "accepted", "completed", "rejected", "no_stock", "not_created", "not_applied", "released":
    default:
        return invalid()
    }
    product := r.Plan.Product
    if r.Operation != "acquire" {
        if r.Instance == nil {
            return invalid()
        }
        product = r.Instance.Product
    }
    if !ValidProduct(product) || r.Instance != nil && (r.Instance.ID == "" || r.Instance.Account != r.Account || r.Instance.Product != product || r.Instance.Provider != r.Settings.Provider) {
        return invalid()
    }
    if r.Plan.Clone != nil && (r.Operation != "acquire" || validateClone(r.Plan, r.Account) != nil || r.Instance != nil && *r.Instance == r.Plan.Clone.Instance) {
        return invalid()
    }
    return nil
}

// New allocates an ID before the first potentially billable API call.
func (s Receipts) New(r Receipt) (Receipt, error) {
    var id [12]byte
    if _, err := rand.Read(id[:]); err != nil {
        return r, err
    }
    r.ID, r.FormatVersion = "c_"+hex.EncodeToString(id[:]), 1
    return r, nil
}

func isSettledReceiptStatus(status string) bool {
    switch status {
    case "ready", "completed", "rejected", "no_stock", "not_created", "not_applied", "released":
        return true
    }
    return false
}

// Save durably records an intent or outcome before releasing its operation lock.
func (s Receipts) Save(r Receipt) error {
    if err := r.validate(); err != nil {
        return err
    }
    data, err := json.Marshal(r)
    if err != nil {
        return err
    }
    if err := s.store().Save(context.Background(), r.ID, r.CreatedAt.UTC().Format("2006-01-02T15:04:05.000000000Z"), data); err != nil {
        return err
    }
    if isSettledReceiptStatus(r.Status) {
        _ = s.pruneSettled(context.Background())
    }
    return nil
}

// pruneSettled deletes only the oldest settled terminal receipts when the table
// exceeds receiptPruneThreshold. Pending, unready, and unreadable rows are never deleted.
func (s Receipts) pruneSettled(ctx context.Context) error {
    database, err := db.Open(ctx, s.store().Path, true)
    if err != nil {
        return err
    }
    defer database.Close()
    tx, err := database.BeginTx(ctx, nil)
    if err != nil {
        return err
    }
    defer tx.Rollback()
    var total int
    if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM cloud_requests").Scan(&total); err != nil {
        return err
    }
    if total <= receiptPruneThreshold {
        return nil
    }
    excess := total - receiptPruneTarget
    rows, err := tx.QueryContext(ctx, "SELECT id, data FROM cloud_requests ORDER BY created_at ASC, id ASC")
    if err != nil {
        return err
    }
    toDelete := make([]string, 0, min(excess, 1024))
    for rows.Next() && len(toDelete) < excess {
        var id string
        var raw []byte
        if err := rows.Scan(&id, &raw); err != nil {
            rows.Close()
            return err
        }
        r, err := decodeReceipt(raw)
        if err != nil {
            continue
        }
        if isSettledReceiptStatus(r.Status) {
            toDelete = append(toDelete, id)
        }
    }
    if err := rows.Err(); err != nil {
        rows.Close()
        return err
    }
    rows.Close()
    for _, id := range toDelete {
        if _, err := tx.ExecContext(ctx, "DELETE FROM cloud_requests WHERE id=?", id); err != nil {
            return err
        }
    }
    return tx.Commit()
}

func decodeReceipt(data []byte) (Receipt, error) {
    var r Receipt
    decoder := json.NewDecoder(bytes.NewReader(data))
    decoder.DisallowUnknownFields()
    if decoder.Decode(&r) != nil || decoder.Decode(new(any)) != io.EOF || r.validate() != nil {
        return r, fault.New("BAD_CONFIG", "cloud_receipt", nil)
    }
    return r, nil
}

// Load rejects unknown receipt formats without modifying state.
func (s Receipts) Load(id string) (Receipt, error) {
    if !receiptID.MatchString(id) {
        return Receipt{}, invalid()
    }
    data, err := s.store().Load(context.Background(), id)
    if err != nil {
        return Receipt{}, fault.Wrap("BAD_CONFIG", "cloud_receipt", err)
    }
    r, err := decodeReceipt(data)
    if err == nil && r.ID != id {
        err = fault.New("BAD_CONFIG", "cloud_receipt", nil)
    }
    return r, err
}

// List retains malformed-row failures: an unreadable intent cannot authorize
// another paid operation that might duplicate it.
func (s Receipts) List() ([]Receipt, error) {
    data, err := s.store().List(context.Background())
    if err != nil {
        return nil, err
    }
    if len(data) > 10000 {
        return nil, fault.Wrap("BAD_CONFIG", "cloud_receipt", errReceiptLimit)
    }
    rows := make([]Receipt, 0, len(data))
    for _, raw := range data {
        r, err := decodeReceipt(raw)
        if err != nil {
            return rows, err
        }
        rows = append(rows, r)
    }
    sort.Slice(rows, func(i, j int) bool {
        if rows[i].CreatedAt.Equal(rows[j].CreatedAt) {
            return rows[i].ID < rows[j].ID
        }
        return rows[i].CreatedAt.After(rows[j].CreatedAt)
    })
    return rows, nil
}

// Lock refuses concurrent mutating operations rather than queueing a stale
// approval. Locks live only for this foreground invocation.
func (s Receipts) Lock(ctx context.Context, scope string, fn func() error) error {
    if !lockScope.MatchString(scope) {
        return invalid()
    }
    if err := ctx.Err(); err != nil {
        return err
    }
    if err := privatefs.MkdirAll(s.Dir); err != nil {
        return err
    }
    file, err := filelock.Acquire(ctx, filepath.Join(s.Dir, scope+".lock"), 0)
    if err != nil {
        if errors.Is(err, filelock.ErrBusy) {
            return fault.New("CLOUD_BUSY", "cloud_busy", nil)
        }
        return err
    }
    defer file.Close()
    return fn()
}

// Aliases are global to the user config. An unresolved purchase for the alias
// blocks a duplicate even if the next command selects a different account.
func (s Receipts) pendingTarget(target string) error {
    return s.checkPending(func(r Receipt) bool {
        return r.Operation == "acquire" && r.Target == target && (r.Status == "intent" || r.Status == "uncertain" || r.Status == "created")
    })
}

func (s Receipts) pending(account, instance string) error {
    return s.checkPending(func(r Receipt) bool {
        relevant := r.Operation == "acquire" && instance == "" || instance != "" && r.Operation != "acquire" && r.Instance != nil && r.Instance.ID == instance
        return relevant && r.Account == account && (r.Status == "intent" || r.Status == "uncertain")
    })
}

func (s Receipts) checkPending(blocks func(Receipt) bool) error {
    rows, err := s.List()
    if errors.Is(err, errReceiptLimit) {
        if pruneErr := s.pruneSettled(context.Background()); pruneErr == nil {
            rows, err = s.List()
        }
    }
    if err != nil {
        return err
    }
    for _, r := range rows {
        if blocks(r) {
            f := fault.New("CLOUD_UNCONFIRMED", "cloud_pending", map[string]any{"ID": r.ID, "BlockingRequestID": r.ID})
            f.Hint = "cloud_reconcile_hint"
            return f
        }
    }
    return nil
}

func (r Receipt) unboundAcquisitionOf(ref Ref) bool {
    return r.Operation == "acquire" && r.Status == "created" && r.Instance != nil && *r.Instance == ref
}

// markReleased shares the receipt lock with MarkReady and only settles an
// acquisition that still blocks its target.
func (s Receipts) markReleased(ctx context.Context, r Receipt, ref Ref) (Receipt, error) {
    err := s.Lock(ctx, "receipt-"+r.ID, func() error {
        current, err := s.Load(r.ID)
        if err != nil {
            return err
        }
        r = current
        if !r.unboundAcquisitionOf(ref) {
            return nil
        }
        r.Status = "released"
        return s.Save(r)
    })
    return r, err
}

func (s Receipts) settleReleasedAcquisitions(ctx context.Context, ref Ref) error {
    rows, err := s.List()
    if err != nil {
        return err
    }
    for _, r := range rows {
        if r.unboundAcquisitionOf(ref) {
            if _, err := s.markReleased(ctx, r, ref); err != nil {
                return err
            }
        }
    }
    return nil
}
