---
name: loaf
description: Run local code on an SSH machine with Loaf, share a GPU, observe a saved run or collect its outputs.
---

# Loaf runs

Use `loaf help run --json` to check the installed flags. Put Loaf flags before `--` and pass the program and each argument separately. Use `--json` for automation. Never supply credentials in argv.

## Choose the shortest path

For a new machine, save a working SSH destination with `loaf machine add gpu --ssh lab-gpu`. For a rental see the [Cloud Skill](../loaf-cloud/SKILL.md). To share one card across projects, enable `loaf queue enable --target gpu` once with the owner's agreement.

- Inspect the machine with `loaf check --target gpu --json`. For an immediate command use `loaf exec --target gpu --json -- nvidia-smi`. Exec streams NDJSON, starts in the remote home and skips sync, queue and project environment.
- Run local code with `loaf run --target gpu --pull --json -- python3 train.py`. This syncs, waits and retrieves `outputs/` on success. The project can supply `run.command` and `outputs.paths`. Use `loaf sync --dry-run --json` to inspect selected files.
- For a long run, submit once with `loaf run --target gpu --job-key KEY --json -- python3 train.py`. Choose a nonsecret key unique to this job in this project. An enabled queue applies automatically. Respect its GPU assignment and avoid `--direct` on a shared GPU.

## Hand off a long run

Save the session and full `data.run_id` as soon as submission returns. From the same local state, let the host wait in the background with `loaf wait ID --pull --into ./results --json`. Suspend model work. Resume only the matching session. The host must remain available to download files. No model polling is needed.

Read `data` even on errors. Exit 0 means the CLI operation worked. Check `data.status` separately.

| Result | Action |
| --- | --- |
| `succeeded` | Check `pull.destination` and `pull.missing_paths`. If retrieval failed, retry only `loaf pull ID --into ./results --json` from the same directory. |
| `failed`, `lost` or `stopped` | Report `reason`, `exit_code` and available `log_tail`. Use `loaf logs ID --json` for more. |
| Wait timed out or observation failed | Continue with the same ID and download options. Inspect `next_actions[].command` as argv. |
| `JOB_KEY_EXISTS` or uncertain submission | Check `loaf status ID --json` with `error.existing_run_id` or the saved ID. With only a key, use `loaf status --job-key KEY --json` in the original project. Never replay an uncertain submission. |
| `NOT_SUBMITTED` | Fix the sync error. A successful local save frees the key for an explicit retry. A bare `preparing` record gives no such assurance. |

Canceling a wait leaves the job alone. Stop one authorized job with `loaf stop ID --json`. Preview cleanup with `loaf clean ID --dry-run --json`. Require explicit approval before deletion or machine shutdown.

[Run guide](../../manual/en/guide.md) · [Queue](../../manual/en/async.md) · [JSON](../../manual/en/json.md)
