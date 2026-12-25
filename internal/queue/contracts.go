// Package queue defines admission contracts independently of process
// supervision. Admission and execution use the same Run ID.
package queue

import "time"

const Version = 1

// Request is the public queue identity and admission phase, never a private spec.
type Request struct {
    FormatVersion int        `json:"format_version"`
    TargetID      string     `json:"target_id"`
    ProjectName   string     `json:"project_name,omitempty"`
    JobKey        string     `json:"job_key,omitempty"`
    ProjectID     string     `json:"project_id"`
    RunID         string     `json:"run_id"`
    State         string     `json:"state"`
    Priority      int        `json:"priority"`
    Sequence      uint64     `json:"sequence"`
    Position      *int       `json:"position,omitempty"`
    SlotIndex     *int       `json:"slot_index,omitempty"`
    GPUIDs        []string   `json:"gpu_ids,omitempty"`
    CreatedAt     time.Time  `json:"created_at"`
    UpdatedAt     time.Time  `json:"updated_at"`
    AttemptedAt   *time.Time `json:"attempted_at,omitempty"`
    ReasonCode    string     `json:"reason_code,omitempty"`
}

// Status describes the shared machine/user admission ledger and GPU slot configuration.
type Status struct {
    TargetID           string   `json:"target_id"`
    Slots              int      `json:"slots"`
    GPUs               []string `json:"gpus,omitempty"`
    GPUsPerSlot        int      `json:"gpus_per_slot,omitempty"`
    IdleShutdownMillis int64    `json:"idle_shutdown_millis,omitempty"`
    Reserved           int      `json:"reserved"`
    Queued             int      `json:"queued"`
    Paused             bool     `json:"paused"`
    CoordinatorRunning bool     `json:"coordinator_running"`
}

// Command is the private machine-level control input carried over SSH.
type Command struct {
    Action                   string    `json:"action"`
    TargetID                 string    `json:"target_id,omitempty"`
    HostBinding              string    `json:"host_binding,omitempty"`
    Slots                    *int      `json:"slots,omitempty"`
    GPUs                     []string  `json:"gpus,omitempty"`
    GPUsPerSlot              *int      `json:"gpus_per_slot,omitempty"`
    IdleShutdownMillis       *int64    `json:"idle_shutdown_millis,omitempty"`
    WebhookURL               string    `json:"webhook_url,omitempty"`
    WebhookBearer            string    `json:"webhook_bearer,omitempty"`
    WebhookAllowInsecureHTTP bool      `json:"webhook_allow_insecure_http,omitempty"`
    Paused                   *bool     `json:"paused,omitempty"`
    Priority                 int       `json:"priority,omitempty"`
    CreatedAt                time.Time `json:"created_at,omitzero"`
    Limit                    int       `json:"limit,omitempty"`
}

// Result preserves selected identities and admission facts on partial failures.
type Result struct {
    Target   string    `json:"target,omitempty"`
    Request  *Request  `json:"request,omitempty"`
    Requests []Request `json:"requests,omitempty"`
    HasMore  bool      `json:"has_more,omitempty"`
    Status   *Status   `json:"status,omitempty"`
}
