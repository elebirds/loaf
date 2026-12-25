package cli

import (
    "encoding/csv"
    "strings"
    "time"

    "github.com/alecthomas/kong"
)

// grammar is the sole declaration of commands, flags, arity and help identities.
// Bootstrap and help inspect Kong's compiled model; neither has its own flag list.
type grammar struct {
    Lang        *string        `help:"flag_lang"`
    JSON        bool           `help:"flag_json"`
    Interactive bool           `short:"i" help:"flag_interactive" conflicts-with:"--json"`
    Trace       bool           `help:"flag_trace" ux-group:"advanced"`
    Target      *string        `help:"flag_target" config:"target"`
    HelpFlag    bool           `name:"help" short:"h" help:"flag_help"`
    VersionFlag bool           `name:"version" help:"flag_version"`
    Machine     machineCommand `cmd:"" group:"machines" help:"machine_short" example:"loaf machine"`
    Check       checkCommand   `cmd:"" group:"diagnostics" help:"check_short" example:"loaf check"`
    Version     struct{}       `cmd:"" group:"diagnostics" help:"version_short" example:"loaf version"`
    Run         runCommand     `cmd:"" group:"experiments" help:"run_short" example:"loaf run -- python3 train.py" usage-args:"run_args"`
    PS          psCommand      `cmd:"" name:"status" group:"experiments" help:"ps_short" example:"loaf status"`
    Logs        logsCommand    `cmd:"" group:"experiments" help:"logs_short" example:"loaf logs"`
    Stop        stopCommand    `cmd:"" group:"experiments" help:"stop_short" example:"loaf stop"`
    Inspect     inspectCommand `cmd:"" hidden:"" group:"experiments" help:"inspect_short" example:"loaf inspect --job-key pilot/a/1"`
    Outputs     outputsCommand `cmd:"" group:"experiments" help:"outputs_short" example:"loaf outputs"`
    Wait        waitCommand    `cmd:"" group:"experiments" help:"wait_short" example:"loaf wait --tag experiment"`
    Pull        pullCommand    `cmd:"" group:"experiments" help:"pull_short" example:"loaf pull"`
    Exec        execCommand    `cmd:"" group:"machines" help:"exec_short" example:"loaf exec -- nvidia-smi" usage-args:"exec_args"`
    SSH         struct{}       `cmd:"" name:"ssh" group:"machines" help:"interactive_short" example:"loaf ssh"`
    Forward     forwardCommand `cmd:"" group:"machines" help:"forward_short" example:"loaf forward 6006"`
    Clean       cleanCommand   `cmd:"" group:"experiments" help:"clean_short" example:"loaf clean r_example --dry-run"`
    Sync        syncCommand    `cmd:"" group:"experiments" help:"sync_short" example:"loaf sync --dry-run"`
    Upload      uploadCommand  `cmd:"" group:"experiments" help:"upload_short" example:"loaf upload ./weights checkpoints"`
    Cloud       cloudCommand   `cmd:"" group:"resources" help:"cloud_short" example:"loaf cloud"`
    Queue       queueCommand   `cmd:"" group:"experiments" help:"queue_short" example:"loaf queue"`
    Help        helpCommand    `cmd:"" group:"diagnostics" help:"help_short" example:"loaf help run"`
}

type machineCommand struct {
    List      struct{}          `cmd:"" default:"1" help:"machine_list_short" example:"loaf machine list"`
    Show      requiredName      `cmd:"" help:"machine_show_short" example:"loaf machine show lab"`
    Add       addCommand        `cmd:"" help:"add_short" example:"loaf machine add lab --ssh lab-gpu"`
    Use       requiredName      `cmd:"" help:"use_short" example:"loaf machine use lab"`
    Set       machineSetCommand `cmd:"" help:"machine_set_short" example:"loaf machine set lab --run-mode queue"`
    Remove    requiredName      `cmd:"" help:"remove_short" example:"loaf machine remove lab"`
    SSHConfig sshConfigCommand  `cmd:"" name:"ssh-config" help:"machine_ssh_config_short" example:"loaf machine ssh-config"`
}

type sshConfigCommand struct {
    Write bool `help:"flag_ssh_config_write"`
}

type machineSetCommand struct {
    Name    string `arg:"" help:"name_arg" value-type:"name"`
    RunMode string `required:"" enum:"direct,queue" help:"flag_run_mode"`
}

type inspectCommand struct {
    ID     string  `arg:"" optional:"" help:"run_id_arg" value-type:"run-id"`
    JobKey *string `help:"flag_job_key" exactly-one-of:"run-id --job-key"`
}

type requiredName struct {
    Name string `arg:"" help:"name_arg" value-type:"name"`
}

type optionalID struct {
    ID string `arg:"" optional:"" help:"cloud_request_arg" value-type:"request-id"`
}

type helpCommand struct {
    Command []string `arg:"" optional:"" sep:"none" help:"command_arg"`
}

type addCommand struct {
    Name      string `arg:"" optional:"" help:"name_arg" value-type:"name"`
    SSH       string `help:"flag_ssh"`
    RemoteDir string `default:"~/.local/share/loaf/projects" help:"flag_remote" value-type:"path" ux-group:"advanced"`
    Replace   bool   `help:"flag_replace" ux-group:"advanced"`
}

type checkCommand struct {
    Runner  bool          `help:"flag_runner" ux-group:"advanced"`
    Timeout time.Duration `default:"20s" help:"flag_timeout" value-type:"duration" ux-group:"advanced"`
    Targets csvList       `help:"flag_check_targets" value-type:"csv"`
    Report  *string       `help:"flag_check_report" value-type:"path" ux-group:"advanced"`
}

type syncCommand struct {
    DryRun           bool     `help:"flag_dry_run"`
    Mode             *string  `help:"flag_sync_mode" builtin-default:"mirror" config:"sync.mode"`
    RespectGitignore *bool    `help:"flag_respect_gitignore" builtin-default:"true" config:"sync.respect_gitignore" ux-group:"conditions"`
    Exclude          []string `sep:"none" help:"flag_sync_exclude" config:"sync.exclude" ux-group:"conditions"`
    Checksum         *bool    `help:"flag_sync_checksum" builtin-default:"false" config:"sync.checksum" ux-group:"advanced"`
    AllowLarge       *bool    `help:"flag_allow_large" builtin-default:"false" config:"sync.allow_large" ux-group:"advanced"`
}

type uploadCommand struct {
    LocalPath  string `arg:"" help:"upload_local_path_arg" value-type:"path"`
    SharedDir  string `arg:"" help:"upload_shared_dir_arg" value-type:"path"`
    DryRun     bool   `help:"flag_upload_dry_run"`
    Checksum   *bool  `help:"flag_sync_checksum" builtin-default:"false" config:"sync.checksum" ux-group:"advanced"`
    AllowLarge bool   `help:"flag_upload_allow_large" ux-group:"advanced"`
}

type runCommand struct {
    ShutdownAfter *time.Duration `help:"flag_shutdown_after" value-type:"duration" conflicts-with:"--shutdown-at" ux-group:"advanced"`
    ShutdownAt    *string        `help:"flag_shutdown_at" conflicts-with:"--shutdown-after" ux-group:"advanced"`
    DryRun        bool           `help:"flag_run_dry"`
    Name          string         `help:"flag_run_name"`
    Tag           []string       `sep:"none" help:"flag_run_tag"`
    JobKey        *string        `help:"flag_job_key"`
    Env           []string       `short:"e" name:"env" sep:"none" help:"flag_run_env" ux-group:"common"`
    Queue         *bool          `help:"flag_run_queue" conflicts-with:"--direct --auto-stop" ux-group:"common"`
    Direct        *bool          `help:"flag_run_direct" conflicts-with:"--queue" ux-group:"common"`
    Wait          *string        `help:"flag_wait" builtin-default:"0s" value-type:"duration" config:"run.wait" ux-group:"advanced"`
    MaxRuntime    *string        `name:"max-runtime" help:"flag_max_runtime" builtin-default:"0s" value-type:"duration" config:"run.max_runtime" ux-group:"advanced"`
    Pull          bool           `help:"flag_run_pull" ux-group:"common"`
    Into          *string        `help:"flag_pull_into" value-type:"path" ux-group:"advanced"`
    Checksum      *bool          `help:"flag_sync_checksum" builtin-default:"false" config:"sync.checksum" ux-group:"advanced"`
    AllowLarge    *bool          `help:"flag_allow_large" builtin-default:"false" config:"sync.allow_large" ux-group:"advanced"`
    AutoStop      bool           `help:"flag_auto_stop" conflicts-with:"--queue" ux-group:"advanced"`
    Webhook       *string        `help:"flag_webhook" config:"notify.webhook" ux-group:"advanced"`
    Argv          []string       `arg:"" optional:"" passthrough:"partial" sep:"none"`
}

type psCommand struct {
    ID      string   `arg:"" optional:"" help:"run_id_arg" value-type:"run-id"`
    JobKey  *string  `help:"flag_job_key" conflicts-with:"run-id --limit --status --target --name --tag --since --until"`
    Wait    string   `default:"0s" help:"flag_ps_wait" builtin-default:"0s" value-type:"duration" ux-group:"advanced"`
    Limit   *int     `help:"flag_limit" builtin-default:"20" config:"status.limit"`
    Status  []string `sep:"none" help:"ps_flag_status" ux-group:"conditions"`
    Local   bool     `help:"flag_ps_local"`
    Refresh bool     `help:"flag_ps_refresh" ux-group:"advanced"`
    Name    *string  `help:"ps_flag_name" ux-group:"conditions"`
    Tag     []string `sep:"none" help:"ps_flag_tag" ux-group:"conditions"`
    Since   *string  `help:"ps_flag_since" ux-group:"conditions"`
    Until   *string  `help:"ps_flag_until" ux-group:"conditions"`
}

type logsCommand struct {
    ID     string `arg:"" optional:"" help:"run_id_arg" value-type:"run-id"`
    Tail   *int   `short:"n" help:"flag_tail" builtin-default:"100" config:"logs.tail"`
    Follow bool   `short:"f" help:"flag_follow"`
}

type stopCommand struct {
    IDs   []string `arg:"" optional:"" sep:"none" help:"clean_ids_arg" value-type:"run-id"`
    Tag   []string `sep:"none" help:"flag_run_tag"`
    Grace *string  `help:"flag_stop_grace" builtin-default:"10s" value-type:"duration" config:"stop.grace" ux-group:"advanced"`
}

type outputsCommand struct {
    ID            string `arg:"" optional:"" help:"run_id_arg" value-type:"run-id"`
    Depth         int    `default:"2" help:"flag_outputs_depth"`
    Limit         int    `default:"200" help:"flag_outputs_limit"`
    PrepareRunner bool   `help:"flag_outputs_prepare" ux-group:"advanced"`
}

type waitCommand struct {
    IDs      []string      `arg:"" optional:"" sep:"none" help:"clean_ids_arg" value-type:"run-id"`
    Tag      []string      `sep:"none" help:"flag_run_tag"`
    Timeout  time.Duration `default:"30m" help:"flag_wait_timeout" value-type:"duration" ux-group:"advanced"`
    FailFast bool          `name:"fail-fast" help:"flag_wait_fail_fast" ux-group:"common"`
    Pull     bool          `help:"flag_wait_pull" ux-group:"common"`
    Into     *string       `help:"flag_pull_into" value-type:"path" ux-group:"advanced"`
    AutoStop bool          `help:"flag_wait_auto_stop" ux-group:"advanced"`
    Webhook  *string       `help:"flag_wait_webhook" ux-group:"advanced"`
}

type pullCommand struct {
    IDs         []string `arg:"" optional:"" sep:"none" help:"clean_ids_arg" value-type:"run-id"`
    Path        []string `sep:"none" help:"flag_pull_path" value-type:"path"`
    To          *string  `help:"flag_pull_to" value-type:"path"`
    Checksum    *bool    `help:"flag_pull_checksum" builtin-default:"false" config:"pull.checksum" ux-group:"advanced"`
    Into        *string  `help:"flag_pull_into" value-type:"path"`
    Concurrency *int     `help:"flag_pull_concurrency" ux-group:"advanced"`
}

type execCommand struct {
    CWD  *string  `name:"cwd" help:"exec_flag_cwd" builtin-default:"" value-type:"path" config:"exec.cwd"`
    Argv []string `arg:"" optional:"" passthrough:"partial" sep:"none"`
}

type forwardCommand struct {
    Port      int  `arg:"" help:"forward_port_arg"`
    LocalPort *int `help:"forward_flag_local_port"`
}

type cleanCommand struct {
    IDs    []string `arg:"" sep:"none" help:"clean_ids_arg" value-type:"run-id"`
    DryRun bool     `help:"clean_flag_dry_run"`
    Force  bool     `help:"clean_flag_force" ux-group:"advanced"`
    Yes    bool     `short:"y" help:"clean_flag_yes" ux-group:"advanced"`
}

type queueCommand struct {
    List   queueListCommand   `cmd:"" default:"1" help:"queue_list_short" example:"loaf queue list"`
    Enable queueEnableCommand `cmd:"" help:"queue_enable_short" example:"loaf queue enable --slots 1"`
    Pause  struct{}           `cmd:"" help:"queue_pause_short" example:"loaf queue pause"`
    Resume struct{}           `cmd:"" help:"queue_resume_short" example:"loaf queue resume"`
    Reset  struct{}           `cmd:"" help:"queue_reset_short" example:"loaf queue reset"`
}

type queueListCommand struct {
    Limit int `default:"100" help:"flag_queue_limit" ux-group:"advanced"`
}

type queueEnableCommand struct {
    Slots        int            `default:"1" help:"flag_queue_slots"`
    GPUs         csvList        `name:"gpus" help:"flag_queue_gpus" value-type:"csv" ux-group:"common"`
    GPUsPerSlot  *int           `name:"gpus-per-slot" help:"flag_queue_gpus_per_slot" ux-group:"common"`
    IdleShutdown *time.Duration `help:"flag_queue_idle_shutdown" value-type:"duration" ux-group:"advanced"`
    Webhook      *string        `help:"flag_queue_webhook" config:"notify.webhook" ux-group:"advanced"`
}

type cloudCommand struct {
    Catalog         catalogCommand        `cmd:"" group:"cloud_advanced" help:"cloud_catalog_short" example:"loaf cloud catalog gpu"`
    Profile         profileCommand        `cmd:"" group:"cloud_advanced" help:"cloud_profile_short" example:"loaf cloud profile"`
    Account         *string               `help:"cloud_flag_account" config:"cloud.default_account"`
    Product         *string               `help:"cloud_flag_product" config:"resources.product"`
    Login           loginCommand          `cmd:"" group:"cloud_lifecycle" help:"cloud_login_short" example:"loaf cloud login main"`
    Logout          requiredName          `cmd:"" group:"cloud_advanced" help:"cloud_logout_short" example:"loaf cloud logout main"`
    List            cloudListCommand      `cmd:"" group:"cloud_lifecycle" help:"cloud_list_short" example:"loaf cloud list"`
    Info            cloudInstanceCommand  `cmd:"" group:"cloud_lifecycle" help:"cloud_info_short" example:"loaf cloud info instance-id"`
    Credentials     credentialsCommand    `cmd:"" group:"cloud_advanced" help:"cloud_credentials_short" example:"loaf cloud credentials instance-id"`
    Start           cloudStartCommand     `cmd:"" group:"cloud_lifecycle" help:"cloud_start_short" example:"loaf cloud start instance-id"`
    Restart         cloudRestartCommand   `cmd:"" group:"cloud_lifecycle" help:"cloud_restart_short" example:"loaf cloud restart gpu --wait 3m -i"`
    Stop            cloudStopCommand      `cmd:"" group:"cloud_lifecycle" help:"cloud_stop_short" example:"loaf cloud stop instance-id"`
    Resize          cloudResizeCommand    `cmd:"" group:"cloud_lifecycle" help:"cloud_resize_short" example:"loaf cloud resize gpu --data-disk 200GB --quote"`
    Release         cloudReleaseCommand   `cmd:"" group:"cloud_lifecycle" help:"cloud_release_short" example:"loaf cloud release instance-id"`
    KeepAlive       cloudKeepAliveCommand `cmd:"" name:"keepalive" group:"cloud_lifecycle" help:"cloud_keepalive_short" example:"loaf cloud keepalive gpu --for 30m"`
    Search          searchCommand         `cmd:"" group:"cloud_lifecycle" help:"cloud_search_short" example:"loaf cloud search"`
    Watch           searchOptions         `cmd:"" group:"cloud_advanced" help:"cloud_watch_short" example:"loaf cloud watch --wait 10m"`
    Acquire         acquireCommand        `cmd:"" group:"cloud_lifecycle" help:"cloud_acquire_short" example:"loaf cloud acquire"`
    Bind            bindCommand           `cmd:"" group:"cloud_lifecycle" help:"cloud_bind_short" example:"loaf cloud bind gpu --instance instance-id"`
    Requests        optionalID            `cmd:"" group:"cloud_advanced" help:"cloud_requests_short" example:"loaf cloud requests"`
    Reconcile       reconcileCommand      `cmd:"" group:"cloud_advanced" help:"cloud_reconcile_short" example:"loaf cloud reconcile request-id --instance instance-id"`
    AccountCommands accountsCommand       `cmd:"" name:"account" group:"cloud_advanced" help:"cloud_account_short" example:"loaf cloud account"`
}

type cloudInstanceCommand struct {
    ID string `arg:"" help:"cloud_instance_arg" value-type:"instance-id"`
}

type cloudListCommand struct {
    Limit int `default:"100" help:"cloud_flag_limit"`
}

type credentialsCommand struct {
    ID           string `arg:"" help:"cloud_instance_arg" value-type:"instance-id"`
    ShowPassword bool   `help:"cloud_flag_password"`
    ShowToken    bool   `name:"show-token" help:"cloud_flag_token"`
}

type cloudStopCommand struct {
    powerCommand   `embed:""`
    After          *time.Duration `help:"cloud_flag_after" value-type:"duration" conflicts-with:"--at --extend --cancel-schedule --run --wait"`
    At             *string        `help:"cloud_flag_at" conflicts-with:"--after --extend --cancel-schedule --run --wait"`
    Extend         *time.Duration `help:"cloud_flag_extend" value-type:"duration" conflicts-with:"--at --after --cancel-schedule --run --wait"`
    CancelSchedule *bool          `help:"cloud_flag_cancel_schedule" conflicts-with:"--at --after --extend --run --wait"`
}

type cloudRestartCommand struct {
    ID                    string        `arg:"" help:"cloud_instance_arg" value-type:"instance-id"`
    MaxComputeHourlyPrice *string       `help:"cloud_flag_max_compute_hourly_price" value-type:"decimal"`
    Wait                  time.Duration `help:"cloud_flag_restart_wait" value-type:"duration"`
    Yes                   bool          `short:"y" help:"cloud_flag_yes"`
}

type cloudResizeCommand struct {
    Restart               bool           `help:"cloud_flag_restart" conflicts-with:"--quote"`
    Wait                  *time.Duration `help:"cloud_flag_restart_wait" value-type:"duration" requires:"--restart"`
    MaxComputeHourlyPrice *string        `help:"cloud_flag_max_compute_hourly_price" value-type:"decimal" requires:"--restart"`
    ID                    string         `arg:"" help:"cloud_instance_arg" value-type:"instance-id"`
    DataDisk              string         `required:"" help:"cloud_flag_data_disk"`
    Quote                 bool           `help:"cloud_flag_disk_quote"`
    MaxStorageDailyPrice  *string        `help:"cloud_flag_storage_cap" value-type:"decimal"`
    Yes                   bool           `short:"y" help:"cloud_flag_yes"`
}

type powerCommand struct {
    Run      *string        `help:"cloud_flag_run" value-type:"run-id"`
    ID       string         `arg:"" optional:"" help:"cloud_instance_arg" value-type:"instance-id"`
    Yes      bool           `short:"y" help:"cloud_flag_yes"`
    Wait     *time.Duration `help:"cloud_flag_power_wait" value-type:"duration"`
    Progress string         `enum:"auto,plain,json,none" default:"auto" help:"cloud_flag_progress"`
}

type cloudStartCommand struct {
    ShutdownAfter         *time.Duration `help:"flag_shutdown_after" value-type:"duration" conflicts-with:"--shutdown-at" ux-group:"advanced"`
    ShutdownAt            *string        `help:"flag_shutdown_at" conflicts-with:"--shutdown-after" ux-group:"advanced"`
    powerCommand          `embed:""`
    WaitGPU               *time.Duration `name:"wait-gpu" help:"cloud_flag_wait_gpu" value-type:"duration" conflicts-with:"--continuous --no-gpu"`
    Continuous            bool           `help:"cloud_flag_start_continuous" conflicts-with:"--wait-gpu --no-gpu"`
    MaxComputeHourlyPrice *string        `help:"cloud_flag_max_compute_hourly_price" value-type:"decimal"`
    Webhook               *string        `help:"cloud_flag_start_webhook"`
    NoGPU                 bool           `name:"no-gpu" help:"cloud_flag_no_gpu"`
}

type cloudReleaseCommand struct {
    ID  string `arg:"" help:"cloud_instance_arg" value-type:"instance-id"`
    Yes bool   `short:"y" help:"cloud_flag_yes"`
}

type cloudKeepAliveCommand struct {
    ID            string        `arg:"" help:"cloud_instance_arg" value-type:"instance-id"`
    For           time.Duration `required:"" help:"cloud_flag_keepalive_for" value-type:"duration"`
    Interval      time.Duration `help:"cloud_flag_keepalive_interval" value-type:"duration"`
    ReleaseOnExit bool          `name:"release-on-exit" help:"cloud_flag_keepalive_release"`
    Yes           bool          `short:"y" help:"cloud_flag_yes"`
    Progress      string        `enum:"auto,plain,json,none" default:"auto" help:"cloud_flag_progress"`
}

type ResourceFlags struct {
    MaxStorageDailyPrice  *string  `help:"cloud_flag_storage_cap" config:"resources.max_storage_daily_price" value-type:"decimal" ux-group:"conditions"`
    Profile               string   `help:"cloud_flag_profile" ux-group:"common"`
    GPUVendor             *string  `name:"gpu-vendor" help:"cloud_flag_gpu_vendor" config:"resources.gpu_vendor" ux-group:"conditions"`
    GPUModel              csvList  `name:"gpu-model" help:"cloud_flag_gpu_model" config:"resources.gpu_models" value-type:"csv" ux-group:"common"`
    Pool                  csvList  `help:"cloud_flag_pool" config:"resources.pool" value-type:"csv" ux-group:"common"`
    GPUCount              *int     `name:"gpu-count" help:"cloud_flag_gpu_count" builtin-default:"1" config:"resources.gpu_count" ux-group:"common"`
    MinGPUMemory          *string  `name:"min-gpu-memory" help:"cloud_flag_min_gpu_memory" config:"resources.min_gpu_memory_gib" value-type:"gib" ux-group:"conditions"`
    MinCPUs               *int     `name:"min-cpus" help:"cloud_flag_min_cpus" config:"resources.min_cpus" ux-group:"conditions"`
    MinMemory             *string  `help:"cloud_flag_min_memory" config:"resources.min_memory_gib" value-type:"gib" ux-group:"conditions"`
    MinDisk               *string  `help:"cloud_flag_min_disk" config:"resources.min_disk_gib" value-type:"gib" ux-group:"conditions"`
    Region                csvList  `help:"cloud_flag_region" config:"resources.regions" value-type:"csv" ux-group:"common"`
    MaxComputeHourlyPrice *string  `help:"cloud_flag_max_compute_hourly_price" config:"resources.max_compute_hourly_price" value-type:"decimal" ux-group:"common"`
    Currency              *string  `help:"cloud_flag_currency" builtin-default:"CNY" config:"resources.currency" ux-group:"advanced"`
    Wait                  *string  `help:"cloud_flag_wait" builtin-default:"0s" config:"resources.wait_timeout" value-type:"duration" ux-group:"advanced"`
    PollInterval          *string  `help:"cloud_flag_poll_interval" builtin-default:"2s" config:"resources.poll_interval" value-type:"duration" ux-group:"advanced"`
    Image                 *string  `help:"cloud_flag_image" config:"resources.autodl.image" exactly-one-of:"--image --private-image" applicable-when:"operation:acquire clone:false" ux-group:"environment"`
    PrivateImage          *string  `help:"cloud_flag_private_image" config:"resources.autodl.private_image_uuid" conflicts-with:"--image" applicable-when:"auth:session clone:false" ux-group:"environment"`
    GPUSpec               *string  `name:"gpu-spec" help:"cloud_flag_gpu_spec" config:"resources.autodl.gpu_spec_uuid" ux-group:"advanced"`
    GPUSpecID             *int     `name:"gpu-spec-id" help:"cloud_flag_gpu_spec_id" config:"resources.autodl.gpu_spec_id" ux-group:"advanced"`
    CUDAFrom              *int     `name:"cuda-from" help:"cloud_flag_cuda_from" config:"resources.autodl.cuda_from" ux-group:"advanced"`
    ExpandSystemDisk      *int     `help:"cloud_flag_expand_system_disk" config:"resources.autodl.expand_system_disk_gb" ux-group:"environment"`
    ExpandDataDisk        *int     `help:"cloud_flag_expand_data_disk" config:"resources.autodl.expand_data_disk_gb" ux-group:"environment"`
    ColabVariant          *string  `name:"colab-variant" help:"cloud_flag_colab_variant" config:"resources.colab.variant" ux-group:"conditions"`
    ColabHighMem          *bool    `name:"colab-high-mem" help:"cloud_flag_colab_high_mem" config:"resources.colab.high_mem" ux-group:"conditions"`
    MinCCUBalance         *float64 `name:"min-ccu-balance" help:"cloud_flag_min_ccu_balance" config:"resources.colab.min_ccu_balance" ux-group:"common"`
}

type searchOptions struct {
    ResourceFlags `embed:""`
    Limit         int `default:"100" help:"cloud_flag_limit" ux-group:"advanced"`
}

type searchCommand struct {
    searchOptions `embed:""`
    ShowRejected  bool `help:"cloud_flag_show_rejected" ux-group:"advanced"`
}

type acquireCommand struct {
    DataDisk      *string        `help:"cloud_flag_data_disk" conflicts-with:"--expand-data-disk" ux-group:"environment"`
    ShutdownAfter *time.Duration `help:"flag_shutdown_after" value-type:"duration" conflicts-with:"--shutdown-at" ux-group:"advanced"`
    ShutdownAt    *string        `help:"flag_shutdown_at" conflicts-with:"--shutdown-after" ux-group:"advanced"`
    Continuous    *bool          `help:"cloud_flag_continuous" config:"resources.continuous" conflicts-with:"--wait --offer" ux-group:"common"`
    Offer         string         `help:"cloud_flag_offer" conflicts-with:"--continuous --wait" ux-group:"common"`
    DryRun        bool           `help:"cloud_flag_acquire_preview" ux-group:"common"`
    Progress      string         `enum:"auto,plain,json,none" default:"auto" help:"cloud_flag_progress" ux-group:"advanced"`
    Name          string         `arg:"" optional:"" help:"name_arg" value-type:"name"`
    ResourceFlags `embed:""`
    Limit         int            `default:"100" help:"cloud_flag_limit" ux-group:"advanced"`
    CloneFrom     *string        `help:"cloud_flag_clone_from" ux-group:"environment"`
    Replace       bool           `help:"cloud_flag_replace" ux-group:"environment"`
    ReleaseSource bool           `name:"release-source" help:"cloud_flag_release_source" ux-group:"environment"`
    Yes           bool           `short:"y" help:"cloud_flag_yes" ux-group:"common"`
    AllowUnquoted bool           `help:"cloud_flag_unquoted" ux-group:"advanced"`
    RemoteDir     *string        `help:"flag_remote" builtin-default:"~/.local/share/loaf/projects" value-type:"path" ux-group:"advanced"`
    ReadyTimeout  *time.Duration `help:"cloud_flag_ready" builtin-default:"5m" value-type:"duration" ux-group:"advanced"`
    Webhook       *string        `help:"cloud_flag_acquire_webhook" config:"notify.webhook" ux-group:"advanced"`
}

type bindCommand struct {
    Name         string         `arg:"" optional:"" help:"name_arg" value-type:"name"`
    Progress     string         `enum:"auto,plain,json,none" default:"auto" help:"cloud_flag_progress"`
    Instance     string         `help:"cloud_flag_instance" exactly-one-of:"--instance --request" requires:"name"`
    Request      string         `help:"cloud_flag_request" conflicts-with:"--instance"`
    RemoteDir    *string        `help:"flag_remote" value-type:"path"`
    Replace      bool           `help:"flag_replace"`
    ReadyTimeout *time.Duration `help:"cloud_flag_ready" builtin-default:"5m" value-type:"duration"`
}

type reconcileCommand struct {
    ID         string `arg:"" help:"cloud_required_request_arg" value-type:"request-id"`
    Instance   string `help:"cloud_flag_instance"`
    NoInstance bool   `help:"cloud_flag_no_instance"`
    Yes        bool   `short:"y" help:"cloud_flag_yes"`
}

type accountsCommand struct {
    Use    requiredName      `cmd:"" help:"cloud_account_use_short" example:"loaf cloud account use main"`
    List   struct{}          `cmd:"" default:"1" help:"cloud_account_list_short" example:"loaf cloud account list"`
    Add    accountAddCommand `cmd:"" help:"cloud_account_add_short" example:"loaf cloud account add main --token-env AUTODL_TOKEN"`
    Remove requiredName      `cmd:"" help:"cloud_account_remove_short" example:"loaf cloud account remove main"`
}

type catalogCommand struct {
    GPU    catalogQuery      `cmd:"" name:"gpu" help:"cloud_catalog_gpu_short" example:"loaf cloud catalog gpu"`
    Region catalogQuery      `cmd:"" help:"cloud_catalog_region_short" example:"loaf cloud catalog region"`
    Image  catalogImageQuery `cmd:"" help:"cloud_catalog_image_short" example:"loaf cloud catalog image"`
}

type catalogQuery struct {
    Query string `help:"cloud_flag_query"`
    Limit int    `default:"100" help:"cloud_flag_limit"`
}

type catalogImageQuery struct {
    catalogQuery `embed:""`
    Kind         string `default:"base" enum:"base,private,community" help:"cloud_flag_image_kind"`
}

type profileCommand struct {
    List   struct{}             `cmd:"" default:"1" help:"cloud_profile_list_short" example:"loaf cloud profile list"`
    Show   requiredName         `cmd:"" help:"cloud_profile_show_short" example:"loaf cloud profile show train"`
    Save   profileSaveCommand   `cmd:"" help:"cloud_profile_save_short" example:"loaf cloud profile save train"`
    Remove profileRemoveCommand `cmd:"" help:"cloud_profile_remove_short" example:"loaf cloud profile remove train --yes"`
}

type profileSaveCommand struct {
    Name          string `arg:"" help:"name_arg" value-type:"name"`
    ResourceFlags `embed:""`
    Continuous    *bool `help:"cloud_flag_continuous"`
    Replace       bool  `help:"flag_replace"`
}

type profileRemoveCommand struct {
    Name string `arg:"" help:"name_arg" value-type:"name"`
    Yes  bool   `short:"y" help:"cloud_flag_yes"`
}

type accountAddCommand struct {
    Name         string `arg:"" help:"name_arg" value-type:"name"`
    Provider     string `default:"autodl" help:"cloud_flag_provider"`
    Auth         string `default:"session" help:"cloud_flag_auth"`
    TokenEnv     string `help:"cloud_flag_token_env"`
    AppVersion   string `help:"cloud_flag_app_version"`
    QuotaProject string `name:"quota-project" help:"cloud_flag_quota_project"`
    Replace      bool   `help:"cloud_flag_account_replace"`
    Default      bool   `help:"cloud_flag_default"`
}

type loginCommand struct {
    Name             string  `arg:"" help:"name_arg" value-type:"name"`
    Provider         string  `default:"autodl" help:"cloud_flag_provider"`
    Username         string  `help:"cloud_flag_username"`
    CredentialStore  *string `help:"cloud_flag_credential_store" config:"cloud.credential_store"`
    PhoneArea        *string `help:"cloud_flag_phone_area"`
    QuotaProject     string  `name:"quota-project" help:"cloud_flag_quota_project"`
    OAuthClientFile  string  `name:"oauth-client-file" help:"cloud_flag_oauth_client_file" value-type:"path"`
    FromColabCLI     bool    `name:"from-colab-cli" help:"cloud_flag_from_colab_cli"`
    NoBrowser        bool    `name:"no-browser" help:"cloud_flag_no_browser"`
    PasswordStdin    bool    `help:"cloud_flag_password_stdin"`
    Prompt           bool    `help:"cloud_flag_prompt_password"`
    Verify           bool    `help:"cloud_flag_verify"`
    RememberPassword bool    `default:"true" help:"cloud_flag_remember"`
    Replace          bool    `help:"cloud_flag_account_replace"`
    Default          bool    `help:"cloud_flag_default"`
}

// csvList retains explicit empty replacement and the existing CSV flag grammar.
type csvList struct {
    Values  []string
    Present bool
}

func (v *csvList) Decode(ctx *kong.DecodeContext) error {
    token, err := ctx.Scan.PopValue("list")
    if err != nil {
        return err
    }
    text, ok := token.Value.(string)
    if !ok {
        return nil
    }
    v.Present = true
    if text == "" {
        if v.Values == nil {
            v.Values = []string{}
        }
        return nil
    }
    items, err := csv.NewReader(strings.NewReader(text)).Read()
    if err != nil {
        return err
    }
    v.Values = append(v.Values, items...)
    return nil
}
