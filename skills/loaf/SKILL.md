---
name: loaf
description: Run and retrieve remote Loaf experiments by SSH; check targets, submit direct or queued runs, and inspect their results.
---

# Loaf execution

- Use `--json`, not `-i`. Keep Loaf flags before `--`; everything after it is literal workload argv. Discover options with `loaf help COMMAND --json`.
- For `run`, `wait ID` and `status ID`, check `data.status` and `data.exit_code` even on `ok: true`. Read available failure context from `data.log_tail`. Lists and successful waits omit logs. Use `loaf logs ID --json` for output. A successful `run --pull` reports `data.pull.destination`. For standalone `pull`, read `data.destination`. This also applies with `--into DIR`.
- Only the original `run` result with `error.stage = "sync"` and `data.reason = "NOT_SUBMITTED"` confirms no launch or enqueue request was sent during that transfer. For `PROJECT_MISMATCH`, follow `error.hint` and preserve the other project's directory. No queue cancellation is needed. A claimed key stays bound. Use a fresh key for an intentional new run.
- On `JOB_KEY_EXISTS`, use `error.existing_run_id`. For exit 3 or `submission: "uncertain"`, check the original run with `loaf status ID --json`. If you only have the key, use `loaf status --job-key KEY --json` in the same project. Add `--local` for saved facts only. Do not resubmit.

## Submit and retrieve work

- Check a target with `loaf check --target lab --json`. For a one-off command without sync or a run ID, use `loaf exec --target lab --json -- nvidia-smi` (NDJSON).
- Submit and collect with `loaf run --target lab --job-key KEY -e MODE=pilot --max-runtime 2h --pull --json -- python3 train.py`. Repeat `-e/--env KEY=VALUE` to override `[run.env]` for this run. `run --pull` waits and downloads successful outputs. For a local deadline submit first and use `wait ID --timeout 30m --pull`. For live logs use `logs ID -f`.
- Put environment preparation in a project script and run `loaf run -- bash train.sh`. Run uses the remote PATH with the existing project `shared/.venv/bin` first, unless you set PATH explicitly. Use an absolute path for tools outside it.
- `--max-runtime` limits one workload. With separate authorization, `--auto-stop` asks for shutdown on eligible completion. On dedicated Standard pay-as-you-go targets `run --direct --shutdown-after 6h` sets a provider deadline before launch that can interrupt other jobs and pulls. A confirmed timer may remain even if launch fails. Check `cloud info`. On shared machines prefer one authorized queue idle timer. If foreground auto-stop reports `skipped`, keep the run and pull results and leave the instance alone. See [shutdown options](../../manual/en/async.md).
- Shared data: declare top-level names in `shared_dirs` in `loaf.toml`, outside `outputs.paths`. Use `loaf upload <local> <shared-dir> --json` (or preview with `--dry-run`). The upload merges without deleting siblings; finish it before starting readers.
- Enable the machine queue with `loaf queue enable --target lab --slots 2 --gpus 0,1 --json`. All projects and aliases using the same remote SSH user then queue automatically. Waiting runs use FIFO within each priority. Higher integers go first. Use `run --priority 10 -- ...` to go before the default 0. Existing reservations keep their slots. Use `run --direct` only for an intentional one-off bypass. It may overlap other GPU work. Use `queue disable` to turn off an idle queue and its idle shutdown. Match `queue list --target lab --json` live entries by `run_id`. Use `status` for history and `queue resume` to restart dispatch after a reboot.
- Wait by ID with `loaf wait ID --pull --json`. Check each result even when the command succeeds. Use `loaf pull ID --json` to download one run. On `pull` and `wait ID --pull`, `--into DIR` overrides the parent and keeps the ID subdirectories.

## Share one GPU across sessions

- [Configure one slot](../../manual/en/async.md#share-one-gpu-across-projects) for the shared remote machine and SSH user. Submit in each project with `loaf run --target gpu --json -- python3 train.py`.
- Once accepted, hand the host the session and `data.run_id`. With the same local state, run `loaf wait ID --pull --into ./results --json` once per ID from any directory. Resume only the matching session. One selected run returns `data.status`, `data.timed_out` and available `data.reason`, `data.pull.destination` and `data.pull.missing_paths` directly.
- On timeout or a query error, observe the same ID again. On download failure after success, retry only `loaf pull ID --into ./results --json` from the same directory. Dispatch can fail without a webhook or exit code.

## Observe, stop, or reclaim by ID

- Use full IDs from any directory in the same local state for `status`, `logs`, `wait`, `pull`, `stop` and `clean`. Bare `status` lists local project history only. Read `status` with `observed_at` as the last saved observation. Check `status ID` for the current outcome or `queue list` for the machine queue. Downloads default to the original project's `loaf-results/ID`. Use `--into DIR` if that project has moved.
- Use `loaf stop ID --json` for one authorized run. Canceling a wait or log stream leaves the task running.
- With explicit permission for the whole cloud instance, `loaf cloud stop --run ID -y --json` checks a finished run's original machine. Use `loaf cloud start --run ID -y --json` for an authorized restart of a stopped original instance. See [loaf-cloud](../loaf-cloud/SKILL.md) for GPU waiting and disk quotes.
- For `SUPERVISOR_LOST_CHILD_ALIVE`, stop the original ID; even force cleanup refuses the live group. Preview `loaf clean ID --dry-run --json`; delete with `-y` only after explicit authorization.

See the [Loaf guide](../../manual/en/guide.md), [JSON contract](../../manual/en/json.md), or [loaf-cloud](../loaf-cloud/SKILL.md) for AutoDL.
