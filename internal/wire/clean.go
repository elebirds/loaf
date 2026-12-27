package wire

import "time"

// RunSummary retains only a completed execution's public result, never its
// command, environment, or private supervisor identities.
type RunSummary struct {
    Status          string     `json:"status"`
    Phase           string     `json:"phase,omitempty"`
    CreatedAt       time.Time  `json:"created_at"`
    CompletedAt     *time.Time `json:"completed_at"`
    ExitCode        *int       `json:"exit_code"`
    Signal          string     `json:"signal,omitempty"`
    Reason          string     `json:"reason,omitempty"`
    StopGraceMillis *int64     `json:"stop_grace_millis,omitempty"`
}

// Summary projects a record onto the small public terminal result.
func Summary(record *RunRecord) RunSummary {
    return RunSummary{record.Status, record.Phase, record.CreatedAt, record.CompletedAt, record.ExitCode, record.Signal, record.Reason, record.StopGraceMillis}
}

// Valid reports whether this is a confirmed retained terminal outcome.
func (s RunSummary) Valid() bool {
    return Terminal(s.Status) && !s.CreatedAt.IsZero() && s.CompletedAt != nil && !s.CompletedAt.Before(s.CreatedAt)
}

// CleanupReceipt is the small deletion recovery marker kept in project state.
// For unstarted runs fenced before launch, NoStartAt records the fence time.
type CleanupReceipt struct {
    FormatVersion int        `json:"format_version"`
    Version       string     `json:"version"`
    Root          string     `json:"root"`
    ProjectID     string     `json:"project_id"`
    RunID         string     `json:"run_id"`
    Summary       RunSummary `json:"summary"`
    NoStartAt     *time.Time `json:"no_start_at,omitempty"`
    CleanedAt     *time.Time `json:"cleaned_at,omitempty"`
    Device        uint64     `json:"device"`
    Inode         uint64     `json:"inode"`
}

// Valid requires evidence of termination or a durable fence before deletion.
func (r CleanupReceipt) Valid() bool {
    if r.FormatVersion != 1 || r.CleanedAt != nil && r.CleanedAt.IsZero() {
        return false
    }
    if r.NoStartAt != nil {
        return !r.NoStartAt.IsZero() && r.Summary == (RunSummary{})
    }
    return r.Summary.Valid()
}
