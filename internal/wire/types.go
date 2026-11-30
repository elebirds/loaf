// Package wire contains the small, language-independent client/runner contract.
package wire

import (
    "time"

    "github.com/elebirds/loaf/internal/queue"
)

// FormatVersion is the current internal request and record format.
const FormatVersion = 1

// ActionCancelAutoStop disarms the remote shutdown authorized for one run.
const ActionCancelAutoStop = "cancel-autostop"

// QueueActionListRuns reads selected runs' queue admissions without waking
// dispatch or rebinding the saved queue identity.
const QueueActionListRuns = "list-runs"

// Stop defaults apply to new supervisors; existing runs keep their bound runner.
const (
    DefaultStopGrace = 10 * time.Second
    MaxStopGrace     = 5 * time.Minute
)

// Version is set identically in both executables by the build script.
var Version = "dev"

// Request is one SSH stdin control document. Args are never interpreted as Shell code.
type Request struct {
    Queue                    *queue.Command    `json:"queue,omitempty"`
    FormatVersion            int               `json:"format_version"`
    Version                  string            `json:"version"`
    Action                   string            `json:"action"`
    Root                     string            `json:"root,omitempty"`
    ProjectID                string            `json:"project_id,omitempty"`
    RunID                    string            `json:"run_id,omitempty"`
    RunIDs                   []string          `json:"run_ids,omitempty"`
    QueueRequestID           string            `json:"queue_request_id,omitempty"`
    JobKey                   string            `json:"job_key,omitempty"`
    Name                     string            `json:"name,omitempty"`
    Target                   string            `json:"target,omitempty"`
    AttemptedAt              *time.Time        `json:"attempted_at,omitempty"`
    Args                     []string          `json:"args,omitempty"`
    Setup                    string            `json:"setup,omitempty"`
    Env                      map[string]string `json:"env,omitempty"`
    SharedDirs               []string          `json:"shared_dirs,omitempty"`
    WaitMillis               int64             `json:"wait_millis,omitempty"`
    Tail                     int               `json:"tail,omitempty"`
    GraceMillis              *int64            `json:"grace_millis,omitempty"`
    Outputs                  []string          `json:"outputs,omitempty"`
    DestinationFS            *OutputFilesystem `json:"destination_filesystem,omitempty"`
    Depth                    int               `json:"depth,omitempty"`
    Limit                    int               `json:"limit,omitempty"`
    Force                    bool              `json:"force,omitempty"`
    MaxRuntimeMillis         int64             `json:"max_runtime_millis,omitempty"`
    AutoStop                 bool              `json:"auto_stop,omitempty"`
    AutoStopDelayMillis      int64             `json:"auto_stop_delay_millis,omitempty"`
    WebhookURL               string            `json:"webhook_url,omitempty"`
    WebhookBearer            string            `json:"webhook_bearer,omitempty"`
    WebhookAllowInsecureHTTP bool              `json:"webhook_allow_insecure_http,omitempty"`
}

// RunRecord is persisted by the remote execution owner.
type RunRecord struct {
    FormatVersion   int        `json:"format_version"`
    Request         Request    `json:"request"`
    Status          string     `json:"status"`
    Phase           string     `json:"phase,omitempty"`
    CreatedAt       time.Time  `json:"created_at"`
    CompletedAt     *time.Time `json:"completed_at,omitempty"`
    SupervisorPID   int        `json:"supervisor_pid,omitempty"`
    SupervisorStart string     `json:"supervisor_start,omitempty"`
    BootID          string     `json:"boot_id,omitempty"`
    ChildPID        int        `json:"child_pid,omitempty"`
    ExitCode        *int       `json:"exit_code"`
    Signal          string     `json:"signal,omitempty"`
    Reason          string     `json:"reason,omitempty"`
    CopyMillis      int64      `json:"copy_millis"`
    StopGraceMillis *int64     `json:"stop_grace_millis,omitempty"`
}

// GPUInfo describes one GPU observed on the remote machine.
type GPUInfo struct {
    Index         int    `json:"index"`
    Name          string `json:"name"`
    MemoryTotalMB int    `json:"memory_total_mb"`
    MemoryUsedMB  int    `json:"memory_used_mb"`
    MemoryFreeMB  int    `json:"memory_free_mb"`
    Utilization   int    `json:"utilization_pct"`
    Processes     int    `json:"processes"`
}

// MachineHealth summarizes live remote disk and GPU capacity for preflight checks.
type MachineHealth struct {
    RemoteDir    string    `json:"remote_dir,omitempty"`
    FreeDiskGB   float64   `json:"free_disk_gb"`
    TotalDiskGB  float64   `json:"total_disk_gb"`
    HasAutoDLTmp bool      `json:"has_autodl_tmp,omitempty"`
    GPUs         []GPUInfo `json:"gpus,omitempty"`
}

// Error is machine-readable; only the local CLI chooses explanatory language.
type Error struct {
    Code string `json:"code"`
    Path string `json:"path,omitempty"`
}

// Response is the single control response on SSH stdout.
type Response struct {
    Queue         *queue.Result         `json:"queue,omitempty"`
    FormatVersion int                   `json:"format_version"`
    Version       string                `json:"version"`
    OK            bool                  `json:"ok"`
    Record        *RunRecord            `json:"record,omitempty"`
    Records       map[string]*RunRecord `json:"records,omitempty"`
    LogTails      map[string]string     `json:"log_tails,omitempty"`
    Health        *MachineHealth        `json:"health,omitempty"`
    Error         *Error                `json:"error,omitempty"`
    Log           *LogChunk             `json:"log,omitempty"`
    Outputs       *OutputSelection      `json:"outputs,omitempty"`
    Inventory     *OutputInventory      `json:"inventory,omitempty"`
    Cleanup       *CleanupReceipt       `json:"cleanup,omitempty"`
}

// OutputSelection is a transient read-only selection, not an artifact inventory.
type OutputSelection struct {
    Available []string `json:"available"`
    Missing   []string `json:"missing"`
    // Names and Namespace are transient Windows pull validation, never records.
    Names     []OutputName `json:"names,omitempty"`
    Namespace string       `json:"namespace,omitempty"`
}

// LogChunk is a bounded UTF-8 view of the durable log; offset counts source bytes.
type LogChunk struct {
    Text      string `json:"text"`
    Offset    int64  `json:"offset"`
    Truncated bool   `json:"truncated"`
}

// Observation combines a status snapshot with a bounded log tail.
type Observation struct {
    Record *RunRecord `json:"record"`
    Log    LogChunk   `json:"log"`
}

// LogEvent belongs to a transient observation stream, not a stored event log.
type LogEvent struct {
    Type   string     `json:"type"`
    Record *RunRecord `json:"record,omitempty"`
    Log    LogChunk   `json:"log"`
}

// Terminal reports a known, retained execution outcome (including confirmed host reboot loss).
func Terminal(status string) bool {
    return status == "succeeded" || status == "failed" || status == "stopped" || status == "lost"
}

// AutoStopEligible excludes operator stops and losses, but includes the run's own time limit.
func AutoStopEligible(status, reason string) bool {
    return status == "succeeded" || status == "failed" || status == "stopped" && reason == "MAX_RUNTIME_EXCEEDED"
}
