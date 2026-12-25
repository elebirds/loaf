# Queue work on one machine and send webhooks

[Home](../../README.md) · [Guide](guide.md) · [Commands](commands.md) · [简体中文](../zh-Hans/async.md)

Use the optional machine queue when you want FIFO concurrency control, automatic
`CUDA_VISIBLE_DEVICES` assignment across multiple GPUs, or automatic remote
shutdown after a batch finishes. Use a stateless HTTP webhook when you want a
terminal notification on your phone, chat tool, or automation endpoint.

Direct `loaf run` needs neither a queue nor a webhook.

## Share one GPU across projects

Use one local alias `gpu` and one remote SSH user. With approval and a budget,
[wait for a GPU on the original AutoDL instance](cloud.md#wait-for-gpus-on-the-original-standard-host)
with `cloud start` or rent a new instance with `cloud acquire`. Once connected,
configure the queue and set the default for all local projects using `gpu`.

```bash
loaf queue enable --target gpu --slots 1
loaf machine set gpu --run-mode queue
```

For each project, run the following in its own directory. Keep the default
separate remote roots. Write results under `outputs/` or configure
`outputs.paths`. The explicit zero wait overrides any project wait preference.

```bash
loaf run --target gpu --wait 0s --json -- python3 train.py
```

For each accepted run the host saves the **session and `data.run_id`**.
Using the same local state as the submitters, the host can start one background
process per ID from a single directory. Replace `RUN_ID` with the full ID.
Each agent can pause while the host waits. Results go to `./results/<run-id>`.

```bash
loaf wait RUN_ID --pull --into ./results --json
```

Each `wait` observes the run for up to 30 minutes by default. Read `data.run_id`
and `data.status` directly for one task, or `data.runs[]` for several. A successful wait can report a
failed job. Read any returned data even on a nonzero exit.

| Observed result | What the host does |
| --- | --- |
| `succeeded` | Check `pull.destination` and `pull.missing_paths`. Resume that session with the results. If download failed, retry only `loaf pull RUN_ID --into ./results --json`. |
| `failed`, `lost` or `stopped` | Resume that session with `reason` and any `log_tail`. Dispatch can fail before an exit code or webhook exists. |
| `data.timed_out` is true or observation failed | Keep the ID. Recheck with `loaf status RUN_ID --json` or repeat the wait. Do not resubmit. |

When A finishes, B can use the GPU while A's agent reads its results. Session
resumption belongs to the host. It must remain awake and connected to observe
new results. A webhook is optional. With separate approval for shutdown, add
`--idle-shutdown 15m` to the queue setup command. The timer cannot guarantee
that an offline client has collected its results. Avoid per-project shutdown
on a shared machine.

## Enable a GPU-aware FIFO queue

Enable the queue once on the target machine. If the local alias still
defaults to direct runs, Loaf suggests `loaf machine set ALIAS --run-mode queue`.
That separate command changes the default for every local project using the
alias. You can also choose `run --queue` for a single submission.

```bash
loaf queue enable --target gpu --slots 4 --gpus 0,1,2,3 --gpus-per-slot 1
loaf queue enable --target gpu --slots 2 --gpus-per-slot 2 --idle-shutdown 15m --webhook https://hooks.example/loaf
```

- `--slots` sets how many queued runs may execute concurrently on the machine
  (1–64).
- `--gpus` lists the GPU IDs managed by the queue. When omitted, the remote
  helper auto-detects NVIDIA GPUs via `nvidia-smi`.
- `--gpus-per-slot` defaults to `max(1, len(gpus)/slots)` (integer division).
  With GPUs present, requesting more GPUs per slot than are in the pool is
  rejected. If `slots * gpus_per_slot <= len(gpus)`, slots get disjoint GPU
  sets. Otherwise the assignment wraps around the GPU list in round-robin
  order to balance sharing. Each run gets a free `slot_index` (`0..slots-1`)
  and its slot's `CUDA_VISIBLE_DEVICES`, unless `[run.env]` or `run -e` sets it.
  On CPU-only machines the queue only limits concurrency.
- `--idle-shutdown <duration>` optionally shuts down the remote machine after
  the queue has been empty with zero active runs for that duration (useful for
  overnight cloud batches). Unfinished admissions and Loaf activity locks
  also block shutdown, including direct Supervisors, sync and upload work
  outside the queue. The Coordinator sends any configured webhook, rechecks
  queue eligibility, then shuts down. Use `queue enable --idle-shutdown 0s` to
  disable the timer or `queue enable --webhook ""` to clear only the webhook.

Projects and aliases pointing at the same SSH user/host share that machine's
capacity ledger. Direct runs (`loaf run --direct`) and external SSH processes
bypass cooperative queue limits.

## Submit queued work with `loaf run`

Queued submission uses the same `loaf run` command—either per invocation with
`--queue`, or as a target default via `loaf machine set`:

```bash
# One-off queued submission
loaf run --target gpu --queue --tag sweep --job-key lr-1e-4 -- python3 train.py --lr 1e-4

# Or make queue mode the default for an alias (override once with --direct)
loaf machine set gpu --run-mode queue
loaf run --target gpu --tag sweep --job-key lr-3e-4 -- python3 train.py --lr 3e-4
loaf run --target gpu --direct -- python3 quick_probe.py
```

Admission freezes the project's synced work copy, command, `setup`,
environment, output selection, and shared directory names at submission time.
Later syncs do not change the work copy. Each `shared_dirs` mount still points
to the same live `<project>/shared/<dir>`; treat it as read-only while jobs
run concurrently. Shared dirs must be top-level names outside `outputs.paths`.

Use `--max-runtime` (or `[run] max_runtime`) to cap execution on the remote
host. The default `0s` is unlimited; the maximum is `168h`. Queue time and
client waiting do not count toward this limit. The Supervisor stops the process
group at the limit and reports `status: "stopped"` with
`reason: "MAX_RUNTIME_EXCEEDED"`.

The queue records a preparation before syncing files. If the original
`run` response says `NOT_SUBMITTED`, the request never entered the FIFO.
To abandon it, use `loaf stop ID` in the original project after authorization.
Canceling the preparation leaves the job key bound to its original ID.
If admission is uncertain, query `loaf status ID --json` before taking action.

Queued tasks are first-class runs:
- Check queued and dispatched runs with `loaf status ID` or
  `loaf status --job-key KEY`. Add `--local` for saved facts only.
- `loaf wait --tag sweep --pull --json` waits through queuing and execution,
  auto-pulls outputs for succeeded runs, and inlines `log_tail` if available.
  If the queue records a definitive dispatch failure before a run record
  exists, `wait` reports `failed` with the queue reason (e.g. `START_FAILED`)
  and no exit code. A query failure or unconfirmed dispatch stays pending.
- `loaf run --queue --wait 30m --pull` works identically to direct `run --wait`.
- `loaf logs`, `loaf pull`, `loaf stop`, and `loaf clean` accept the same run ID.
  Before dispatch, finite `logs --json` reports `status: "queued"` rather than
  an unconfirmed launch.

## Inspect, pause, resume, and reset a queue

```bash
loaf queue list --target gpu --json
loaf queue pause --target gpu
loaf queue resume --target gpu
loaf queue reset --target gpu
```

- `queue list` reports capacity (`slots`, `gpus`, `gpus_per_slot`, `reserved`,
  `queued`, `paused`, `idle_shutdown_millis`, `coordinator_running`) and active
  or recent requests with their `slot_index` and `gpu_ids` when assigned.
  Queued requests also include the derived FIFO `position` (1-based) and
  `ahead` (number of queued requests ahead, 0 for the first). Per-run queue
  observations (the runner's `show`, exposed in `data.queue` on live status and
  logs) report the same fields.
- `queue pause` stops new dispatches while letting running tasks finish.
  `queue resume` wakes the Coordinator to dispatch pending FIFO work.
- The Coordinator wakes on `SIGUSR1`, sent to the process verified using
  `coordinator.pid` and `coordinator.lock`. When idle without auto-shutdown,
  it exits after 5 minutes. After reboot, `queue list` (or the internal
  machine-queue `status` probe) starts a missing Coordinator if
  `queued > 0` and the queue is not paused. Per-run status and logs never wake it.
- On a cloned host, those same machine-level queries can rebind the ledger
  automatically only if there are no reservations, queued or preparing
  requests. The same condition applies to `queue enable`; otherwise expect
  `QUEUE_IDENTITY_MISMATCH`. Run `queue reset` on the **clone** to adopt the
  ledger explicitly. It closes donor reservations and cancels queued or
  preparing donor requests with `reason_code: "HOST_REBOUND"`; it keeps
  history and never dispatches those requests on the clone.
- On the **same host**, `queue reset` keeps queued and preparing work. It
  refuses with `QUEUE_CAPACITY_BUSY` when dispatch is in progress or there
  is a live Supervisor, live workload group, or unconfirmed startup.

## Cancel queued runs and clean up

Use the same two lifecycle verbs as direct runs:

```bash
loaf stop <run-id>
loaf clean <run-id> --dry-run
loaf clean <run-id> -y
```

- `loaf stop <run-id>` cancels a queued run if it has not been dispatched yet
  (`status: "stopped"`, `reason: "QUEUE_CANCELED"`). If the Coordinator already
  dispatched it, `stop` falls through seamlessly to terminating the running
  process group.
- `loaf clean <run-id> -y` removes a canceled or unstarted run's prepared
  payload and writes a durable `no_start_at` fence, or cleans a finished run's
  remote directory (`runs/<run-id>/`). Active runs are refused; `--force`
  reclaims dead/lost records even if the remote machine is unreachable.

## Choosing a shutdown policy

| Goal | Command or option | Trigger |
| --- | --- | --- |
| Limit one run | `run --max-runtime 5h45m` | Stop that workload after its runtime limit. The machine can stay on. |
| Shut down on completion | `run --direct --auto-stop` | Check eligibility after success, failure or runtime timeout. |
| Shut down a finished run's machine | `cloud stop --run RUN_ID -i` | Check its original instance and other Loaf activity now. |
| Wait and retrieve results | `wait RUN_ID --pull --auto-stop` | Wait for eligible outcomes, required downloads and an idle machine. |
| Drain a queue | `queue enable --target gpu --slots 2 --idle-shutdown 15m` | Shut down after the queue and machine stay idle. |
| Set a hard deadline | `run --direct --shutdown-after 6h` | AutoDL shuts down the whole instance even during work or transfers. |

On a dedicated machine, leave about 15 minutes for cleanup. `--auto-stop` can shut down earlier if the run finishes. `--wait` only limits local observation.

```bash
loaf run --target gpu --direct --max-runtime 5h45m --auto-stop --shutdown-after 6h -- python3 train.py
```

Only direct AutoDL Standard pay-as-you-go runs support these deadline flags. Loaf sets and verifies the timer after sync and before launch. An unverified timer prevents launch. Once set, it can still fire if launch or pull fails or your client exits. To keep an earlier deadline, omit the timer flags. To change it, [edit the schedule](cloud.md). Queued runs reject both deadline flags.

## Single-run & wait auto-stop (`--auto-stop`)

When shutdown is authorized, use `--auto-stop` on a direct run or on a cloud
batch wait. Queued `run` rejects `--auto-stop`, including when queue mode comes
from the machine default. Use `queue enable --idle-shutdown` for unattended
shutdown of an idle queue, or `wait --auto-stop` for a cloud batch.

```bash
# Foreground: pulls outputs, then stops the instance via the cloud power-off API
loaf run --target gpu --wait 2h --pull --auto-stop -- python3 train.py
loaf wait --tag sweep1 --pull --auto-stop

# Detached overnight: no local session required; remote Supervisor runs shutdown
loaf run --target gpu --auto-stop --webhook https://hooks.example/loaf -- python3 train.py
```

- **Eligible outcomes:** A run must have succeeded, failed, or stopped for
  `MAX_RUNTIME_EXCEEDED`. User stops, canceled admissions and lost runs
  do not qualify.
- **Foreground cloud shutdown.** Both `run --wait --auto-stop` and
  `wait --auto-stop` require eligible results and successful requested pulls.
  Loaf skips instances with queued or reserved work (`QUEUE_NOT_IDLE`) or an
  unreadable queue (`QUEUE_STATUS_UNAVAILABLE`). Even without a queue, just
  before requesting power-off it checks the original machine for unfinished
  admissions, direct runs and transfers. A busy machine or an inconclusive
  check skips the request (`MACHINE_NOT_IDLE` or `SHUTDOWN_UNVERIFIED`).
  The check cannot protect unrelated SSH processes or work starting after
  the check. Prefer one authorized queue idle timer on shared machines.
- **Direct cloud runs.** The Supervisor keeps a 60s fallback after saving
  the outcome and sending any terminal webhook, then waits for active pulls
  and checks machine activity. If a pull fails or Loaf skips the cloud
  request, the client tries to disarm the fallback. A disconnect can prevent
  confirmation of cancellation.
- **Batch waits.** `wait` checks each original instance separately. Early
  failure with `--fail-fast`, cancellation or timeout skips shutdown.
- **Detached direct runs and idle queues:** A direct run without `--wait` uses
  remote `shutdown` after completion, any terminal webhook, and a short pull
  grace period. An idle queue uses the Coordinator's configured timer and
  queue webhook. Neither sends cloud credentials to the remote host.

## Stateless HTTP webhooks

Loaf supports an optional, stateless JSON webhook—no local bridge daemon or
delivery database is required.

Configure `[notify]` defaults for `run` and `queue enable` in
`~/.config/loaf/config.toml`, or set `webhook` and `allow_insecure_http` in
project `loaf.toml`. Use `--webhook` for a one-off URL:

```toml
# ~/.config/loaf/config.toml
[notify]
webhook = "https://hooks.example/loaf"
bearer_env = "LOAF_HOOK_TOKEN"  # User config.toml only; rejected in loaf.toml
# allow_insecure_http = false   # Only needed for non-loopback http:// endpoints
```

```bash
export LOAF_HOOK_TOKEN="secret-token"
loaf run --target gpu --wait 30m --webhook https://hooks.example/loaf -- python3 train.py
```

Security and delivery rules:
- The remote Supervisor owns configured run notifications for direct and
  queued work. It sends the POST after saving the terminal result; the payload
  includes `job_key`, `name`, and `target` when set. The Supervisor scrubs
  `WebhookBearer` before saving its terminal run result, and the queue ledger
  clears the request's bearer when it completes or is canceled.
- `wait` sends no notifications. The host can act on the returned result.
- Delivery is a bounded HTTP `POST` (10s timeout, no redirects). Delivery
  failures do not change the run or wait result.
- `bearer_env` is allowed only in user `~/.config/loaf/config.toml` (never in
  shared `loaf.toml`) and stores only the environment variable name; token
  values are never written to TOML or public output, and changing the webhook
  URL does not forward a `bearer_env` from a different endpoint.
- Bearer authentication requires `https://`. Plain `http://` is allowed for
  loopback addresses (`localhost`, `127.0.0.1`, `::1`); non-loopback `http://`
  requires explicit `allow_insecure_http = true`. URLs with embedded
  `user:pass@` credentials are rejected.

Posted JSON payload fields:

```json
{
  "event": "run.completed",
  "run_id": "r_0123456789abcdef01234567",
  "job_key": "sweep/lr-1e-4",
  "name": "lr-1e-4",
  "target": "gpu",
  "status": "succeeded",
  "exit_code": 0,
  "auto_stopped": false,
  "occurred_at": "2026-10-01T12:00:00Z"
}
```

Failed or `lost` runs also include `reason` and up to 60 lines in `log_tail`.
Idle-shutdown alerts set `auto_stopped: true`.

## Where state lives when a remote disk is destroyed

Formal `1.x` releases store local state in `stable-v1/state.db` (development and
RC builds use `state-v4/state.db`), using local schema 6 (5 tables).

| Data | Saved location | After the remote disk is destroyed |
| --- | --- | --- |
| Run locators, cached terminal status, `job_keys`, cloud receipts | Local SQLite (`stable-v1/state.db` / `state-v4/state.db`, schema 6) | Retained locally. `loaf status` serves cached terminal runs without SSH. |
| Authoritative remote run control state | Project `<remote-dir>/.loaf-control-v3/state.sqlite3` (schema 5, 3 tables) | Removed with the remote disk. |
| Shared machine queue ledger | SSH user's `~/.local/share/loaf/queue-stable-v1/state.sqlite3` for formal `1.x`; `~/.local/share/loaf/queue-v2/state.sqlite3` for development and RC (schema 3, 2 tables) | Removed with the remote disk. See [queue rebinding](#inspect-pause-resume-and-reset-a-queue) for clones. |
| Work copies, logs, outputs, shared dirs | Project `runs/<run-id>/` and `shared/` | Only outputs already pulled locally (or cloned to a new instance) remain. |

Before releasing or destroying a remote instance, finish or stop active work and
pull any outputs you need (`loaf pull <run-id>`).
