package cloud

import (
    "context"
    "errors"
    "math/rand/v2"
    "time"

    "github.com/elebirds/loaf/internal/fault"
)

// Event is human progress or a machine-readable monitoring change.
type Event struct {
    IdleGPUs      *int             `json:"idle_gpus,omitempty"`
    RequiredGPUs  int              `json:"required_gpus,omitempty"`
    ProbeAttempts int              `json:"probe_attempts,omitempty"`
    FailureKind   string           `json:"failure_kind,omitempty"`
    FailureReason string           `json:"failure_reason,omitempty"`
    Plan          *Plan            `json:"plan,omitempty"`
    Account       string           `json:"account,omitempty"`
    Target        string           `json:"target,omitempty"`
    PollCount     int              `json:"poll_count,omitempty"`
    Attempts      int              `json:"allocation_attempts,omitempty"`
    ElapsedMS     int64            `json:"elapsed_ms,omitempty"`
    Code          string           `json:"code,omitempty"`
    Type          string           `json:"type"`
    At            time.Time        `json:"at"`
    Observation   *SearchResult    `json:"observation,omitempty"`
    RequestID     string           `json:"request_id,omitempty"`
    Instance      *Ref             `json:"instance,omitempty"`
    GPUModel      string           `json:"gpu_model,omitempty"`
    KeepAlive     *KeepAliveResult `json:"keepalive,omitempty"`
    NextCheckAt   *time.Time       `json:"next_check_at,omitempty"`
}

// Service owns bounded policy and write-ahead intent, not HTTP or SSH execution.
type Service struct {
    Open     OpenProvider
    Receipts Receipts
    // Wait is injectable for deterministic backoff/cancellation tests.
    Wait func(context.Context, time.Duration) error
}

func (s *Service) pause(ctx context.Context, d time.Duration) error {
    if s.Wait != nil {
        return s.Wait(ctx, d)
    }
    timer := time.NewTimer(d)
    defer timer.Stop()
    select {
    case <-ctx.Done():
        return ctx.Err()
    case <-timer.C:
        return nil
    }
}

func emitEvent(emit func(Event) error, e Event) error {
    if emit == nil {
        return nil
    }
    e.At = time.Now().UTC()
    return emit(e)
}

// Search reads once by default. A bounded watch emits changes and at most
// one heartbeat per minute when inventory is unchanged.
func (s *Service) Search(ctx context.Context, p Provider, plan Plan, limit int, showRejected bool, emit func(Event) error) (SearchResult, error) {
    wait, err := time.ParseDuration(plan.WaitTimeout)
    if err != nil || wait < 0 || wait > 24*time.Hour {
        return SearchResult{}, invalid()
    }
    inventory, ok := p.(Inventory)
    if !ok {
        return SearchResult{Plan: plan}, &APIError{Code: "UNSUPPORTED_CAPABILITY"}
    }
    scan := inventoryScan{provider: inventory, waiting: wait != 0}
    observe := func(page InventoryPage) SearchResult {
        result := Select(page, plan)
        if !showRejected {
            result.Rejected = nil
        }
        return result
    }
    if wait == 0 {
        plan.QuoteLimit = min(limit, 25)
        page, err := scan.read(ctx, plan, limit)
        return observe(page), err
    }
    watch, cancel := context.WithTimeout(ctx, wait)
    defer cancel()
    interval, _ := time.ParseDuration(plan.PollInterval)
    var last SearchResult
    signature := ""
    heartbeat := time.Time{}
    failures := 0
    succeeded := false
    for {
        if err := watch.Err(); err != nil {
            if ctx.Err() != nil {
                return last, ctx.Err()
            }
            return last, nil
        }
        page, err := scan.read(watch, plan, limit)
        delay := backoff(interval, 0, nil)
        if err == nil {
            scan.advance(page)
            succeeded = true
            observed := observe(page)
            last = observed
            failures = 0
            key := observationKey(observed)
            kind := "change"
            changed := key != signature
            if !changed {
                kind = "heartbeat"
            }
            if changed || time.Since(heartbeat) >= time.Minute {
                next := time.Now().Add(delay).UTC()
                e := Event{Type: kind, NextCheckAt: &next}
                if changed {
                    e.Observation = &observed
                }
                if err := emitEvent(emit, e); err != nil {
                    return last, err
                }
                heartbeat = time.Now()
                signature = key
            }
        } else {
            var api *APIError
            if !errors.As(err, &api) || !api.Transient {
                return last, err
            }
            failures++
            if failures >= 5 {
                return last, err
            }
            delay = backoff(interval, failures, err)
        }
        if pauseErr := s.pause(watch, delay); pauseErr != nil {
            if ctx.Err() != nil {
                return last, ctx.Err()
            }
            if !succeeded {
                return last, fault.Wrap("CLOUD_FAILED", "cloud_no_observation", err)
            }
            return last, nil // The read-only observation window ended normally.
        }
    }
}

// AcquireInput is one explicitly authorized request for at most one resource.
type AcquireInput struct {
    Account            string
    Settings           Account
    Target, RemoteBase string
    RemoteBaseExplicit bool
    Replace            bool
    Plan               Plan
    Limit              int
    AllowUnquoted      bool
    CheckTarget        func() error
}

// Acquire preserves the request ID on all outcomes. A lost create response is
// never retried; later invocations require explicit receipt reconciliation.
func (s *Service) Acquire(ctx context.Context, in AcquireInput, emit func(Event) error) (Receipt, error) {
    wait, err := ParseStockWait(in.Plan.WaitTimeout)
    if err != nil {
        return Receipt{}, err
    }
    if wait == UntilCanceled || in.Plan.OfferID != "" || in.Plan.DataDiskGB != 0 || in.Plan.Shutdown != nil {
        if err := ValidateAcquisition(in.Plan, in.Settings.Credential.Mode); err != nil {
            return Receipt{}, err
        }
    }
    if !ValidProductFor(in.Settings.Provider, in.Plan.Product) {
        return Receipt{}, invalid()
    }
    if err := validatePoolTiers(in.Plan.Requirements.Pool); err != nil {
        return Receipt{}, err
    }
    if in.Plan.Clone != nil {
        if err := validateClone(in.Plan, in.Account); err != nil {
            return Receipt{}, err
        }
        if in.Settings.Credential.Mode != "session" {
            return Receipt{}, Failure(&APIError{Code: "UNSUPPORTED_CAPABILITY"})
        }
    }
    var result Receipt
    // The alias lives in the user config, not in an account namespace.
    err = s.Receipts.Lock(ctx, "target-"+in.Target, func() error {
        if in.CheckTarget != nil {
            if err := in.CheckTarget(); err != nil {
                return err
            }
        }
        if err := s.Receipts.pendingTarget(in.Target); err != nil {
            return err
        }
        p, err := s.Open(ctx, in.Account, in.Settings, in.Plan.Product)
        if err != nil {
            return err
        }
        if _, ok := p.(ShutdownScheduler); in.Plan.Shutdown != nil && !ok {
            return &APIError{Code: "UNSUPPORTED_CAPABILITY"}
        }
        inventory, hasInventory := p.(Inventory)
        direct, isDirect := p.(DirectCreator)
        clone, canClone := p.(Cloner)
        if in.Plan.Clone != nil && (!canClone || !hasInventory) {
            return fault.New("UNSUPPORTED_CAPABILITY", "cloud_clone_unsupported", nil)
        }
        r := in.Plan.Requirements
        if !hasInventory && !isDirect {
            if len(r.Pool) > 0 {
                return &APIError{Code: "UNSUPPORTED_CAPABILITY"}
            }
            if r.MaxComputeHourlyPrice != nil || r.MaxStorageDailyPrice != nil {
                return fault.New("PRICE_UNVERIFIABLE", "cloud_price_unverifiable", nil)
            }
            if !in.AllowUnquoted {
                return fault.New("BAD_CONFIG", "cloud_unquoted_required", nil)
            }
            // A concrete Pro spec is not evidence for unrelated hardware
            // floors. Reject conditions this API cannot actually verify.
            if r.GPUVendor != "" || len(r.GPUModels) > 0 || r.MinGPUMemoryGiB > 0 || r.MinCPUs > 0 || r.MinMemoryGiB > 0 || r.MinDiskGiB > 0 {
                return &APIError{Code: "UNSUPPORTED_CAPABILITY"}
            }
        }
        if isDirect {
            if err := ValidateAcquisition(in.Plan, in.Settings.Credential.Mode); err != nil {
                return err
            }
        } else if in.Plan.Clone == nil {
            if err := validateCreate(in.Plan, in.Settings.Credential.Mode); err != nil {
                return err
            }
        }
        interval, _ := time.ParseDuration(in.Plan.PollInterval)
        maxBackoff := 5 * time.Minute
        if policy, ok := p.(PollingPolicy); ok {
            if interval == 0 {
                interval = policy.DefaultPollInterval()
            }
            if interval < policy.MinPollInterval() {
                return fault.Invalid("--poll-interval", "invalid_value", "cloud_colab_poll_interval")
            }
            if capBackoff := policy.MaxPollBackoff(); capBackoff > 0 {
                maxBackoff = capBackoff
            }
        }
        now := time.Now().UTC()
        deadline := now.Add(wait)
        if wait == UntilCanceled {
            deadline = time.Time{}
        }
        result, err = s.Receipts.New(Receipt{Operation: "acquire", Account: in.Account, Settings: in.Settings, Target: in.Target, RemoteBase: in.RemoteBase, RemoteBaseExplicit: in.RemoteBaseExplicit, Replace: in.Replace, Plan: in.Plan, AllowUnquoted: in.AllowUnquoted, CreatedAt: now, Deadline: deadline, Status: "not_created"})
        if err != nil {
            return err
        }
        if err := s.Receipts.Save(result); err != nil {
            return err
        }
        if !hasInventory {
            if err := emitEvent(emit, Event{Type: "allocation_attempt", RequestID: result.ID}); err != nil {
                return err
            }
        }
        // Even a zero monitoring window permits one bounded API attempt.
        window := ctx
        cancel := func() {}
        if wait > 0 {
            window, cancel = context.WithDeadline(ctx, result.Deadline)
        }
        defer cancel()
        failures := 0
        fastRejects := 0
        progressKey := ""
        lastProgress := time.Time{}
        polls := 0
        scan := inventoryScan{provider: inventory, offset: in.Plan.InventoryOffset, waiting: wait != 0}
        directCandidates := directCandidatePlans(in.Plan)
        for {
            if err := in.Plan.Shutdown.Validate(in.Plan.Product, false); err != nil {
                return err
            }
            if err := window.Err(); err != nil {
                return fault.Wrap("NO_MATCH", "cloud_no_match", err)
            }
            var selected *Offer
            var readErr error
            if hasInventory {
                polls++
                page, err := scan.read(window, in.Plan, in.Limit)
                readErr = err
                if err == nil {
                    found := Select(page, in.Plan)
                    if in.Plan.OfferID != "" {
                        kept := found.Matches[:0]
                        for _, offer := range found.Matches {
                            if offer.ID == in.Plan.OfferID {
                                kept = append(kept, offer)
                            }
                        }
                        found.Matches = kept
                    }
                    if len(found.Matches) > 0 {
                        // Proceed straight to write-ahead intent and single pre-create
                        // quote; the provider's create endpoint arbitrates stock races.
                        offer := found.Matches[0]
                        selected = &offer
                    }
                    key := observationKey(found)
                    if key != progressKey || time.Since(lastProgress) >= time.Minute {
                        if err := emitEvent(emit, Event{Type: "waiting", Observation: &found, RequestID: result.ID, PollCount: polls, Attempts: result.Attempts, ElapsedMS: time.Since(now).Milliseconds()}); err != nil {
                            return err
                        }
                        progressKey, lastProgress = key, time.Now()
                    }
                    if in.Plan.OfferID == "" {
                        scan.advance(page)
                    }
                }
            }
            if readErr != nil {
                var api *APIError
                failures++
                if wait == 0 || !errors.As(readErr, &api) || !api.Transient || (failures >= 5 && wait != UntilCanceled) {
                    return s.Receipts.acquisitionReadError(&result, readErr)
                }
            } else {
                failures = 0
            }
            if readErr == nil && (!hasInventory || selected != nil) {
                if selected != nil && selected.ComputeHourlyPrice == nil && !in.AllowUnquoted {
                    return fault.New("PRICE_UNVERIFIABLE", "cloud_price_unverifiable", nil)
                }
                // Another alias can poll while this request waits for stock.
                // Serialize only the paid attempt and its durable outcome.
                if err := s.Receipts.Lock(window, "allocate-"+in.Account, func() error {
                    if err := s.Receipts.pending(in.Account, "", "acquire"); err != nil {
                        return err
                    }
                    if in.CheckTarget != nil {
                        if err := in.CheckTarget(); err != nil {
                            return err
                        }
                    }
                    if err := window.Err(); err != nil {
                        return err
                    }
                    if err := in.Plan.Shutdown.Validate(in.Plan.Product, false); err != nil {
                        return err
                    }
                    if isDirect {
                        if in.Plan.Colab.MinCCUBalance != nil {
                            inspector, ok := p.(AccountInspector)
                            if !ok {
                                return &APIError{Code: "UNSUPPORTED_CAPABILITY", BeforeMutation: true}
                            }
                            info, infoErr := inspector.AccountInfo(window)
                            if infoErr != nil {
                                return infoErr
                            }
                            if info.ComputeUnitsBalance == nil {
                                return &APIError{Code: "PRICE_UNVERIFIABLE", BeforeMutation: true}
                            }
                            if *info.ComputeUnitsBalance < *in.Plan.Colab.MinCCUBalance {
                                return &APIError{Code: "QUOTA_EXCEEDED", BeforeMutation: true}
                            }
                        }
                        var lastNoStock error
                        for idx, cand := range directCandidates {
                            if err := window.Err(); err != nil {
                                return err
                            }
                            if idx > 0 {
                                // Polite spacing between fallback tiers to avoid bursty assign traffic.
                                if err := s.pause(window, 3*time.Second); err != nil {
                                    return err
                                }
                            }
                            model := candidateModel(cand)
                            result.OperationID = ""
                            result.Offer = selected
                            if err := s.Receipts.beginAttempt(&result); err != nil {
                                return err
                            }
                            if err := emitEvent(emit, Event{Type: "creating", RequestID: result.ID, GPUModel: model, PollCount: polls, Attempts: result.Attempts, ElapsedMS: time.Since(now).Milliseconds()}); err != nil {
                                result.Status = "not_created"
                                if saveErr := s.Receipts.Save(result); saveErr != nil {
                                    return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", errors.Join(err, saveErr))
                                }
                                return err
                            }
                            attemptStart := time.Now()
                            saveOp := func(opID string) error {
                                if opID == "" {
                                    return nil
                                }
                                result.OperationID = opID
                                return s.Receipts.Save(result)
                            }
                            ref, err := direct.CreateDirect(window, cand, result.ID, saveOp)
                            result.ProviderDiagnostic = Diagnostic(err)
                            if err == nil {
                                result.Instance = &ref
                                result.Status = "created"
                                if saveErr := s.Receipts.Save(result); saveErr != nil {
                                    return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", saveErr)
                                }
                                return nil
                            }
                            var api *APIError
                            if errors.As(err, &api) && !api.Unconfirmed {
                                result.Status = "rejected"
                                if api.NoStock {
                                    result.Status = "no_stock"
                                }
                                if saveErr := s.Receipts.Save(result); saveErr != nil {
                                    return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", errors.Join(err, saveErr))
                                }
                                if !api.NoStock {
                                    return err
                                }
                                lastNoStock = err
                                if time.Since(attemptStart) < 2*time.Second {
                                    fastRejects++
                                    if fastRejects >= 3 {
                                        // Guard against rapid-503 ban loops by forcing a cooldown.
                                        cooled := *api
                                        cooled.Code = "FAST_REJECT_COOLDOWN"
                                        cooled.RetryAfter = max(cooled.RetryAfter, 5*time.Minute)
                                        readErr = &cooled
                                        failures++
                                        return nil
                                    }
                                } else {
                                    fastRejects = 0
                                }
                                continue
                            }
                            result.Status = "uncertain"
                            if saveErr := s.Receipts.Save(result); saveErr != nil {
                                return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", errors.Join(err, saveErr))
                            }
                            return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", err)
                        }
                        if lastNoStock != nil {
                            failures++
                            readErr = lastNoStock
                        }
                        return nil
                    }
                    result.Offer = selected
                    if err := s.Receipts.beginAttempt(&result); err != nil {
                        return err
                    }
                    if err := emitEvent(emit, Event{Type: "creating", RequestID: result.ID, PollCount: polls, Attempts: result.Attempts, ElapsedMS: time.Since(now).Milliseconds()}); err != nil {
                        result.Status = "not_created"
                        if saveErr := s.Receipts.Save(result); saveErr != nil {
                            return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", errors.Join(err, saveErr))
                        }
                        return err
                    }
                    var ref Ref
                    var err error
                    if in.Plan.Clone != nil {
                        ref, err = clone.Clone(window, in.Plan, selected)
                    } else {
                        ref, err = p.Create(window, in.Plan, selected)
                    }
                    result.ProviderDiagnostic = Diagnostic(err)
                    if err == nil {
                        result.Instance = &ref
                        result.Status = "created"
                        if saveErr := s.Receipts.Save(result); saveErr != nil {
                            return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", saveErr)
                        }
                        return nil
                    }
                    var api *APIError
                    if errors.As(err, &api) && !api.Unconfirmed {
                        hasWindow := wait != 0 && window.Err() == nil
                        retryRead := hasWindow && api.BeforeMutation && (api.Transient || (in.Plan.OfferID == "" && api.Code == "OFFER_CHANGED"))
                        result.Status = "rejected"
                        if retryRead {
                            result.Status = "not_created"
                            if api.Transient {
                                failures++
                            }
                        }
                        if api.NoStock {
                            result.Status = "no_stock"
                        }
                        if saveErr := s.Receipts.Save(result); saveErr != nil {
                            return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", errors.Join(err, saveErr))
                        }
                        if !api.NoStock && !retryRead {
                            return err
                        }
                        readErr = err // Honor Retry-After on confirmed no-stock or pre-mutation reads.
                    } else {
                        result.Status = "uncertain"
                        if saveErr := s.Receipts.Save(result); saveErr != nil {
                            return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", errors.Join(err, saveErr))
                        }
                        return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", err)
                    }
                    return nil
                }); err != nil {
                    return err
                }
                if result.Status == "created" {
                    return emitEvent(emit, Event{Type: "created", RequestID: result.ID, Instance: result.Instance, PollCount: polls, Attempts: result.Attempts, ElapsedMS: time.Since(now).Milliseconds()})
                }
            }
            if wait == 0 {
                if isDirect && readErr != nil {
                    return readErr
                }
                return fault.Wrap("NO_MATCH", "cloud_no_match", readErr)
            }
            delay := pollDelayCapped(interval, failures, readErr, wait == UntilCanceled, maxBackoff)
            next := time.Now().Add(delay).UTC()
            code := ""
            if readErr != nil {
                code = "CLOUD_READ_RETRY"
                var api *APIError
                if errors.As(readErr, &api) {
                    if api.Code == "FAST_REJECT_COOLDOWN" {
                        code = "FAST_REJECT_COOLDOWN"
                    } else if api.NoStock {
                        code = "NO_STOCK"
                    }
                }
            }
            if err := emitEvent(emit, Event{Type: "poll", RequestID: result.ID, PollCount: polls, Attempts: result.Attempts, ElapsedMS: time.Since(now).Milliseconds(), NextCheckAt: &next, Code: code}); err != nil {
                return err
            }
            if err := s.pause(window, delay); err != nil {
                if api, ok := errors.AsType[*APIError](readErr); ok && api.Transient && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
                    return s.Receipts.acquisitionReadError(&result, readErr)
                }
                return fault.Wrap("NO_MATCH", "cloud_no_match", err)
            }
        }
    })
    return result, Failure(err)
}

// MarkReady records completed binding without changing any creation intent.
func (s *Service) MarkReady(ctx context.Context, id string, ref Ref) error {
    return s.Receipts.Lock(ctx, "receipt-"+id, func() error {
        r, err := s.Receipts.Load(id)
        if err != nil {
            return err
        }
        if r.Instance == nil || *r.Instance != ref || r.Operation != "acquire" || r.Status != "created" && r.Status != "ready" {
            return invalid()
        }
        r.Status = "ready"
        return s.Receipts.Save(r)
    })
}

func validateCreate(p Plan, mode string) error {
    for _, id := range []string{p.AutoDL.Image, p.AutoDL.PrivateImageUUID, p.AutoDL.GPUSpecUUID} {
        if id != "" && !platformID.MatchString(id) {
            return invalid()
        }
    }
    if p.Product == "pro" && mode == "developer" && (p.AutoDL.GPUSpecID != 0 || p.AutoDL.Image == "" || p.AutoDL.GPUSpecUUID == "" || p.AutoDL.CUDAFrom <= 0 || p.Requirements.GPUCount > 4 || p.AutoDL.ExpandDataDiskGB != 0 || p.AutoDL.PrivateImageUUID != "") {
        return invalid()
    }
    if p.Product == "pro" && mode == "session" && ((p.AutoDL.Image == "") == (p.AutoDL.PrivateImageUUID == "") || p.AutoDL.GPUSpecUUID != "" || p.AutoDL.CUDAFrom <= 0 || p.Requirements.GPUCount > 8 || p.AutoDL.ExpandDataDiskGB != 0) {
        return invalid()
    }
    if p.Product == "standard" && (p.AutoDL.GPUSpecID != 0 || (p.AutoDL.Image == "") == (p.AutoDL.PrivateImageUUID == "") || p.AutoDL.ExpandSystemDiskGB != 0 || p.AutoDL.GPUSpecUUID != "" || p.AutoDL.CUDAFrom != 0) {
        return invalid()
    }
    return nil
}

// Release permanently deletes an instance after recording a write-ahead intent.
// An ambiguous response is never replayed; reconcile verifies whether the instance is gone.
func (s *Service) Release(ctx context.Context, b Binding) (Receipt, error) {
    var result Receipt
    err := s.Receipts.Lock(ctx, "power-"+b.Ref.Account+"-"+b.Ref.ID, func() error {
        if err := s.Receipts.pending(b.Ref.Account, b.Ref.ID, "release"); err != nil {
            return err
        }
        p, err := s.Open(ctx, b.Ref.Account, b.Settings, b.Ref.Product)
        if err != nil {
            return err
        }
        releaser, ok := p.(Releaser)
        if !ok {
            return &APIError{Code: "UNSUPPORTED_CAPABILITY"}
        }
        now := time.Now().UTC()
        result, err = s.Receipts.New(Receipt{
            Operation: "release",
            Account:   b.Ref.Account,
            Settings:  b.Settings,
            CreatedAt: now,
            Deadline:  now,
            Instance:  &b.Ref,
        })
        if err != nil {
            return err
        }
        if err := s.Receipts.beginAttempt(&result); err != nil {
            return err
        }
        err = releaser.Release(ctx, b.Ref)
        if err != nil {
            result.ProviderDiagnostic = Diagnostic(err)
            result.Status = "uncertain"
            var api *APIError
            if errors.As(err, &api) && !api.Unconfirmed {
                result.Status = "rejected"
            }
            saveErr := s.Receipts.Save(result)
            if result.Status == "uncertain" {
                if saveErr != nil {
                    return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", errors.Join(err, saveErr))
                }
                return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", err)
            }
            if saveErr != nil {
                return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", errors.Join(err, saveErr))
            }
            return err
        }
        result.Status = "completed"
        if err := s.Receipts.Save(result); err != nil {
            return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", err)
        }
        return s.Receipts.settleReleasedAcquisitions(context.WithoutCancel(ctx), b.Ref)
    })
    return result, Failure(err)
}

// Reconcile never creates/starts/stops/releases resources. A human may bind an uncertain
// allocation to its known ID, or explicitly attest that no instance was made.
// An already identified acquisition stays pending until bound or observed gone.
func (s *Service) Reconcile(ctx context.Context, id, instance string, noInstance bool) (Receipt, error) {
    r, err := s.Receipts.Load(id)
    if err != nil {
        return r, err
    }
    scope := "allocate-" + r.Account
    if r.Operation != "acquire" && r.Instance != nil {
        scope = "power-" + r.Account + "-" + r.Instance.ID
    }
    err = s.Receipts.Lock(ctx, scope, func() error {
        var err error
        r, err = s.Receipts.Load(id)
        if err != nil {
            return err
        }
        created := r.Operation == "acquire" && r.Status == "created"
        if !created && r.Status != "intent" && r.Status != "uncertain" && r.Status != "accepted" {
            return invalid()
        }
        if created && (r.Instance == nil || noInstance || instance != "" && instance != r.Instance.ID) {
            return invalid()
        }
        if noInstance && r.Operation == "acquire" {
            if r.Instance != nil || instance != "" {
                return invalid()
            }
            r.Status = "not_created"
        } else {
            if r.Operation != "acquire" && instance != "" && (r.Instance == nil || instance != r.Instance.ID) {
                return invalid()
            }
            ref := r.Instance
            if r.Operation == "acquire" && !created && instance != "" {
                ref = &Ref{Provider: r.Settings.Provider, Product: r.Plan.Product, Account: r.Account, ID: instance}
            }
            if ref == nil && r.Operation == "acquire" && !created && r.OperationID != "" {
                p, err := s.Open(ctx, r.Account, r.Settings, r.Plan.Product)
                if err != nil {
                    return err
                }
                reconciler, ok := p.(OperationReconciler)
                if !ok {
                    return invalid()
                }
                status, err := reconciler.CheckOperation(ctx, r.OperationID)
                if err != nil {
                    return err
                }
                if !status.Done {
                    return fault.New("CLOUD_UNCONFIRMED", "cloud_unconfirmed", nil)
                }
                if status.Err != nil {
                    var api *APIError
                    if errors.As(status.Err, &api) && !api.Unconfirmed {
                        r.ProviderDiagnostic = Diagnostic(status.Err)
                        r.Status = "rejected"
                        if api.NoStock {
                            r.Status = "no_stock"
                        }
                        return s.Receipts.Save(r)
                    }
                    return fault.Wrap("CLOUD_UNCONFIRMED", "cloud_unconfirmed", status.Err)
                }
                if status.Instance == nil {
                    return fault.New("CLOUD_UNCONFIRMED", "cloud_unconfirmed", nil)
                }
                r.Instance = status.Instance
                r.Status = "created"
                return s.Receipts.Save(r)
            }
            if ref == nil {
                return invalid()
            }
            p, err := s.Open(ctx, r.Account, r.Settings, ref.Product)
            if err != nil {
                return err
            }
            observed, err := p.Get(ctx, *ref)
            var api *APIError
            gone := err == nil && observed.Status == "released" || errors.As(err, &api) && api.Code == "INSTANCE_NOT_FOUND"
            if created {
                if gone {
                    r, err = s.Receipts.markReleased(context.WithoutCancel(ctx), r, *ref)
                }
                return err
            }
            if r.Operation == "release" && gone {
                r.Status = "completed"
                if err := s.Receipts.Save(r); err != nil {
                    return err
                }
                return s.Receipts.settleReleasedAcquisitions(context.WithoutCancel(ctx), *ref)
            }
            if err != nil {
                return err
            }
            if source := r.Plan.Clone; source != nil && (*ref == source.Instance || observed.Region != source.Region) {
                return fault.New("BAD_CONFIG", "cloud_clone_region", nil)
            }
            r.Instance = ref
            if r.Operation == "acquire" {
                r.Status = "created"
            } else if r.Operation == "schedule" {
                if observed.Ref != *ref || !observed.ShutdownKnown {
                    return fault.New("CLOUD_UNCONFIRMED", "cloud_unconfirmed", nil)
                }
                switch {
                case !noInstance && sameTime(observed.ShutdownAt, r.Shutdown.At):
                    r.Status = "completed"
                case noInstance && sameTime(observed.ShutdownAt, r.Shutdown.Previous):
                    r.Status = "not_applied"
                default:
                    return fault.New("CLOUD_UNCONFIRMED", "cloud_unconfirmed", nil)
                }
            } else if r.Operation == "restart" {
                if observed.Ref != *ref {
                    return fault.New("CLOUD_UNCONFIRMED", "cloud_unconfirmed", nil)
                }
                if !r.Restart.Transition && (observed.Status == "restarting" || observed.Status == "starting") {
                    r.Restart.Transition = true
                    if err := s.Receipts.Save(r); err != nil {
                        return err
                    }
                }
                if observed.Status != "running" {
                    return fault.New("CLOUD_UNCONFIRMED", "cloud_unconfirmed", nil)
                }
                if r.Restart.completed(observed) && !noInstance {
                    r.Status = "completed"
                } else if noInstance && !r.Restart.completed(observed) && r.Status != "accepted" {
                    r.Status = "not_applied"
                } else {
                    return fault.New("CLOUD_UNCONFIRMED", "cloud_unconfirmed", nil)
                }
            } else if r.Operation == "resize" {
                switch {
                case !noInstance && r.diskAt(observed, r.Disk.TargetGB):
                    r.Status = "completed"
                case noInstance && r.Status != "accepted" && r.diskAt(observed, r.Disk.CurrentGB):
                    r.Status = "not_applied"
                default:
                    return fault.New("CLOUD_UNCONFIRMED", "cloud_unconfirmed", nil)
                }
            } else if r.Operation == "release" {
                if noInstance && (observed.Status == "running" || observed.Status == "stopped") {
                    r.Status = "not_applied"
                } else {
                    return fault.New("CLOUD_UNCONFIRMED", "cloud_unconfirmed", nil)
                }
            } else {
                want, opposite := "stopped", "running"
                if r.Operation == "start" {
                    want, opposite = "running", "stopped"
                }
                if noInstance {
                    if observed.Status != opposite {
                        return fault.New("CLOUD_UNCONFIRMED", "cloud_unconfirmed", nil)
                    }
                    r.Status = "not_applied"
                } else {
                    if observed.Status != want || r.Operation == "start" && r.Plan.Requirements.GPUCount > 0 && !gpuRunning(observed, r.Plan.Requirements) {
                        return fault.New("CLOUD_UNCONFIRMED", "cloud_unconfirmed", nil)
                    }
                    r.Status = "completed"
                }
            }
        }
        return s.Receipts.Save(r)
    })
    return r, Failure(err)
}

func directCandidatePlans(base Plan) []Plan {
    models := base.QueryGPUModels()
    if len(models) == 0 {
        return []Plan{base}
    }
    out := make([]Plan, 0, len(models))
    for _, model := range models {
        p := base
        p.Requirements.GPUModels = []string{model}
        p.Requirements.Pool = nil
        out = append(out, p)
    }
    return out
}

func candidateModel(p Plan) string {
    if len(p.Requirements.GPUModels) > 0 {
        return p.Requirements.GPUModels[0]
    }
    if p.Colab.Variant == "cpu" {
        return "CPU"
    }
    return ""
}

func backoff(base time.Duration, failures int, err error) time.Duration {
    return pollDelayCapped(base, failures, err, false, 5*time.Minute)
}

func pollDelay(base time.Duration, failures int, err error, continuous bool) time.Duration {
    return pollDelayCapped(base, failures, err, continuous, 5*time.Minute)
}

func pollDelayCapped(base time.Duration, failures int, err error, continuous bool, ceiling time.Duration) time.Duration {
    if base <= 0 {
        base = 2 * time.Second
    }
    if ceiling <= 0 {
        ceiling = 5 * time.Minute
    }
    d := min(base*time.Duration(1<<min(failures, 5)), max(base, ceiling))
    if continuous {
        // ±25% symmetric jitter prevents lockstep polling during continuous sniping.
        span := max(int64(1), int64(d/4))
        d += time.Duration(rand.Int64N(2*span+1) - span)
        if d <= 0 {
            d = time.Millisecond
        }
    } else {
        // Positive jitter never polls faster than the user's interval.
        d += time.Duration(rand.Int64N(max(1, int64(d/5))))
    }
    var api *APIError
    if errors.As(err, &api) {
        d = max(d, api.RetryAfter)
    }
    return d
}
