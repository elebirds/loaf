// Package task defines durable run identities and public observation values.
package task

import (
    "path"
    "regexp"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/wire"
)

// RunRef is a durable locator. The remote record remains the execution truth.
// Queued runs stay visible across status, wait, stop, clean, and pull.
type RunRef struct {
    ID             string        `json:"run_id"`
    ProjectID      string        `json:"project_id"`
    Target         string        `json:"target"`
    Connection     config.Target `json:"connection"`
    RemoteDir      string        `json:"remote_dir"`
    Runner         string        `json:"runner"`
    Version        string        `json:"version"`
    QueueRequestID string        `json:"queue_request_id,omitempty"`
    QueueTargetID  string        `json:"queue_target_id,omitempty"`
    JobKey         string        `json:"job_key,omitempty"`
    Outputs        []string      `json:"outputs"`
    CreatedAt      time.Time     `json:"created_at"`
    AttemptedAt    *time.Time    `json:"attempted_at,omitempty"`
    Submission     string        `json:"submission"`
    Cleanup        *RunCleanup   `json:"cleanup,omitempty"`
    Name           string        `json:"-"`
    Tags           []string      `json:"-"`
}

// RunCleanup preserves payload deletion and optional no-start fence metadata.
type RunCleanup struct {
    RequestedAt time.Time       `json:"requested_at"`
    NoStartAt   *time.Time      `json:"no_start_at,omitempty"`
    CleanedAt   *time.Time      `json:"cleaned_at,omitempty"`
    Forced      bool            `json:"forced,omitempty"`
    Summary     wire.RunSummary `json:"summary"`
}

// Valid reports whether cleanup metadata is well-formed.
func (c RunCleanup) Valid() bool {
    if c.RequestedAt.IsZero() {
        return false
    }
    if c.NoStartAt != nil {
        return !c.NoStartAt.IsZero() && (c.CleanedAt == nil || !c.CleanedAt.IsZero())
    }
    if c.Forced {
        return true
    }
    return c.Summary.Valid()
}

var projectIDPattern = regexp.MustCompile(`^p_[0-9a-f]{24}$`)
var runIDPattern = regexp.MustCompile(`^r_[0-9a-f]{24}$`)
var queueIDPattern = regexp.MustCompile(`^q_[0-9a-f]{24}$`)

// ValidRun checks a durable locator before it enters the state store.
func ValidRun(ref RunRef) bool {
    validSubmission := ref.Submission == "preparing" ||
        (ref.Submission == "queued" && ref.QueueRequestID != "") ||
        (ref.Submission == "submitted" && ref.AttemptedAt != nil) ||
        (ref.Submission == "uncertain" && (ref.AttemptedAt != nil || ref.QueueRequestID != ""))
    return runIDPattern.MatchString(ref.ID) && projectIDPattern.MatchString(ref.ProjectID) &&
        (ref.QueueRequestID == "") == (ref.QueueTargetID == "") &&
        (ref.QueueRequestID == "" || queueIDPattern.MatchString(ref.QueueRequestID)) &&
        config.ValidName(ref.Target) && config.ValidRemotePath(ref.RemoteDir) && path.IsAbs(ref.Runner) &&
        ref.Version != "" && !ref.CreatedAt.IsZero() &&
        (ref.Cleanup == nil || ref.Cleanup.Valid()) &&
        validSubmission
}

// Visible reports whether a run should appear in history and explicit wait or pull selections.
func (ref RunRef) Visible() bool {
    return ref.Submission != "preparing"
}
