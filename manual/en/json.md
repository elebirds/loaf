# Read Loaf results

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/json.md)

Use `loaf help run --json` to discover the installed flags, types and examples. `--json` disables prompts and conflicts with `-i`. A finite command writes one object to stdout.

```json
{"schema_version":1,"ok":true,"data":{}}
```

**Read `data` even on failure.** Exit 0 and `ok=true` describe the CLI operation. A successful observation can report a failed program. Conversely, a failed download can report a successful program.

| Exit | Meaning |
| --- | --- |
| 0 | The operation succeeded. Inspect `data.status` for the run outcome. |
| 1 | An operation failed or returned partial results. |
| 2 | Input or configuration error. Inspect `error.argument`, `reason`, `location`, `issues` and `help_command` when present. |
| 3 | A mutation is unconfirmed. Keep the original ID and [resolve it](troubleshooting.md) before any further action. |

Branch on `error.code` and `error.stage`. Messages, hints and details may be localized. Allow extra fields and missing optional values. Pass `next_actions[].command` directly as argv, including the leading `loaf`. Check `requires_confirmation` and authority before acting. Suggestions never grant permission.

Local database contention, confirmed lack of space and timeouts return `STATE_BUSY`, `STATE_FULL` and `STATE_TIMEOUT` respectively. For `STATE_IO` check free space and write permissions on the database and its directory. SQLite can require WAL and SHM files even for a query.

Cloud operations can retain their own error code when a receipt write fails. Check `error.reason` for `local_state_busy`, `local_state_full`, `local_state_timeout`, `local_state_io` or `local_state_readonly`. Preserve any confirmed outcome and [recover by ID](cloud.md#recover-the-same-request).

For `error.reason=local_schema_mismatch`, `error.location.file` identifies the local database. `actual_version` and `expected_version` are schema numbers encoded as strings. Follow the [upgrade instructions](upgrading.md) before resetting local history.

For [`PROJECT_MISMATCH`](troubleshooting.md#project_mismatch), check `data.reason` and `data.submission` too. Only the submitting process can confirm `NOT_SUBMITTED`. An observation error cannot establish that a retry is safe.

## Build a command from help

In `loaf help run --json`, read `data.arguments` and `data.flags`. For each flag check `type`, `repeatable` and any `list_format`, `requires` and `conflicts_with`. `default` is built in. `config_key` identifies a setting that can change it. Use `data.examples` as argv arrays, preserving argument boundaries. For the actual project, preview with `loaf run --dry-run --json -- python3 train.py`.

## Run identity and outcome

`run`, `wait ID`, `status ID`, `status --job-key KEY`, finite `logs ID` and `stop ID` return a single run in `data`. Submit first if the host needs an ID immediately. `run --wait` and `run --pull` return one final response.

| Field | How to use it |
| --- | --- |
| `run_id`, `target`, `remote_dir`, `version`, optional `job_key` | Save the full ID. The recorded location follows the original machine. |
| `work_dir` | Planned absolute path of the private run copy, outside the editable project at `remote_dir`. Read this field directly. Omitted in history, during or after cleanup and for unknown layouts. Its presence does not confirm execution or file availability. |
| `submission` | `preparing` is provisional. `not_submitted` records a failed sync before submission. `uncertain` needs reconciliation. `queued` confirms admission and `submitted` confirms launch acceptance. |
| `status` | `queued`, `starting`, `running` or an intermediate phase can still change. Terminal results include `succeeded`, `failed`, `stopped` and `lost`. `unknown` alone says nothing about whether execution started. |
| `queue` | When present, `queue.state` describes admission and dispatch. A reserved slot alone cannot confirm program start. |
| `reason`, `phase`, `exit_code`, `signal` | Inspect failures and stops. `exit_code` can be null. `NOT_SUBMITTED` plus a successful local save allows explicit key reuse. |
| `created_at`, `observed_at`, `completed_at`, `duration_millis` | Distinguish saved observations from current state. |
| `query_error`, `last_query_failure`, `state_error` | Current observation error, previous query failure or local write failure. Preserve verified facts. |
| `timed_out` | Only the observer reached its deadline. Resume the same ID. |
| `log`, `log_tail` | Finite log chunk or failure summary (up to 60 lines and 32 KiB). `logs ID -n 0` returns no log text. Short reads preserve the cached summary. History omits logs. |
| `pull`, `auto_stop`, `shutdown` | Separate download, conditional shutdown and provider timer results. Inspect each requested effect. |
| `cleaned_at`, `cleanup_pending` | Remote payload availability can change independently of the outcome. |

Save the command yourself if needed. A run receipt has no `command`, `metadata` or `run_mode`. The preview includes `args` and lists environment names only. With `--on-run ID`, the offline preview includes `on_run` and the original target label. The live submission verifies the saved binding.

For `run --pull` and `wait ID --pull`, read `data.pull.destination`. For `pull ID`, read `data.destination`. On `OUTPUT_MISSING` compare `downloaded_paths` and `missing_paths` at the same level. A missing `changed_files` means there is no confirmed change count. Zero means no changes.

A resumed wait can include `--timeout`, `--pull`, `--into` and `--json` in its suggested command. Reuse the same working directory for relative destinations. A failed download after success suggests only `pull`. Recheck shutdown authority separately.

[Success](../examples/succeeded.json) · [Workload exit 7](../examples/training-failed.json) · [Unreachable after acceptance](../examples/accepted-unreachable.json) · [Local write error](../examples/state-error.json) · [History](../examples/local-history.json)

## Other finite results

| Command | Selected fields in `data` |
| --- | --- |
| `status` | `source=local`, `runs[]`, `total`, `limit`, `truncated`. Admission without a later observation can show `submission=queued` with `status=unknown`. |
| `status ID --local` | Run plus `project_root`, `project_id`, `outputs`, `client_version`, `compatible` and saved destination or instance. |
| `queue` | Machine alias `target`, `status` object with `slots`, `reserved`, `queued`, `paused`, `coordinator_running` and optional `gpus`, `gpus_per_slot` and `idle_shutdown_millis`, optional `has_more` and `requests[]`. Each row includes `run_id`, `project_id`, `state`, `priority` and `sequence`. `project_name` and `job_key` come from matching local runs. `position` is for waiting work, `slot_index` and `gpu_ids` for allocations. |
| `run --dry-run` | `target`, `args`, `source.files` (count), `source.bytes`, `outputs`, `wait` and optional settings including `environment_keys`. Only an explicit `--push` sets `push=true`. |
| `push` | `selected_files`, `selected_bytes`, and on success `remote_dir` and `changed_files`. The count covers transfer to the cache or shared directory. A refresh can overwrite remote edits even when the count is zero. The source preview includes `selection_source`, `policy`, `excluded[]` and `files[]`. For sources, `remote_dir` identifies the editable project. For data uploads it identifies the destination shared directory and the response includes `local_path` and `shared_dir`. |
| `path ID RELATIVE_PATH` | `run_id` and the checked absolute remote `path` on success. Missing files return `OUTPUT_MISSING`. |
| `pull ID` | `destination`, `paths`, `downloaded_paths`, `missing_paths`, optional `changed_files`. Automatic downloads nest these under `pull`. |
| `clean` | `dry_run`, `runs[]` with `run`, `path`, `eligible`, `cleaned` and optional `error_code`. Only a confirmed remote cleanup sets `cleaned=true`. |
| `machine` | Saved `targets` and `project` selection. `machine ssh-config` returns `content` and `written`. |
| `check` | `report.remote_tools`, `report.disk_available_bytes` and `report.resources`. Missing `gpus[].process_count` means unknown. An observed zero means no processes were reported. |

## Read a stream

Read one versioned object per line and inspect `data.type` through `end` or `error`. A failure can be the only line. EOF alone cannot confirm completion. Native `ssh` and `forward` reject JSON.

- `exec --json` emits `chunk` records with `stream`, byte `offset`, `encoding` (`utf-8` or `base64`) and `data`. Each chunk carries up to 32 KiB of original bytes. Count decoded bytes separately for stdout and stderr. A rejected project directory ends with `status=not_started` and no `exit_code`.
- `exec --workdir-of ID --json -- COMMAND` uses the same stream. If the runner rejects entry, the final error reports `status=not_started`. For `OUTPUT_UNCONFIRMED`, check `loaf status ID` before trying to enter again. An SSH exit of 255 leaves execution unconfirmed. Check for effects before retrying.
- `logs ID -f --json` puts chunks of up to 256 KiB in `data.run.log` with byte offsets and truncation information.
- `cloud search --watch 10m --json` emits `change` with `observation` or `heartbeat`. Finite search returns `matches` and optional `rejected_summary` and `rejected`.

## Cloud results

Cloud operations can include top-level `context` with account, product, stage, request and instance IDs. `--progress=json --json` on acquire, bind, start or stop sends progress to **stderr**. Use the final stdout result for decisions.

Use `error.code` and `next_actions` for recovery. For AutoDL, `error.provider_code`, `error.provider_message` and `error.http_status` report the original code, message and HTTP status when available. Numeric codes are reported as exact strings. Without a platform code, `error.provider_code` can contain a Loaf classification such as `TRANSPORT`.

`cloud requests ID --json` returns the last attempt’s provider fields under `data`. If inventory or pricing fails before the first order attempt, the receipt keeps that error with `status=not_created` and `attempts=0`. A later poll cannot replace a recorded order response. Messages are unredacted and may contain sensitive text. Review them before sharing. Loaf omits response bodies and headers and keeps these diagnostics out of webhooks.

| Command | Where to look in `data` |
| --- | --- |
| `cloud search` | `matches[]`, `examined` and `complete` describe coverage. One offer can count under several reasons in `rejected_summary`. Use `--show-rejected` for `rejected` by offer ID. |
| `cloud list`, `cloud info` | List returns `instances[]` and `complete`. Info returns one object with `instance.id`, `status` and `observed_at`. Check `idle_gpus`, `hourly_price` and `storage_daily_price` when available. |
| `cloud acquire --dry-run` | `plan`, `sources` and `pending_checks`. A preview cannot confirm stock or price. |
| `cloud acquire`, `cloud bind` | On binding, check `target`, `instance.id`, `status` and optional `request`, `ssh_key_authorized` and `source_release`. Earlier failures may return a receipt directly. |
| `cloud requests [ID]` | `requests[]` or a single receipt. Save `request_id`, `operation`, `status` and any `instance.id` or `operation_id` for [recovery](cloud.md#recover-the-same-request). |
| `cloud resize` | `disk.current_gb`, `disk.target_gb`, `disk.storage_daily_price` and `disk.restart_required`. Check the expansion's `status` separately from `restart.status`. |
| `cloud keepalive` | `pings`, `elapsed_ms`, `reason` and optional `last` and `release_receipt`. |

Missing stock or price means unknown. AutoDL compute prices are decimal CNY amounts for the whole instance per hour. Storage is quoted per day. In `cloud info`, `shutdown_known=true` without `shutdown_at` means no timer. An absent `shutdown_known` leaves the timer unknown. Save the schedule's `shutdown.request_id` separately from the creation or start receipt.
