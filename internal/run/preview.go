package run

import (
    "github.com/elebirds/loaf/internal/cloud"
    "github.com/elebirds/loaf/internal/config"
    sources "github.com/elebirds/loaf/internal/sync"
    "github.com/elebirds/loaf/internal/task"
)

// RunPreview explains a local plan, not a submission or frozen source snapshot.
// It deliberately omits endpoint/authentication data and environment values.
type RunPreview struct {
    Shutdown          *cloud.ShutdownPlan `json:"shutdown,omitempty"`
    DryRun            bool                `json:"dry_run"`
    Root              string              `json:"root"`
    Target            string              `json:"target"`
    RunMode           config.RunMode      `json:"run_mode"`
    Args              []string            `json:"args"`
    SetupPresent      bool                `json:"setup_present"`
    EnvironmentKeys   []string            `json:"environment_keys"`
    SharedDirs        []string            `json:"shared_dirs,omitempty"`
    RemoteBase        string              `json:"remote_base"`
    RemoteDirectory   string              `json:"remote_directory,omitempty"`
    ExistingProjectID string              `json:"existing_project_id,omitempty"`
    WaitMillis        int64               `json:"wait_millis"`
    MaxRuntimeMillis  int64               `json:"max_runtime_millis"`
    Tail              int                 `json:"tail"`
    Outputs           []string            `json:"outputs"`
    Pull              config.PullPolicy   `json:"pull"`
    Source            sources.Plan        `json:"source"`
    Metadata          task.RunMetadata    `json:"metadata"`
    JobKey            string              `json:"job_key,omitempty"`
    AutoStop          bool                `json:"auto_stop,omitempty"`
    Webhook           string              `json:"webhook,omitempty"`
    Provenance        map[string][]string `json:"provenance"`
}
