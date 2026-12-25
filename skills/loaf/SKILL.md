---
name: loaf
description: Run and retrieve remote Loaf experiments by SSH; check targets, submit direct or FIFO queued runs, and inspect their results.
---

# Loaf execution

- Use `--json`, not `-i`. Keep Loaf flags before `--`; everything after it is literal workload argv. Discover options with `loaf help COMMAND --json`.
- For `run` and `status ID`, check `data.status` and `data.exit_code` even on `ok: true`. Read failure context from `data.log.text` or `data.log_tail`. A successful `run --wait … --pull` reports `data.pull.destination`. For standalone `pull`, read `data.destination` for one run and `data.runs[].result.destination` for multiple IDs. This also applies with `--into DIR`.
- Only the original `run` result with `error.stage = "sync"` and `data.reason = "NOT_SUBMITTED"` confirms no launch or enqueue request was sent during that transfer. For `PROJECT_MISMATCH`, follow `error.hint` and preserve the other project's directory. If authorized, abandon a queued preparation via `loaf stop ID` in the submitting project. A claimed key stays bound. Use a fresh key for an intentional new run.
- On `JOB_KEY_EXISTS`, use `error.existing_run_id`. For exit 3 or `submission: "uncertain"`, check the original run with `loaf status ID --json`. If you only have the key, use `loaf status --job-key KEY --json` in the same project. Add `--local` for saved facts only. Do not resubmit.

## Submit and retrieve work

- Check a target with `loaf check --target lab --json`. For a one-off command without sync or a run ID, use `loaf exec --target lab --json -- nvidia-smi` (NDJSON).
- Direct run: `loaf run --target lab --job-key KEY -e MODE=pilot --max-runtime 2h --wait 30m --pull --json -- python3 train.py`. Repeat `-e/--env KEY=VALUE` to override `[run.env]` for this run. The remote runtime limit is separate from the local wait budget. Use a positive wait for `run --pull`, including in previews.
- `--max-runtime` limits one workload. With separate authorization, `--auto-stop` asks for shutdown on eligible completion. On dedicated Standard pay-as-you-go targets `run --direct --shutdown-after 6h` sets a provider deadline before launch that can interrupt other jobs and pulls. A confirmed timer may remain even if launch fails. Check `cloud info`. On shared machines prefer one authorized queue idle timer. If foreground auto-stop reports `skipped`, keep the run and pull results and leave the instance alone. See [shutdown options](../../manual/en/async.md).
- Shared data: declare top-level names in `shared_dirs` in `loaf.toml`, outside `outputs.paths`. Use `loaf upload <local> <shared-dir> --json` (or preview with `--dry-run`). The upload merges without deleting siblings; finish it before starting readers.
- Enable FIFO with `loaf queue enable --target lab --slots 2 --gpus 0,1 --json`. Enabling leaves the local alias unchanged. Use the suggested `machine set lab --run-mode queue` only when the user wants queueing by default for all projects using that alias. Submit with `run --queue --tag sweep --job-key KEY` using a distinct key per job. Check positions with `queue list --target lab --json`.
- Wait in the submitting project: `loaf wait --tag sweep --fail-fast --pull --json`. `failed_fast: true` ends observation, not sibling runs. Use `loaf pull ID1 ID2 --json` to download several runs to separate directories. On `pull`, `run --pull` and `wait --pull`, `--into DIR` overrides the parent and keeps the ID subdirectories.

## Share one GPU across sessions

- [Configure one slot](../../manual/en/async.md#share-one-gpu-across-projects) and use the same queued alias. Submit in each project with `loaf run --target gpu --wait 0s --json -- python3 train.py`.
- Once accepted, hand the host the session and `data.run_id`. With the same local state, run `loaf wait ID --pull --into ./results --json` once per ID from any directory. Resume only the matching session. One selected run returns `data.status`, `data.timed_out` and available `data.reason`, `data.pull.destination` and `data.pull.missing_paths` directly. Only multiple runs use `data.runs[]`.
- On timeout or a query error, observe the same ID again. On download failure after success, retry only `loaf pull ID --into ./results --json` from the same directory. Dispatch can fail without a webhook or exit code.

## Observe, stop, or reclaim by ID

- From any directory in the same local state, use full IDs for `loaf status ID --json`, `loaf logs ID --json` and `loaf wait ID --json`. For cross-project downloads, pass `--into DIR`. Find the original project via `loaf status ID --local --json` and `data.project_root`. Return there for default downloads, stop, clean or shutdown (including `wait --auto-stop`).
- Use `loaf stop ID --json` for one run, or `loaf stop --tag sweep --json` for an authorized batch. Check each row's `outcome`; canceling a wait or log stream never stops work.
- With explicit permission for the whole cloud instance, `loaf cloud stop --run ID -y --json` checks a finished run's original machine. Use `loaf cloud start --run ID -y --json` for an authorized restart of a stopped original instance. See [loaf-cloud](../loaf-cloud/SKILL.md) for GPU waiting and disk quotes.
- For `SUPERVISOR_LOST_CHILD_ALIVE`, stop the original ID; even force cleanup refuses the live group. Preview `loaf clean ID --dry-run --json`; delete with `-y` only after explicit authorization.

See the [Loaf guide](../../manual/en/guide.md), [JSON contract](../../manual/en/json.md), or [loaf-cloud](../loaf-cloud/SKILL.md) for AutoDL.
