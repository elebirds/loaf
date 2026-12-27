// Package task defines durable run identities and public observation values.
package task

import (
    "path"
    "regexp"
    "time"

    "github.com/elebirds/loaf/internal/config"
    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/wire"
)

// RunRef is a durable locator. The remote record remains the execution truth.
// Queued runs stay visible across status, wait, stop, clean, and pull.
type RunRef struct {
    ID            string        `json:"run_id"`
    ProjectID     string        `json:"project_id"`
    Target        string        `json:"target"`
    Connection    config.Target `json:"connection"`
    RemoteDir     string        `json:"remote_dir"`
    Runner        string        `json:"runner"`
    Version       string        `json:"version"`
    QueueTargetID string        `json:"queue_target_id,omitempty"`
    JobKey        string        `json:"-"`
    Outputs       []string      `json:"outputs"`
    CreatedAt     time.Time     `json:"created_at"`
    AttemptedAt   *time.Time    `json:"attempted_at,omitempty"`
    Submission    string        `json:"submission"`
    Cleanup       *RunCleanup   `json:"cleanup,omitempty"`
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
    // A pending request alone proves neither deletion nor cancellation.
    return c.Forced || c.Summary.Valid() || c.CleanedAt == nil && c.Summary == (wire.RunSummary{})
}

var projectIDPattern = regexp.MustCompile(`^p_[0-9a-f]{24}$`)
var runIDPattern = regexp.MustCompile(`^r_[0-9a-f]{24}$`)

// ValidRun checks a durable locator before it enters the state store.
func ValidRun(ref RunRef) bool {
    validSubmission := ref.Submission == "preparing" ||
        (ref.Submission == "not_submitted" && ref.AttemptedAt == nil) ||
        (ref.Submission == "queued" && ref.QueueTargetID != "") ||
        (ref.Submission == "submitted" && ref.AttemptedAt != nil) ||
        (ref.Submission == "uncertain" && (ref.AttemptedAt != nil || ref.QueueTargetID != ""))
    return runIDPattern.MatchString(ref.ID) && projectIDPattern.MatchString(ref.ProjectID) &&
        (ref.JobKey == "" || ValidateJobKey(ref.JobKey) == nil) && config.ValidName(ref.Target) && config.ValidRemotePath(ref.RemoteDir) && path.IsAbs(ref.Runner) &&
        ref.Version != "" && !ref.CreatedAt.IsZero() &&
        (ref.Cleanup == nil || ref.Cleanup.Valid()) &&
        validSubmission
}

// CheckPayload rejects incompatible or reclaimed runs before remote file access.
func (ref RunRef) CheckPayload() error {
    if !wire.CompatibleVersion(wire.Version, ref.Version) {
        f := fault.New("VERSION_MISMATCH", "runner_version_mismatch", map[string]any{"Expected": wire.Version, "Actual": ref.Version})
        f.Hint = "runner_version_hint"
        return f
    }
    if ref.Cleanup != nil {
        code, message := "CLEAN_UNCONFIRMED", "clean_unconfirmed"
        if ref.Cleanup.CleanedAt != nil {
            code, message = "RUN_CLEANED", "clean_run_cleaned"
        }
        f := fault.New(code, message, nil)
        if ref.Cleanup.CleanedAt == nil {
            f.Hint = "clean_retry"
        }
        return f
    }
    return nil
}

// WorkDir is the planned Linux working directory. Only a remote check can
// confirm the files exist.
func (ref RunRef) WorkDir() string {
    if ref.Cleanup != nil || !path.IsAbs(ref.RemoteDir) || !wire.CompatibleVersion(wire.Version, ref.Version) {
        return ""
    }
    return path.Join(wire.RunDir(ref.RemoteDir, ref.ID), "work")
}

// Visible reports whether a run should appear in history and explicit wait or pull selections.
func (ref RunRef) Visible() bool {
    return ref.Submission != "preparing" && ref.Submission != "not_submitted"
}
