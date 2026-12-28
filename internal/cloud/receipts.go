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
    "strings"
    "time"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/filelock"
    "github.com/elebirds/loaf/internal/privatefs"
    "github.com/elebirds/loaf/internal/state/db"
)

// Receipt keeps the intent and the last attempt's result, or the terminal
// read error if no attempt was made. It contains no response body or history.
type Receipt struct {
    ProviderDiagnostic
    FormatVersion      int             `json:"format_version"`
    ID                 string          `json:"request_id"`
    Shutdown           *ShutdownResult `json:"shutdown,omitempty"`
    Restart            *RestartResult  `json:"restart,omitempty"`
    Disk               *DiskQuote      `json:"disk,omitempty"`
    RunID              string          `json:"run_id,omitempty"`
    Operation          string          `json:"operation"`
    Account            string          `json:"account"`
    Settings           Account         `json:"account_settings"`
    Target             string          `json:"target,omitempty"`
    RemoteBase         string          `json:"remote_base,omitempty"`
    RemoteBaseExplicit bool            `json:"remote_base_explicit,omitempty"`
    Replace            bool            `json:"replace,omitempty"`
    Plan               Plan            `json:"plan"`
    AllowUnquoted      bool            `json:"allow_unquoted"`
    CreatedAt          time.Time       `json:"created_at"`
    Deadline           time.Time       `json:"deadline"`
    Attempts           int             `json:"attempts"`
    Status             string          `json:"status"`
    OperationID        string          `json:"operation_id,omitempty"`
    Instance           *Ref            `json:"instance,omitempty"`
    Offer              *Offer          `json:"offer,omitempty"`
}

type receiptStore interface {
    SaveCloudRequest(context.Context, string, string, []byte) error
    LoadCloudRequest(context.Context, string) ([]byte, error)
    ListCloudRequests(context.Context, int) ([][]byte, error)
    PruneCloudRequests(context.Context, int, int, func([]byte) bool) error
}

// Receipts validates cloud intents backed by the shared local SQLite database.
type Receipts struct {
    Dir   string
    Store receiptStore
}

const receiptListLimit = 10000

var (
    receiptID             = regexp.MustCompile(`^c_[0-9a-f]{24}$`)
    localName             = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
    lockScope             = regexp.MustCompile(`^[A-Za-z0-9_-]{1,240}$`)
    receiptPruneThreshold = 5000
    receiptPruneTarget    = 4000
    errReceiptLimit       = errors.New("receipt limit exceeded")
)

func (s Receipts) store() (receiptStore, func()) {
    if s.Store != nil {
        return s.Store, func() {}
    }
    pool := &db.Pool{Path: filepath.Join(s.Dir, "state.db")}
    return pool, func() { _ = pool.Close() }
}

func (r Receipt) validate() error {
    if r.FormatVersion != 1 || !receiptID.MatchString(r.ID) || !localName.MatchString(r.Account) || r.Settings.Validate() != nil || r.CreatedAt.IsZero() || (r.Plan.WaitTimeout != WaitForever && r.Deadline.Before(r.CreatedAt)) || (r.Plan.WaitTimeout == WaitForever && (r.Operation != "acquire" || !r.Deadline.IsZero())) || r.Attempts < 0 {
        return invalid()
    }
    if r.Operation != "acquire" && r.Operation != "start" && r.Operation != "stop" && r.Operation != "release" && r.Operation != "resize" && r.Operation != "schedule" && r.Operation != "restart" {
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
    if !ValidProductFor(r.Settings.Provider, product) || r.Instance != nil && (r.Instance.ID == "" || r.Instance.Account != r.Account || r.Instance.Product != product || r.Instance.Provider != r.Settings.Provider) {
        return invalid()
    }
    if len(r.OperationID) > 256 || strings.ContainsAny(r.OperationID, "\r\n\x00") {
        return invalid()
    }
    if r.Operation == "schedule" && (r.Shutdown == nil || (r.Shutdown.At == nil) != r.Shutdown.Cancel) || r.Operation == "restart" && r.Restart == nil {
        return invalid()
    }
    if (r.Operation == "resize") != (r.Disk != nil) {
        return invalid()
    }
    if r.Disk != nil {
        cap := r.Plan.Requirements.MaxStorageDailyPrice
        if r.Disk.Instance != *r.Instance || r.Disk.validate() != nil || r.Disk.TargetGB <= r.Disk.CurrentGB || cap == nil {
            return invalid()
        }
        if _, err := ParseMoney(cap.Amount, cap.Currency); err != nil || Less(*cap, r.Disk.DailyPrice) {
            return invalid()
        }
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

// A retry has no provider response yet, even if the last attempt was rejected.
func (s Receipts) beginAttempt(r *Receipt) error {
    next := *r
    if next.ID == "" {
        var err error
        next, err = s.New(next)
        if err != nil {
            return err
        }
    }
    next.Attempts++
    next.Status = "intent"
    next.ProviderDiagnostic = ProviderDiagnostic{}
    if err := s.Save(next); err != nil {
        return fault.Wrap("CLOUD_FAILED", "cloud_request_not_sent", fault.At(err, "local_state"))
    }
    *r = next
    return nil
}

// The provider's instance ID remains useful even if the local receipt still
// contains only the intent. Binding requires the saved ID.
func (s Receipts) saveCreated(r *Receipt, ref *Ref) error {
    r.Instance, r.Status = ref, "created"
    if err := s.Save(*r); err != nil {
        return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_created_not_saved", fault.At(err, "save_acquisition"))
    }
    return nil
}

// Save only the terminal read failure. A later poll must never overwrite
// the diagnostic of an actual allocation attempt.
func (s Receipts) acquisitionReadError(r *Receipt, err error) error {
    if r.Attempts != 0 {
        return err
    }
    r.ProviderDiagnostic = Diagnostic(err)
    if r.ProviderDiagnostic != (ProviderDiagnostic{}) {
        if saveErr := s.Save(*r); saveErr != nil {
            return fault.Wrap("CLOUD_FAILED", "cloud_diagnostic_save_failed", errors.Join(err, saveErr))
        }
    }
    return err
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
    store, closeStore := s.store()
    defer closeStore()
    ctx := context.Background()
    if err := store.SaveCloudRequest(ctx, r.ID, r.CreatedAt.UTC().Format("2006-01-02T15:04:05.000000000Z"), data); err != nil {
        return db.Failure(err)
    }
    if isSettledReceiptStatus(r.Status) {
        _ = pruneSettled(ctx, store)
    }
    return nil
}

// pruneSettled deletes only the oldest settled terminal receipts when the table
// exceeds receiptPruneThreshold. Pending, unready, and unreadable rows are never deleted.
func pruneSettled(ctx context.Context, store receiptStore) error {
    return store.PruneCloudRequests(ctx, receiptPruneThreshold, receiptPruneTarget, func(raw []byte) bool {
        r, err := decodeReceipt(raw)
        return err == nil && isSettledReceiptStatus(r.Status)
    })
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
    store, closeStore := s.store()
    defer closeStore()
    data, err := store.LoadCloudRequest(context.Background(), id)
    if err != nil {
        return Receipt{}, db.Failure(fault.Wrap("BAD_CONFIG", "cloud_receipt", err))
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
    store, closeStore := s.store()
    defer closeStore()
    data, err := store.ListCloudRequests(context.Background(), receiptListLimit+1)
    if err != nil {
        return nil, db.Failure(err)
    }
    if len(data) > receiptListLimit {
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

func (s Receipts) pending(account, instance, operation string) error {
    return s.checkPending(func(r Receipt) bool {
        // A pending timer must never prevent an explicit immediate power-off.
        if r.Operation == "schedule" && operation != "schedule" || r.Operation == "restart" && operation == "stop" {
            return false
        }
        relevant := r.Operation == "acquire" && instance == "" || instance != "" && r.Operation != "acquire" && r.Instance != nil && r.Instance.ID == instance
        return relevant && r.Account == account && (r.Status == "intent" || r.Status == "uncertain" || (operation == "resize" || operation == "schedule") && r.Operation == operation && r.Status == "accepted")
    })
}

func (s Receipts) checkPending(blocks func(Receipt) bool) error {
    rows, err := s.List()
    if errors.Is(err, errReceiptLimit) {
        store, closeStore := s.store()
        defer closeStore()
        if pruneErr := pruneSettled(context.Background(), store); pruneErr == nil {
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
