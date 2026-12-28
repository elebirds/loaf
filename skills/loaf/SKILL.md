---
name: loaf
description: Run local code on an SSH machine with Loaf, share a GPU, observe a saved run or collect its outputs.
---

# Loaf runs

Check `loaf help run --json` against the installed client. If it lists `--queue` or a duration for `--wait`, use that installation's bundled Skill and manuals. On v0.2.1 plain runs default to direct execution and `--pull` requires a positive wait. Put Loaf flags before `--` and pass the program and each argument separately. Use `--json` for automation. Never supply credentials in argv.

## Choose the shortest path

For a new machine, save a working SSH destination with `loaf machine add gpu --ssh lab-gpu`. For a rental see the [Cloud Skill](../loaf-cloud/SKILL.md). To share one card across projects, enable `loaf queue enable --target gpu` once with the owner's agreement.

- Inspect the machine with `loaf check --target gpu --json`. For an immediate command use `loaf exec --target gpu --json -- nvidia-smi`. Exec streams NDJSON and skips sync, queue and project environment. It starts in the remote home until the first source push for this checkout on that machine. Pass `--cwd ''` for home.
- For remote debugging, use `loaf push --target gpu --json` and open `data.remote_dir` or use `loaf ssh --target gpu`. A push overwrites matching files and keeps remote-only files. Only use `run --push` when the caller wants this refresh before submission. Both forms run a private copy of selected local sources. Preserve edits from the editable directory with Git or `scp`.
- Run local code with `loaf run --target gpu --pull --json -- python3 train.py`. This syncs, waits and retrieves `outputs/` on success. The project can supply `run.command` and `outputs.paths`. Use `loaf push --dry-run --json` for local selection only. After a source push, compare a remote edit with `loaf exec --target gpu -- diff -u train.py - < train.py` from the project root. Diff exits 1 for differences.
- For a long run, submit once with `loaf run --target gpu --job-key KEY --json -- python3 train.py`. Choose a nonsecret key unique to this job in this project. An enabled queue applies automatically. On a shared GPU, add `--priority 0` before `--` to require the queue. Never fall back to `--direct` on that GPU.

Put environment setup in a project script such as `loaf run --target gpu -- bash train.sh`. Declare `data` in `shared_dirs` and keep inputs in `./data/` so source sync skips them. Explicit uploads bypass source filters. Check for private files, then finish `loaf push ./data data --target gpu --json` before submitting readers. Add `--allow-large` to the upload only if needed. Shared data and environments are live. Editable installs can import from the debug directory.

## Hand off a long run

For shell scripts needing just an accepted ID, use `id=$(loaf run -q -- python3 train.py)` and check the exit code. For structured recovery, choose `--json` at submission time. Never repeat a submission to obtain a different output format.

Save the session ID and full `data.run_id` together before suspending model work. No model polling is needed. The host runs `loaf wait ID --pull --json` once per ID, using the same local state. After host restart, restore pending waits with their original IDs and download options. Results go to the original project's `loaf-results/ID/`. Check the returned `data.run_id` and terminal status before resuming that session. A timeout or interrupted wait leaves it pending.

Use `loaf queue --target gpu --json` for live machine work. Match `requests[]` by run ID. Bare `status` shows local project history. A key is scoped to the original project. A full ID works across directories in the same local state for status, logs, wait, path, pull, stop and clean. `wait ID --timeout 30m` limits observation. `run --max-runtime 2h` limits actual execution.

Once the runner has taken over, inspect the original files with `loaf exec --workdir-of ID --json -- ls`. For a terminal use `loaf ssh --workdir-of ID`. Both use the original machine and writable working directory without restoring the run environment. Avoid edits to live files. Use `pull ID --path FILE` only for files in that run copy. Merge any changes locally before using `run --on-run ID`.

Use `loaf path ID outputs/best.pt --json` for a checked remote `data.path` without a download. To evaluate it from another project, pass that path as one argument to `loaf run --on-run ID --json -- python3 evaluate.py --model PATH`. Keep the training run until evaluation finishes. The offline `data.work_dir` in `status ID --local --json` only reports a planned location.

Read `data` even on errors. Exit 0 means the CLI operation worked. Check `data.status` separately.

| Result | Action |
| --- | --- |
| `error.reason=local_schema_mismatch` | Keep the original state for run IDs and job keys. Check [upgrading](../../manual/en/upgrading.md) before any authorized reset. |
| `STATE_BUSY`, `STATE_FULL`, `STATE_TIMEOUT` or `STATE_IO` | Wait for the writer or check disk space and directory permissions. Keep any confirmed outcome and check the original ID before considering a new submission. |
| `succeeded` | Check `data.pull.destination` and `data.pull.missing_paths`. If retrieval failed, retry only `loaf pull ID --json` and read `data.destination`. Reuse any original `--into` parent. Keep custom destinations outside source sync. |
| `SYNC_TOO_LARGE` | For source sync, inspect `loaf push --dry-run --allow-large --json` and exclude large inputs. For an upload, preview that upload with `--dry-run --allow-large`. |
| `failed`, `lost` or `stopped` | Report `reason`, `exit_code` and available `log_tail`. Use `loaf logs ID --json` for more. |
| Wait timed out or observation failed | Continue with the same ID and download options. Inspect `next_actions[].command` as argv. |
| `JOB_KEY_EXISTS` or uncertain submission | Check `loaf status ID --json` with `error.existing_run_id` or the saved ID. With only a key, use `loaf status --job-key KEY --json` in the original project. Never replay an uncertain submission. |
| `JOB_KEY_NOT_FOUND` | Check the submitting project and local state. Use the original ID if available. A missing key cannot prove that nothing started. |
| `NOT_SUBMITTED` | Fix the sync error. A successful local save frees the key for an explicit retry. A bare `preparing` record gives no such assurance. |
| [`PROJECT_MISMATCH`](../../manual/en/troubleshooting.md#project_mismatch) | Preserve the remote directory. For `error.stage=sync` with `NOT_SUBMITTED`, choose a fresh base. For `observe` or uncertain submission, inspect `loaf status ID --local --json` and recover the original binding. Never resubmit on that evidence. |
| `QUEUE_CAPACITY_BUSY` | Inspect `loaf queue --target gpu --json`. Let conflicting work finish before changing capacity or disabling the queue. |

Canceling a wait leaves the job alone. Stop one authorized job with `loaf stop ID --json`. Preview cleanup with `loaf clean ID --dry-run --json`. Require explicit approval before deletion or machine shutdown.

On a shared machine check other work before any shutdown. If `auto_stop.status` is `skipped`, preserve the run and download results and investigate `auto_stop.error`. A provider deadline can remain active even if launch failed. Verify it with `cloud info` on the original instance.

[Run guide](../../manual/en/guide.md) · [Queue](../../manual/en/async.md) · [JSON](../../manual/en/json.md)
