# Queue work across GPUs and send webhooks

[Home](../../README.md) · [Guide](guide.md) · [Commands](commands.md) · [简体中文](../zh-Hans/async.md)

Use the optional machine queue when you want FIFO concurrency control, automatic
`CUDA_VISIBLE_DEVICES` assignment across multiple GPUs, or automatic remote
shutdown after a batch finishes. Use a stateless HTTP webhook when you want a
terminal notification on your phone, chat tool, or automation endpoint.

Direct `loaf run` needs neither a queue nor a webhook.

## Enable a GPU-aware FIFO queue

Enable the queue once on the target machine:

```bash
loaf queue enable --target gpu --slots 4 --gpus 0,1,2,3 --gpus-per-slot 1
loaf queue enable --target gpu --slots 2 --gpus-per-slot 2 --idle-shutdown 15m --webhook https://hooks.example/loaf
```

- `--slots` sets how many queued runs may execute concurrently on the machine
  (1–64).
- `--gpus` lists the GPU IDs managed by the queue. When omitted, the remote
  helper auto-detects NVIDIA GPUs via `nvidia-smi`.
- `--gpus-per-slot` sets how many GPUs each slot receives (default `1`). When
  enough GPUs are available (`slots * gpus_per_slot <= len(gpus)`), each
  dispatched run receives an exclusive free `slot_index` (`0..slots-1`) and
  corresponding `CUDA_VISIBLE_DEVICES` automatically—unless `[run.env]` already
  sets `CUDA_VISIBLE_DEVICES` explicitly. On CPU-only machines the queue acts as
  a plain concurrency limiter.
- `--idle-shutdown <duration>` optionally shuts down the remote machine after
  the queue has been empty with zero active runs for that duration (useful for
  overnight cloud batches). If a webhook is configured, the Coordinator posts an
  alert before shutting down.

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
environment, `shared_dirs`, and output selection at submission time. Later local
edits or syncs do not affect queued runs.

Queued tasks are first-class runs:
- `loaf status`, `loaf status <run-id> --wait 5m`, and `loaf inspect <run-id>`
  (or `--job-key <key>`) all show queued and dispatched runs directly.
- `loaf wait --tag sweep --pull --json` waits through queuing and execution,
  auto-pulls outputs for succeeded runs, and inlines `log_tail` on failure.
- `loaf run --queue --wait 30m --pull` works identically to direct `run --wait`.
- `loaf logs`, `loaf pull`, `loaf stop`, and `loaf clean` accept the same run ID.

## Inspect, pause, resume, and reset a queue

```bash
loaf queue list --target gpu --json
loaf queue pause --target gpu
loaf queue resume --target gpu
loaf queue reset --target gpu
```

- `queue list` reports capacity (`slots`, `gpus`, `gpus_per_slot`, `reserved`,
  `queued`, `paused`, `idle_shutdown_millis`, `coordinator_running`) and active
  or recent requests with their `slot_index` and `gpu_ids`.
- `queue pause` stops new dispatches while letting running tasks finish.
  `queue resume` wakes the Coordinator to dispatch pending FIFO work.
- The Coordinator is event-driven (woken over a private local `queue.sock` on
  enqueue, resume, stop, or run completion). When no work remains and
  `--idle-shutdown` is not set, it exits cleanly after 5 minutes idle and starts
  automatically on the next submission.
- `queue reset` rebinds the ledger after a container clone or host migration and
  clears any stale active reservations. `queue enable` also auto-rebinds a
  cloned container cleanly when no old processes are alive.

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

## Single-run & wait auto-stop (`--auto-stop`)

To stop a cloud instance automatically after a standalone job or waited batch finishes,
pass `--auto-stop` to `loaf run` or `loaf wait`:

```bash
# Foreground: pulls outputs, then stops the instance via the cloud power-off API
loaf run --target gpu --wait 2h --pull --auto-stop -- python3 train.py
loaf wait --tag sweep1 --pull --auto-stop

# Detached overnight: no local session required; remote Supervisor runs shutdown
loaf run --target gpu --auto-stop --webhook https://hooks.example/loaf -- python3 train.py
```

- **Cloud targets in foreground (`run --wait --auto-stop` / `wait --auto-stop`)**:
  After runs finish (`succeeded` or `failed`) and any `--pull` completes, Loaf calls
  the cloud provider's `power_off` API directly from your local machine using local
  credentials—recording a cloud receipt and reporting `auto_stop.method = "cloud_api"`,
  without arming remote container `shutdown` or uploading cloud secrets to the GPU host.
- **Detached runs or idle queues (`run --auto-stop` without `--wait` / `queue enable --idle-shutdown`)**:
  The remote Supervisor or Coordinator waits for a brief pull-drain grace window and
  active output transfers, sends the optional webhook, and invokes host `shutdown`
  (falling back to `/bin/sh` for shebang-less container scripts such as AutoDL's
  `/usr/bin/shutdown`) so overnight runs still stop billing with your laptop closed.
- Canceled waits, timeouts, failed pulls, or manual `loaf stop` never trigger `--auto-stop`.

## Stateless HTTP webhooks

Loaf supports an optional, stateless JSON webhook—no local bridge daemon or
delivery database is required.

Configure defaults in `~/.config/loaf/config.toml` (or `webhook` only in project
`loaf.toml`), or pass `--webhook` on `run`, `wait`, or `queue enable`:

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
- Each terminal event sends one bounded HTTP `POST` (10s timeout, redirects
  disabled). Failures are non-fatal and never block task completion or `wait`.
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
RC builds use `state-v4/state.db`), using local schema 5 (5 tables).

| Data | Saved location | After the remote disk is destroyed |
| --- | --- | --- |
| Run locators, cached terminal status, `job_keys`, cloud receipts | Local SQLite (`stable-v1/state.db` / `state-v4/state.db`, schema 5) | Retained locally. `loaf status` serves cached terminal runs without SSH. |
| Authoritative remote run control state | Project `<remote-dir>/.loaf-control-v3/state.sqlite3` (schema 5, 3 tables) | Removed with the remote disk. |
| Shared machine queue ledger | SSH user's `~/.local/share/loaf/queue-v2/state.sqlite3` (schema 3, 2 tables) | Removed with the remote disk. Cloned disks auto-rebind via `queue enable` or `queue reset`. |
| Work copies, logs, outputs, shared dirs | Project `runs/<run-id>/` and `shared/` | Only outputs already pulled locally (or cloned to a new instance) remain. |

Before releasing or destroying a remote instance, finish or stop active work and
pull any outputs you need (`loaf pull <run-id>`).
