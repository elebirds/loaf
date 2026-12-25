package run

import "github.com/elebirds/loaf/internal/cloud"

// RunPreview explains a local plan, not a submission or frozen source snapshot.
// It deliberately omits endpoint/authentication data and environment values.
type RunPreview struct {
    Shutdown         *cloud.ShutdownPlan `json:"shutdown,omitempty"`
    DryRun           bool                `json:"dry_run"`
    Target           string              `json:"target"`
    Direct           bool                `json:"direct,omitempty"`
    Args             []string            `json:"args"`
    SetupPresent     bool                `json:"setup_present,omitempty"`
    EnvironmentKeys  []string            `json:"environment_keys,omitempty"`
    SharedDirs       []string            `json:"shared_dirs,omitempty"`
    Wait             bool                `json:"wait"`
    MaxRuntimeMillis int64               `json:"max_runtime_millis,omitempty"`
    Outputs          []string            `json:"outputs"`
    Pull             bool                `json:"pull,omitempty"`
    Source           SourceSummary       `json:"source"`
    JobKey           string              `json:"job_key,omitempty"`
    AutoStop         bool                `json:"auto_stop,omitempty"`
    Webhook          bool                `json:"webhook,omitempty"`
}

type SourceSummary struct {
    Files      int   `json:"files"`
    Bytes      int64 `json:"bytes"`
    Checksum   bool  `json:"checksum,omitempty"`
    AllowLarge bool  `json:"allow_large,omitempty"`
}
