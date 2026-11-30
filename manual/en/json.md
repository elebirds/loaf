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

A task result includes `run_id`, `version`, `target`, `remote_dir`, `status`,
`created_at`, and nullable `exit_code`. Optional fields include `job_key`,
`name`, `tags`, `submission`, `queue_request_id`, `queue`, `phase`,
`completed_at`, `signal`, `reason`, `query_error`, `state_error`, `log`,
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
- `submission`: `preparing`, `queued`, `uncertain`, or `submitted`. Confirmed
  acceptance survives later observation failures.
- `exit_code`: `null` when no confirmed process exit exists; `0` is a real exit
  code.
- `log_tail`: automatically populated with up to the last 60 lines (<= 32 KiB)
  when `status` is `failed` or `lost` in `status <id>`, `wait`, and `run --wait`.
- `pull`: inline `PullResult` populated when `run --wait ... --pull` or
  `wait ... --pull` automatically downloads outputs for a `succeeded` run.
- `auto_stop`: populated when `run --auto-stop` reports post-run shutdown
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
| `run`, `status ID`, `stop`, `logs` | Task `View` (finite `logs` uses `data.log`; failures inline `data.log_tail`; `run --wait --pull` inlines `data.pull`; `run --auto-stop` includes `data.auto_stop`) |
| `status`, `status --local` | `runs`, `total`, `eligible`, `examined`, `matched`, `unresolved`, `state_errors`, `limit`, `truncated`, `filters` (cached terminal runs skip SSH unless `--refresh` is set; `--local` adds `source: "local"`) |
| `inspect ID`, `inspect --job-key KEY`, `status ID --local` | Task `View` plus `source: "local"`, `project_id`, `project_root`, `attempted_at`, `outputs`, `client_version`, `compatible`, `instance` or `destination` |
| `run --dry-run` | `run_mode`, normalized `args`, `setup_present`, `environment_keys` (names only), `shared_dirs`, `source` plan, `outputs`, `pull`, `job_key`, `max_runtime_millis` (0 means unlimited), `auto_stop`, `webhook`, and per-field `provenance` |
| `machine`, `machine list/show` | `targets` array and `project` selection |
| `machine add/use/remove` | Saved alias, project selection, or removal result |
| `machine set` | `target` and `run_mode` (`direct` or `queue`) |
| `machine ssh-config` | `content`, `written`, `targets`, optional `path` and `include_added` |
| `sync` | Flat fields: `dry_run`, `root`, effective `policy` (including `max_file_size_bytes`, `max_total_size_bytes`, `allow_large`), `selection_source`, `selected_files`, `selected_bytes`, `excluded`, optional `files` (`--dry-run`), and transfer fields (`target`, `project_id`, `remote_dir`, `changed_files`) |
| `outputs` | Frozen roots, entries, missing roots, and bounded inventory coverage |
| `pull` | `run_id`, `target`, `destination`, `paths`, `downloaded_paths`, `missing_paths`, `policy`, optional `changed_files` |
| Batch `pull` | `runs[].result`, optional `runs[].error`, and `selected`/`completed`/`failed`/`unexamined` counts |
| `check` | Single target report including optional `health` (`remote_dir`, `free_disk_gb`, `total_disk_gb`, `has_autodl_tmp`, `gpus[]`); batch uses `checks[]` + counts |
| `wait` | `runs[]` (each with inline `log_tail` on failure and `pull` when `--pull` succeeded), optional `auto_stops[]` (`target`, `method`, `status`, `instance_id`, `request_id`, `error`), plus `selected`/`examined`/`unexamined`/`completed`/`pending`/`interrupted`/`query_errors`/`state_errors`/`timed_out` |
| `clean` | `dry_run`, `runs[]` (`run`, `path`, `eligible`, `cleaned`, `forced`, `error_code`); covers terminal runs, canceled/unstarted preparations (with `no_start_at` fence), and `--force` |
| `queue list/enable/pause/resume/reset` | `status` (`target_id`, `slots`, `gpus`, `gpus_per_slot`, `idle_shutdown_millis`, `reserved`, `queued`, `paused`, `coordinator_running`) and optional `requests[]` (`position` and `ahead` while queued; `slot_index` and `gpu_ids` when assigned) |
| `cloud search` | Frozen `plan` (with `requirements.pool` tiers), `matches`, `rejected`, `observed_at`, and pagination coverage |
| `cloud catalog gpu/region/image` | Account/product, canonical `items`, `examined`/`complete` coverage, and `observed_at` |
| `cloud profile list/show/save/remove` | Profile names/scopes and merged `plan` with field sources |
| `cloud acquire --dry-run` | Local account/target/`plan`, field sources, pending live checks, and optional pending clone inheritance |
| `cloud acquire/bind` | Stage-dependent plan/receipt/binding (including `remote_base`, `clone_data_status`, and `source_release` when `--release-source` was used), retaining known request/instance IDs on failure |
| `cloud list/info/requests` | Bounded instance page, single instance, receipt list, or single receipt |
| `cloud start/stop/release/reconcile` | Saved resource identity and durable `receipt` |
| `cloud account/login/logout/credentials` | Account/login result or connection info (`credentials` redacts passwords unless `--show-password`) |
| `version`, `--version` | Build, format, platform, Go version, revision, and nullable `modified` state |

Lists preserve partial success. In `status`, `limit` bounds eligible entries
examined, not matches; unresolved rows stay visible. For `OUTPUT_MISSING`,
inspect `downloaded_paths` and `missing_paths`. `changed_files` is omitted when
transfer completion is unverified.

## Common error codes

- **Input / config (exit 2):** `BAD_CONFIG` (with `reason`, `argument`,
  `help_command`, optional `location` and `issues[]`).
- **Sync / job keys (exit 1):** `SYNC_TOO_LARGE` (error `detail` lists the
  top-5 largest files against the 50 MiB/file and 200 MiB total limits),
  `JOB_KEY_EXISTS` (includes existing `data` run view), `JOB_KEY_NOT_FOUND`,
  `OUTPUT_MISSING`, `RUN_CLEANED`, `RUN_NOT_FOUND`, `QUERY_PARTIAL`,
  `WAIT_TIMEOUT`, `CHECK_PARTIAL`, `EXEC_FAILED`.
- **Cloud batch shutdown skipped (exit 1):** `QUEUE_NOT_IDLE` or
  `QUEUE_STATUS_UNAVAILABLE`. Inspect `data.auto_stops[]`
  (`status: "skipped"`), then use the returned run and pull results as usual.
- **Cloud (exit 1):** `NO_STOCK`, `NO_MATCH`, `PRICE_UNVERIFIABLE`,
  `CLOUD_AUTH_REQUIRED`, `AUTH_CHALLENGE_REQUIRED`, `CLONE_FAILED`,
  `CLONE_SOURCE_NOT_STOPPED`, `UNSUPPORTED_CAPABILITY`.
- **Unconfirmed mutations (exit 3):** `SUBMISSION_UNKNOWN`, `STOP_UNCONFIRMED`,
  `EXEC_UNCONFIRMED`, `CLEAN_UNCONFIRMED`, `CLOUD_UNCONFIRMED`,
  `QUEUE_*_UNCONFIRMED`. Never auto-replay; observe or reconcile the original ID.

## Structured help and input errors

```bash
loaf help run --json
```

`data.help` is human-readable text; structured fields include `command`,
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
- `run` / single-run `status`: suggests `wait` (queued), `status` + `logs -f`
  (running), `pull` (succeeded), `logs` (failed/stopped/lost), or `inspect`
  (preparing). Reclaimed runs omit data actions.
- `cloud start` returning `NO_STOCK`: suggests `start_no_gpu`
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

## Consume NDJSON streams one line at a time

| Command | NDJSON `data` |
| --- | --- |
| `logs ID -f --json` | `type: "chunk"` / `"end"` / `"error"`, task `View` in `run`, bounded log chunk in `run.log` (`text`, `offset`, `truncated`) |
| `exec --json -- PROGRAM` | Chunks carry `type`, `stream` (`stdout`/`stderr`), `offset`, `encoding` (`utf-8`/`base64`), `data`; final `end`/`error` carries `target` and exit result (or just `type: "error"` on pre-execution failure) |
| `cloud watch --wait 10m --json` | Change/heartbeat observations and a final `end` or `error` |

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
