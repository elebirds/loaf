---
name: loaf
description: Run and retrieve remote Loaf experiments by SSH; check targets, submit direct or FIFO queued runs, and inspect their results.
---

# Loaf execution

- Pass `--json`, never `-i`. Keep all Loaf flags before `--`; what follows is literal program argv. Discover options with `loaf help COMMAND --json`.
- Check `data.status` and `data.exit_code`, even on `ok: true`. Read outputs at `data.pull.destination` and failure context in `data.log_tail`.
- Never replay exit `3` or `submission: "uncertain"`. Keep the original run ID; use `status` or find the ID with `inspect --job-key KEY`.
- Never run destructive `clean -y` without explicit user authorization. Preview with `clean ID --dry-run --json`. Canceling observation does not stop a run.

## Workflows
- Preflight: `loaf check --target lab --json`. Probe without sync or a run ID: `loaf exec --target lab --json -- nvidia-smi` (NDJSON).
- Direct: `loaf run --target lab --job-key KEY --max-runtime 2h --wait 30m --pull --json -- python3 train.py`. The remote runtime cap defaults to unlimited (`0s`); it is separate from the wait budget.
- Queue: `loaf queue enable --target lab --slots 2 --gpus 0,1 --json`. Use `queue list` to see FIFO positions, `queue pause`/`queue resume` to control dispatch, and `queue reset` only to recover a stale ledger; pass `--target lab --json`.
- Sweep: `loaf run --target lab --queue --tag sweep --job-key KEY --json -- python3 train.py` per run (distinct key), then `loaf wait --tag sweep --pull --json` in the submitting project.
- Follow up by ID: `loaf status ID --json`, `loaf logs ID --json`, `loaf inspect --job-key KEY --json`, `loaf stop ID --json`, or authorized `loaf clean ID -y --json`.

| Exit | Action |
| --- | --- |
| `0` | CLI succeeded; check the workload result. |
| `1` | Operation failed or was partial; read `error.code` and any `hint`/`detail`. |
| `2` | Correct invalid arguments or configuration. |
| `3` | Outcome unconfirmed; observe the original ID. |

In `loaf.toml`, put `shared_dirs = [".venv", "data"]` at the top level. Use only top-level directory names, keep `outputs.paths` outside them, and treat shared dirs as read-only during concurrent runs.

For authorized AutoDL cloud operations, use [loaf-cloud](../loaf-cloud/SKILL.md).
