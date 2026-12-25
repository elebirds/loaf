# Consume Loaf results

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/json.md)

## Read the envelope before the task result

Finite commands with `--json` write one JSON object to stdout:

```json
{"schema_version":1,"ok":true,"data":{}}
```

`data` is command-specific. On failure, `error` carries a stable `code`,
localized `message`, and optional localized `hint` and `detail`. A failure can
still carry useful `data`; never rely on process exit alone. Absent fields are
omitted. Consumers must tolerate additional fields.

`--json` never prompts and cannot combine with `-i` / `--interactive`. Prefer
explicit queries such as `loaf machine list --json`, `loaf status --json`, and
`loaf queue list --json`; bare `loaf --json` returns offline help.

| Operation exit | Meaning |
| --- | --- |
| 0 | CLI operation succeeded, even if the observed experiment failed |
| 1 | Other operation failure, including partial queries/downloads or `SYNC_TOO_LARGE` |
| 2 | Invalid parameters or configuration (`BAD_CONFIG`) |
| 3 | Unconfirmed mutation (`SUBMISSION_UNKNOWN`, `STOP_UNCONFIRMED`, `EXEC_UNCONFIRMED`, `CLEAN_UNCONFIRMED`, `CLOUD_UNCONFIRMED`, `QUEUE_*_UNCONFIRMED`) |

### Task result fields (`View`)

Within the same local state, pass the full `data.run_id` to `status`, `logs`
or `wait` from any directory. `status ID --local` returns the original
`data.project_root`. Outside the submitting project, specify `--into DIR`
for `pull` and `wait --pull`. Run `wait --auto-stop` in the original project.

A task result includes `run_id`, `version`, `target`, `remote_dir`, `status`,
`created_at`, and nullable `exit_code`. Optional fields include `job_key`,
`name`, `tags`, `submission`, `queue_request_id`, `queue`, `phase`,
`completed_at`, `duration_millis`, `signal`, `reason`, `query_error`, `state_error`, `log`,
`log_tail`, `pull`, `auto_stop`, `stop_grace_millis`, `cleaned_at`,
`cleanup_pending`, `last_observation`, `last_query_failure`, `observed_at`, and
`query_interrupted`.

- `status`: `preparing`, `queued`, `starting`, `running`, `succeeded`, `failed`,
  `stopped`, `lost`, `cleaned`, or `unknown`.
  - `queued` includes a request still awaiting dispatch. Finite `logs` can
    report it before any workload log exists.
  - `stopped` with `reason: "MAX_RUNTIME_EXCEEDED"` means the Supervisor
    stopped the run at its remote execution limit, not that a wait expired.
  - `lost` (with `reason: "HOST_REBOOTED"`) is a confirmed terminal state set
    automatically when the remote host's `boot_id` changed.
  - `unknown` with `reason: "SUPERVISOR_LOST_CHILD_ALIVE"` means the child
    group is still alive on the same boot. Stop it before attempting cleanup.
- `submission`: `preparing`, `queued`, `uncertain`, or `submitted`. Confirmed
  acceptance survives later observation failures.
- On the original `run` response, `error.stage = "sync"` and
  `data.reason = "NOT_SUBMITTED"` mean the client sent no launch or enqueue
  request. `data.submission` remains `preparing` and `data.status` remains
  `unknown` because no remote execution was observed. Read `error.hint` for
  the fix. The reason is specific to this response. A later `PROJECT_MISMATCH`
  or a saved preparation alone carries no such guarantee.
  A receiver's `PROJECT_MISMATCH` has `error.failure_kind = "configuration"`
  even when rsync also reports a broken pipe.
- `exit_code`: `null` when no confirmed process exit exists; `0` is a real exit
  code.
- `duration_millis`: elapsed time from `created_at` to `completed_at` for
  terminal runs, or to `observed_at` otherwise. It is omitted if an endpoint
  timestamp is unknown and clamped to zero if clocks disagree. It is not
  the workload's `--max-runtime` counter.
- `log` and `log_tail`: `log` has `text`, `offset` (bytes), and `truncated`.
  Status and wait can attach a failure excerpt as `log_tail` (last 60 lines,
  at most 32 KiB). Finite `run --wait --json` puts an available `failed` or
  `lost` excerpt in `log.text` with the same cap and omits a duplicate
  `log_tail`. Use `logs` to request more.
- `pull`: inline `PullResult` populated when `run --wait ... --pull` or
  `wait ... --pull` automatically downloads outputs for a `succeeded` run.
- `auto_stop` reports shutdown for `run --auto-stop` or single-run `wait --auto-stop`
  (`target`, `method` — `"cloud_api"` or `"remote_shutdown"`, `status`, optional
  `instance_id`, `request_id`, and `error`).
- `queue`: queue request metadata (`request_id`, `target_id`, `state`,
  `sequence`, `slot_index`, `gpu_ids`, `reason_code`) for queued runs. When
  `state` is `queued`, the machine ledger derives `position` (1-based) and
  `ahead` (0-based count of queued requests before this one). They are present
  in live queue observations, including `queue list` and per-run `data.queue`
  from the runner's `show`.
- `query_error`: remote observation failed; not a training failure.
- `state_error`: local persistence failed; verified remote status/exit still
  counts.
- `last_observation`: dated locally saved fact (not live status in offline
  `--local` mode). `last_query_failure` records the most recent query failure.

For saved work, `version` retains its origin software identity. From formal
`v1.0.0`, newer formal `1.x` clients accept earlier formal `1.x` formats; see
[upgrading](upgrading.md).

Timestamps are RFC3339 with an explicit timezone. `wait_millis`, `max_runtime_millis`,
`stop_grace_millis`, `idle_shutdown_millis`, and `elapsed_millis` are
milliseconds; log offsets and file sizes are bytes. Resource prices are decimal
CNY strings (compute per whole instance/hour; storage per day). GPU memory is
per card; CLI memory floors use GiB, while platform disk-expansion flags use GB.

## Locate data for each command

| Command | Finite `data` shape |
| --- | --- |
| `run`, `status ID`, `status --job-key KEY`, `stop [ID]`, `logs` | Task `View` (finite `logs` uses `data.log`; `run --wait --pull` inlines `data.pull`; `run --auto-stop` may include `data.auto_stop`) |
| `stop ID1 ID2 …`, `stop --tag TAG` | `runs[]` rows with `run` (a `View`), `outcome` (`stopped`, `already_terminal`, or `failed`), and optional `error`; totals `selected`, `stopped`, `already_terminal`, `failed` |
| `status`, `status --local` | `runs`, `total`, `eligible`, `examined`, `matched`, `unresolved`, `state_errors`, `limit`, `truncated`, `filters` (cached terminal runs skip SSH unless `--refresh` is set; `--local` adds `source: "local"`) |
| `status ID --local`, `status --job-key KEY --local` | Task `View` plus `source: "local"`, `project_id`, `project_root`, `attempted_at`, `outputs`, `client_version`, `compatible`, `instance` or `destination`, plus `current_instance` if the alias now points to another cloud instance |
| `run --dry-run` | `run_mode`, normalized `args`, `setup_present`, `environment_keys` (names only), `shared_dirs`, `source` plan, `outputs`, `pull`, `job_key`, `max_runtime_millis` (0 means unlimited), `auto_stop`, `webhook`, and per-field `provenance` |
| `machine`, `machine list/show` | `targets` array and `project` selection |
| `machine add/use/remove` | Saved alias, project selection, or removal result |
| `machine set` | `target` and `run_mode` (`direct` or `queue`) |
| `machine ssh-config` | `content`, `written`, `targets`, optional `path` and `include_added` |
| `sync` | Flat fields: `dry_run`, `root`, effective `policy` (including `max_file_size_bytes`, `max_total_size_bytes`, `allow_large`), `selection_source`, `selected_files`, `selected_bytes`, `excluded`, optional `files` (`--dry-run`), and transfer fields (`target`, `project_id`, `remote_dir`, `changed_files`) |
| `upload` | `dry_run`, absolute `local_path`, `shared_dir`, `selected_files`, `selected_bytes`, `checksum`; optional transfer fields `target`, `project_id`, `remote_dir` (shared destination), `changed_files` |
| `outputs` | Frozen roots, entries, missing roots, and bounded inventory coverage |
| `pull [ID] [--into DIR]` | `run_id`, `target`, `destination`, `paths`, `downloaded_paths`, `missing_paths`, `policy`, optional `changed_files` |
| `pull ID1 ID2 … [--into DIR]` | `runs[].result`, optional `runs[].error`, and `selected`/`completed`/`failed`/`unexamined` counts. Each run gets its own directory under the configured parent or `--into DIR` |
| `check` | `report` with `disk_available_bytes`, optional `disk_total_bytes` and `has_autodl_tmp`, and `resources` with CPU, RAM, and `gpus[]`. Each GPU includes `process_count` when observed, including zero. Batch uses `checks[]` and counts. |
| `wait` (one selected run, including a single tag match) | Task `View` with `timed_out`, `examined` (booleans), optional `failed_fast`, `pull` and `auto_stop` |
| `wait` (multiple runs) | `runs[]` (each with available failure `log_tail` or a confirmed `pull`), `selected`/`examined`/`unexamined`/`completed`/`pending`/`interrupted`/`query_errors`/`state_errors`/`timed_out`, `failed_fast: true` if a confirmed failure ended the wait, and optional `auto_stops[]` (same fields as `View.auto_stop`) |
| `clean` | `dry_run`, `runs[]` (`run`, `path`, `eligible`, `cleaned`, `forced`, `error_code`); covers terminal runs, canceled/unstarted preparations (with `no_start_at` fence), and `--force` |
| `queue list/enable/pause/resume/reset` | `status` (`target_id`, `slots`, `gpus`, `gpus_per_slot`, `idle_shutdown_millis`, `reserved`, `queued`, `paused`, `coordinator_running`) and optional `requests[]` (`position` and `ahead` while queued; `slot_index` and `gpu_ids` when assigned) |
| `cloud search` | `plan`, `matches[]`, `offers: null`, `examined`, `complete`, `observed_at`, optional `scan_offset`/`next_offset`/`has_more`; optional `rejected_summary` (reason → count) and, with `--show-rejected`, `rejected` (offer ID → reason array) |
| `cloud catalog gpu/region/image` | Account/product, canonical `items`, `examined`/`complete` coverage, and `observed_at` |
| `cloud profile list/show/save/remove` | Profile names/scopes and merged `plan` with field sources |
| `cloud acquire --dry-run` | Local account/target/`plan`, field sources, pending live checks, and optional pending clone inheritance |
| `cloud acquire/bind` | Stage-dependent plan, receipt or `CloudBinding`; known request/instance IDs survive failure |
| `cloud list` | `account`, `product`, `instances[]` (each an instance object), `examined`, `complete` |
| `cloud info` | One instance object |
| `cloud requests [ID]` | `requests[]` or a single receipt |
| `cloud start/stop/release/reconcile` | Instance reference or receipt fields, including `run_id` for power by run and optional `operation_id` for Colab `v1beta` LROs |
| `cloud keepalive` | `instance`, `pings`, `elapsed_ms`, `reason`, optional `last` keep-alive result (with `kernels`), and optional `release_receipt` |
| `cloud restart` | `instance`, `restart`, `status` and a submitted `request_id` |
| `cloud resize` | `instance`, `disk` and `status`, with `request_id` when submitted |
| `cloud account/login/logout/credentials` | Account/login result or connection info (`credentials` redacts SSH `password` or Colab `proxy_token` unless `--show-password` / `--show-token`) |
| `version`, `--version` | Build, format, platform, Go version, revision, and nullable `modified` state |

Lists preserve partial success. In `status`, `limit` bounds eligible entries
examined, not matches; unresolved rows stay visible. For `OUTPUT_MISSING`,
inspect `downloaded_paths` and `missing_paths`. `changed_files` is omitted when
transfer completion is unverified. An upload preview omits all transfer fields.
`wait --fail-fast` retains the full selection, including pending rows. It
reports a workload outcome; exit 0 with `failed_fast: true` is valid.

### Cloud query and binding fields

- Search omits empty rejection maps. A single offer can count under several
  reasons in `rejected_summary`. Use `matches` for offers that passed the plan.
- Instance objects contain `instance` (`provider`, `product`, `account`, `id`),
  `status`, `native_status`, `observed_at`, and optional `aliases`, `name`,
  `region`, `clone_data_status`, `gpu_model` (string), `gpu_count` (integer),
  `hourly_price` (e.g. `{"amount":"2.50","currency":"CNY"}`), `pay_mode` (string),
  `no_gpu: true` when the provider reports maintenance boot, and Colab runtime
  metadata (`accelerator_variant`, `machine_shape`, `proxy_url`,
  `proxy_expires_at`, and `kernels` with `count`/`busy_count`/`connections`/`last_activity`). Missing GPU or
  billing fields are not zeros.
- `CloudBinding` contains `target`, `instance` (same reference object), and
  `status`; optional fields are `remote_base`, `clone_data_status`, `request`
  (receipt), `observation` (search result), `source_release` (receipt), and
  `ssh_key_authorized: true` when the default local public key is in place.

Standard instances may include `start_mode`, `idle_gpus`, `total_gpus`,
`data_disk_gb`, `paid_data_disk_gb`, `expandable_data_disk_gb` and
`storage_daily_price`. Zero idle cards differs from unknown availability.
`release_at` and `rent_deadline` are RFC 3339 timestamps. Check
`release_estimated`, `release_soon` (within 3 days) and `retiring_soon`
(within 7 days). A missing price does not imply free storage.

For Standard instances, `shutdown_known: true` without `shutdown_at` means no timer is set. Missing `shutdown_known` means unknown. `shutdown_remaining_seconds` and `estimated_compute_cost` are optional. The estimate excludes storage.

Timer edits via `cloud stop` return `operation: "schedule"` and `shutdown` with optional `previous_at`, `at` or `cancel`. A `run` preview or `acquire`/`start` plan uses `shutdown.after` or `shutdown.at` for intent. The live result's `shutdown` has a separate `status` and, when submitted, `request_id`. It is independent of `auto_stop`. `EARLIER_SHUTDOWN` preserves an existing earlier timer. An unverified timer can leave a direct run at `submission: "preparing"` without a launch attempt.

`cloud acquire` reports a single `plan.wait_timeout` for stock polling.
`"0s"` means one attempt, a positive duration sets a deadline, and
`"forever"` means no stock deadline. A provider error can still end the command.

`acquire` uses `plan.data_disk_gb` for the requested total. For `resize --restart` read the resize `status` separately from `restart.status` and `restart.request_id`. `restart.restart_hourly_price` gives the restart rate. Timers and restarts have their own receipts. Reconcile an unconfirmed step with its own ID via `cloud reconcile`. Avoid replaying the parent command.

`resize` reports `disk.current_gb`, `target_gb`, `free_gb`, `max_increase_gb`,
`storage_daily_price`, optional `current_storage_daily_price` and
`restart_required`. `quoted` is read-only. `completed` confirms the configured
capacity, including an already satisfied target. On `accepted` or `uncertain`,
reconcile the request before another change. Watch for `PRICE_LIMIT_EXCEEDED`,
`DISK_SIZE_UNAVAILABLE` and `INSTANCE_CHANGED`. Power by run can refuse
shutdown with `RUN_NOT_ELIGIBLE`, `RUN_BOOT_CHANGED`, `MACHINE_NOT_IDLE`
or `SHUTDOWN_UNVERIFIED`. Never fall back to stopping the alias automatically.

## Common error codes

- **Input / config (exit 2):** `BAD_CONFIG` (with `reason`, `argument`,
  `help_command`, optional `location` and `issues[]`).
- **Sync / job keys (exit 1):** `SYNC_TOO_LARGE` (error `detail` lists the
  top-5 largest files against the 50 MiB/file and 200 MiB total limits),
  `JOB_KEY_EXISTS` (`error.existing_run_id` and the original run in `data`),
  `JOB_KEY_NOT_FOUND`,
  `OUTPUT_MISSING`, `RUN_CLEANED`, `RUN_NOT_FOUND`, `QUERY_PARTIAL`,
  `WAIT_TIMEOUT`, `CHECK_PARTIAL`, `EXEC_FAILED`.
- **Skipped automatic cloud shutdown (exit 1).** `QUEUE_NOT_IDLE`,
  `QUEUE_STATUS_UNAVAILABLE`, `MACHINE_NOT_IDLE` or `SHUTDOWN_UNVERIFIED`.
  Inspect `data.auto_stop` for `run` and single-run `wait`, or `data.auto_stops[]` for a batch.
  A `skipped` status retains the reason in `error` and preserves run and pull results.
- **Cloud (exit 1):** `NO_STOCK`, `NO_MATCH`, `PRICE_UNVERIFIABLE`,
  `CLOUD_AUTH_REQUIRED`, `AUTH_CHALLENGE_REQUIRED`,
  `CLOUD_ACCOUNT_RESTRICTED`, `CLOUD_QUOTA_EXCEEDED`,
  `CLOUD_TOO_MANY_INSTANCES`, `CLOUD_PRECONDITION_FAILED`,
  `CLOUD_QUOTA_PROJECT_DENIED`, `CLONE_FAILED`,
  `CLONE_SOURCE_NOT_STOPPED`, `UNSUPPORTED_CAPABILITY`.
- **Unconfirmed mutations (exit 3):** `SUBMISSION_UNKNOWN`, `STOP_UNCONFIRMED`,
  `EXEC_UNCONFIRMED`, `CLEAN_UNCONFIRMED`, `CLOUD_UNCONFIRMED`,
  `QUEUE_*_UNCONFIRMED`. Never auto-replay; observe or reconcile the original ID.
  When a pending cloud receipt blocks the operation, use the optional
  `error.blocking_request_id` to find that receipt.

## Structured help and input errors

```bash
loaf help run --json
```

`data.help` contains the same text as terminal help, including grouped cloud
commands. Structured fields include `command`,
`arguments`, `flags` (`name`, `type`, `description`, `required`, `repeatable`,
`variadic`, `list_format`, `default`, `configurable`, `config_key`, `group`,
`enum`, `requires`, `conflicts_with`, `exactly_one_of`, `applicable_when`),
`commands`, and `examples` (argv arrays starting with `loaf`).

Input errors include optional `error.reason`, `error.argument`,
`error.help_command` (argv), `error.location` (`file`, `field`, 1-based
`line`/`column`), and `error.issues[]` (`argument`/`reason` pairs for multiple
local omissions). `VERSION_MISMATCH` includes `expected_version` and
`actual_version`.

## Use suggested `next_actions` argv safely

Optional `next_actions[]` entries carry `kind`, `command` (argv array starting
with `loaf`), and `requires_confirmation`. Pass `command` directly as argv—do
not split display text on spaces. Add Loaf flags such as `--json` before `--`.
Suggestions never include credentials, private environment values, or `--yes`,
and `requires_confirmation: false` does not grant authorization for paid or
destructive actions.

Examples:
- When the local alias defaults to direct runs, a successful `queue enable`
  suggests `set_queue_default` with `requires_confirmation: true`. The command
  changes the default for all local projects using that alias.
- `run` / single-run `status`: suggests `wait` (queued), `status` + `logs -f`
  (running), `pull` (succeeded), `logs` (failed/stopped/lost), or `status ID --local`
  (saved direct preparation, kind `status`). A duplicate job key or an
  unconfirmed submission points to `status ID` for the original run.
  Reclaimed runs omit data actions.
- With `NOT_SUBMITTED`, direct runs omit follow-up commands. Queued runs
  offer `cancel_preparation` (`loaf stop ID`, `requires_confirmation: true`)
  to abandon the preparation in its original project.
- Eligible finished cloud runs may suggest `stop_instance` with explicit confirmation.
- Standard `cloud start` returning `NO_STOCK` suggests `wait_gpu` first.
  Alias-based recovery also offers `start_no_gpu`
  (`["loaf","cloud","start","<id>","--no-gpu"]`) and, for bound cloud aliases,
  `clone_replace` (`["loaf","cloud","acquire","<alias>","--clone-from","<alias>","--replace"]`).
- `cloud acquire` readiness failure: suggests `resume_binding`
  (`["loaf","cloud","bind","--request","<request-id>"]`) instead of buying
  another instance.

## Follow cloud operations and stderr progress

Cloud envelopes optionally add `context` (`operation`, `account`, `product`,
`target`, `mode`, `stage`, `request_id`, `instance_id`).

Default `--json` suppresses progress output. Pass `--progress=json --json` on
`cloud acquire|start|stop|bind` for versioned NDJSON progress events on
**stderr** (`schema_version: 1`, `type: "progress"`, `operation`, `stage`, plus
`request_id`, `instance`, `observation`, `plan`, `poll_count`,
`allocation_attempts`, `probe_attempts`, `elapsed_ms`, `next_check_at`,
`failure_kind`, `failure_reason`, `code`). Always read the single **stdout**
envelope for completion or error.

`cloud start` reports `stage: "waiting_gpu"`, `required_gpus` and optional
`idle_gpus` during stock waiting. `--wait` starts after acceptance.

## Consume NDJSON streams one line at a time

| Command | NDJSON `data` |
| --- | --- |
| `logs ID -f --json` | `type: "chunk"` / `"end"` / `"error"`, task `View` in `run`, bounded log chunk in `run.log` (`text`, `offset`, `truncated`) |
| `exec --json -- PROGRAM` | Chunks carry `type`, `stream` (`stdout`/`stderr`), `offset`, `encoding` (`utf-8`/`base64`), `data`; final `end`/`error` carries `target` and exit result (or just `type: "error"` on pre-execution failure) |
| `cloud search --watch 10m --json` | `change` with an `observation`, `heartbeat`, then `end` with the last observation or `error` |

Each line uses the same versioned envelope. An early error can be the only line.
EOF without a final `end` event does not prove completion—query `loaf status ID`
to confirm. `ssh` and `forward` reject `--json`.

Log chunks are bounded to 256 KiB; `offset` counts source bytes. `exec` chunks
are bounded to 32 KiB with independent stdout/stderr byte offsets; decode
`base64` when indicated.

## Complete example results

These fictional IDs, paths, and build versions illustrate complete public task
results verified by contract tests:

- [Successful experiment](../examples/succeeded.json): operation exit 0.
- [Failed experiment, successful query](../examples/training-failed.json): operation exit 0, training exit 7.
- [Accepted task, observation failure](../examples/accepted-unreachable.json): operation exit 1; keep the ID.
- [Partial history](../examples/partial-history.json): operation exit 1; keep both rows.
- [Verified result, local save failure](../examples/state-error.json): operation exit 2; keep the verified outcome.
