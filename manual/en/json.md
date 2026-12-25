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

Branch on `error.code` and `error.stage`. Messages, hints and details may be localized. Allow extra fields and missing optional values. Treat `next_actions[].command` as argv. Check `requires_confirmation` and authority before acting. Suggestions never grant permission.

## Run identity and outcome

`run`, `wait ID`, `status ID`, `status --job-key KEY`, finite `logs ID` and `stop ID` return a single run in `data`. Submit first if the host needs an ID immediately. `run --wait` and `run --pull` return one final response.

| Field | How to use it |
| --- | --- |
| `run_id`, `target`, `remote_dir`, `version`, optional `job_key` | Save the full ID. The recorded location follows the original machine. |
| `submission` | `preparing` is provisional. `not_submitted` records a failed sync before submission. `uncertain` needs reconciliation. `queued` confirms admission and `submitted` confirms launch acceptance. |
| `status` | `queued`, `starting`, `running` or an intermediate phase can still change. Terminal results include `succeeded`, `failed`, `stopped` and `lost`. `unknown` alone says nothing about whether execution started. |
| `reason`, `phase`, `exit_code`, `signal` | Inspect failures and stops. `exit_code` can be null. `NOT_SUBMITTED` plus a successful local save allows explicit key reuse. |
| `created_at`, `observed_at`, `completed_at`, `duration_millis` | Distinguish saved observations from current state. |
| `query_error`, `last_query_failure`, `state_error` | Current observation error, previous query failure or local write failure. Preserve verified facts. |
| `timed_out` | Only the observer reached its deadline. Resume the same ID. |
| `log`, `log_tail` | Finite log chunk or available failure tail (up to 60 lines and 32 KiB). History omits logs. |
| `pull`, `auto_stop`, `shutdown` | Separate download, conditional shutdown and provider timer results. Inspect each requested effect. |
| `cleaned_at`, `cleanup_pending` | Remote payload availability can change independently of the outcome. |

A resumed wait can include `--timeout`, `--pull`, `--into` and `--json` in its suggested command. Reuse the same working directory for relative destinations. A failed download after success suggests only `pull`. Recheck shutdown authority separately.

[Success](../examples/succeeded.json) · [Workload exit 7](../examples/training-failed.json) · [Unreachable after acceptance](../examples/accepted-unreachable.json) · [Local write error](../examples/state-error.json) · [History](../examples/local-history.json)

## Other finite results

| Command | Selected fields in `data` |
| --- | --- |
| `status` | `source=local`, `runs[]`, `total`, `limit`, `truncated`. Admission without a later observation can show `submission=queued` with `status=unknown`. |
| `status ID --local` | Run plus `project_root`, `project_id`, `outputs`, `client_version`, `compatible` and saved destination or instance. |
| `queue` | Machine alias `target`, `status` with capacity and counts, optional `has_more` and `requests[]`. Each row includes `run_id`, `project_id`, `state`, `priority` and `sequence`. `project_name` and `job_key` come from matching local runs. `position` is for waiting work, `slot_index` and `gpu_ids` for allocations. |
| `run --dry-run` | `target`, `args`, `source.files` (count), `source.bytes`, `outputs`, `wait` and optional settings including `environment_keys`. |
| `sync`, `upload` | `selected_files`, `selected_bytes`, optional `changed_files`. Sync preview includes `files`. Upload names `local_path` and `shared_dir`. |
| `pull ID` | `destination`, `paths`, `downloaded_paths`, `missing_paths`, optional `changed_files`. Automatic downloads nest these under `pull`. |
| `clean` | `dry_run`, `runs[]` with `run`, `path`, `eligible`, `cleaned` and optional `forced` or `error_code`. |
| `machine`, `check` | Saved `targets` and project selection, or `report` with tool, disk and resource readings. |

## Streams and cloud results

Read one versioned object per line through `end` or `error`. EOF alone cannot confirm completion. Native `ssh` and `forward` reject JSON.

- `exec --json` emits `chunk` records with `stream`, byte `offset`, `encoding` (`utf-8` or `base64`) and `data`. Track stdout and stderr separately.
- `logs ID -f --json` puts chunks in `data.run.log` with byte offsets and truncation information.
- `cloud search --watch 10m --json` emits `change` with `observation` or `heartbeat`. Finite search returns `matches` and optional `rejected_summary` and `rejected`.

Cloud operations can include top-level `context` with account, product, stage, request and instance IDs. `--progress=json --json` on acquire, bind, start or stop sends progress to **stderr**. Use the final stdout result for decisions.

`cloud list` returns `instances[]` and `complete`. `cloud info` returns an instance with `instance.id`, `status` and optional prices, capacity and deadlines. Missing price, stock or `shutdown_known` means unknown. Binding can return `target`, `instance`, `request` and `ssh_key_authorized`. Check a resize's `disk` and `status` separately from `restart.status`. Keep each request ID, including a timer's `shutdown.request_id`. See [Cloud](cloud.md).
