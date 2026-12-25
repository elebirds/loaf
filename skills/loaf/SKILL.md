---
name: loaf
description: Run and retrieve remote Loaf experiments by SSH; check targets, submit direct or FIFO queued runs, and inspect their results.
---

# Loaf execution

- Use `--json`, not `-i`. Keep Loaf flags before `--`; everything after it is literal workload argv. Discover options with `loaf help COMMAND --json`.
- Check `data.status` and `data.exit_code` even on `ok: true`. Outputs are at `data.pull.destination`; read failure context from `data.log.text` or `data.log_tail`.
- On `JOB_KEY_EXISTS`, use `error.existing_run_id` rather than submitting again. For exit 3 or `submission: "uncertain"`, observe the original ID with `loaf status ID --json`; recover it offline with `loaf inspect --job-key KEY --json`.

## Submit and retrieve work

- Check a target with `loaf check --target lab --json`. For a one-off command without sync or a run ID, use `loaf exec --target lab --json -- nvidia-smi` (NDJSON).
- Direct run: `loaf run --target lab --job-key KEY -e MODE=pilot --max-runtime 2h --wait 30m --pull --json -- python3 train.py`. Repeat `-e/--env KEY=VALUE` to override `[run.env]` for this run. The remote runtime limit is separate from the local wait budget.
- `--max-runtime` limits one workload. With separate authorization, `--auto-stop` asks for shutdown on eligible completion. On dedicated Standard pay-as-you-go targets `run --direct --shutdown-after 6h` sets a provider deadline before launch that can interrupt other jobs and pulls. A confirmed timer may remain even if launch fails. Check `cloud info`. On shared machines prefer one authorized queue idle timer. If foreground auto-stop reports `skipped`, keep the run and pull results and leave the instance alone. See [shutdown options](../../manual/en/async.md).
- Shared data: declare top-level names in `shared_dirs` in `loaf.toml`, outside `outputs.paths`. Use `loaf upload <local> <shared-dir> --json` (or preview with `--dry-run`). The upload merges without deleting siblings; finish it before starting readers.
- FIFO: `loaf queue enable --target lab --slots 2 --gpus 0,1 --json`. Enabling leaves the local alias unchanged. Confirm the suggested `machine set lab --run-mode queue` with the user before changing the default for all projects. Submit with `run --queue --tag sweep --job-key KEY` using a distinct key per job; `queue list --target lab --json` shows positions.
- Wait in the submitting project: `loaf wait --tag sweep --fail-fast --pull --json`. `failed_fast: true` ends observation, not sibling runs. `--into DIR` downloads to `DIR/<run-id>` on `pull`, `run --pull` and `wait --pull`.

## Observe, stop, or reclaim by ID

- Read `loaf status ID --json` or `loaf logs ID --json`. Use `loaf stop ID --json` for one run, or `loaf stop --tag sweep --json` for an authorized batch. Check each row's `outcome`; canceling a wait or log stream never stops work.
- With explicit permission for the whole cloud instance, `loaf cloud stop --run ID -y --json` checks a finished run's original machine. Use `loaf cloud start --run ID -y --json` for an authorized restart of a stopped original instance. See [loaf-cloud](../loaf-cloud/SKILL.md) for GPU waiting and disk quotes.
- For `SUPERVISOR_LOST_CHILD_ALIVE`, stop the original ID; even force cleanup refuses the live group. Preview `loaf clean ID --dry-run --json`; delete with `-y` only after explicit authorization.

See the [Loaf guide](../../manual/en/guide.md), [JSON contract](../../manual/en/json.md), or [loaf-cloud](../loaf-cloud/SKILL.md) for AutoDL.
