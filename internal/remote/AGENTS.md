# Remote execution contracts

Use these rules when changing remote execution, its run/client callers, transport
or owning state. Command details live in the public guide and nearby tests.

## Identity, execution and ownership

- Save the Run ID and frozen location as `preparing` before sync; save
  `uncertain` before sending launch or enqueue. Record `submitted` after launch
  acceptance, or `queued` after enqueue acceptance. Preparation failures keep
  their identity but stay out of history and wait. Per-Run observations
  never start or wake work.
- Receive holds the project lock through source syncing into `cache/` and CoW
  (`FICLONE` with `copy_file_range` fallback) copying into an independent run work
  directory (`runs/<id>/work`). Commit `sync_state` completion before `copyWork` so
  a copy failure never falsely marks a valid synced cache incomplete. Mount project
  `shared_dirs` as relative symlinks to `<project>/shared/<dir>`. Do not replace
  native rsync with a relay or writable hard links.
- The event-driven Supervisor owns execution and its process group: block on
  `cmd.Wait()`, wake immediately on `SIGUSR1` for stop requests (zero polling loops
  against SQLite), forward external `SIGTERM`/`SIGINT` to the child process group,
  check group liveness with `kill(-pgid, 0)` and inspect `/proc` when the leader
  is gone or a zombie, and cap `output.log` at 256 MiB (one rotation to
  `output.log.prev`). Verify boot ID, process start identity,
  ownership and lifetime locks before signaling; `kill -0` alone is not sufficient.
  Cancellation of a client or log stream does not stop accepted work.
- Host reboot (`current_boot_id != record.BootID`) is authoritative proof the old
  process is dead: `status`/`status-batch` converge non-terminal records to terminal
  `status="lost", reason="HOST_REBOOTED"`, unlocking queue slots and enabling clean.
  On the same boot, a live child group after Supervisor loss is
  `unknown / SUPERVISOR_LOST_CHILD_ALIVE`; keep its reservation until the group exits.
- When `setup` is set, run in `bash` (falling back to `/bin/sh`), auto-source
  `conda.sh` if present, evaluate `setup`, and chain into literal `req.Args` via
  `exec "$@"` so activations/exports/cd persist without shell-interpolating argv.
  Prepend existing `shared/.venv/bin`, `~/.local/bin`, Conda and CUDA dirs to
  `PATH` (unless explicitly overridden), default `PYTHONUNBUFFERED=1`, and default
  shared cache env vars (`UV_CACHE_DIR`, `PIP_CACHE_DIR`, `HF_HOME`, `TORCH_HOME`)
  under `<remote_base>/.cache/`.
- Optional `--auto-stop` is eligible after `succeeded`, `failed`, or a stop for
  `MAX_RUNTIME_EXCEEDED` is persisted and the terminal webhook completes.
  Foreground pull failure can disarm the delayed remote fallback.
- Outputs and inventory allow symlinks (including absolute symlinks) whose
  canonical target (`filepath.EvalSymlinks`) stays strictly inside `runs/<id>/work`;
  reject any escape or special file.
- Preserve accepted submission, observed status, query failure and local-save
  failure independently. Confirmed remote facts survive local persistence errors.
  Local terminal cache skips live SSH in `status` unless `--refresh` is set.
  Lists omit logs. Single-run status and wait include up to 60 lines (32 KiB)
  of available failure output in `log_tail` for `failed`/`lost`.
- Queue admission/dispatch and Supervisor ownership are separate. Queue callers'
  prerequisites must not change direct `Submit`. The on-demand Coordinator uses
  `SIGUSR1` wakeup (verified via `coordinator.lock` and PID/start-time/boot-ID in
  `coordinator.pid`), assigns free `slot_index` and `CUDA_VISIBLE_DEVICES` from
  configured/detected GPUs, exits after 5 minutes idle, or runs `--idle-shutdown`.
  Shutdown requires no unfinished admissions or active project locks, and sends
  any configured webhook first.

## Unified stop, clean and state schemas

- Unified `Stop` cancels an unstarted queued request or saves stop intent for a
  Supervisor that has not started the command. It wakes a verified live
  Supervisor via `SIGUSR1`, or stops an orphaned group after verifying boot,
  session and UID. Release the reservation only after verified group exit.
- Unified `Clean` replaces separate cleanup/abandon paths: requires explicit IDs
  and authorization (`--yes` or interactive confirm). It removes `runs/<id>` for
  confirmed terminal runs, writes a durable `no_start_at` fence for unstarted
  preparations or canceled queued runs, and supports explicit `--force` for
  dead/lost/unreachable records. Lock `project` and verify no live Supervisor
  or same-boot workload group, even with `--force`. Record the tombstone while
  erasing private `request` payloads, and delete only `runs/<id>` via `os.OpenRoot`. Never reclaim
  `cache/`, `shared/`, local downloads or adjacent directories.
- Missing/empty roots need a durable fence, not success inferred from absence;
  reject nonempty unowned roots. Lost confirmation or partial deletion returns
  exit 3; explicit same-ID retries recover the operation.
- Formal `1.x` local state is `stable-v1/state.db`; development and prereleases
  use `state-v4/state.db`. Keep one pooled `*sql.DB` per store lifecycle.
  - Local SQLite: schema 7, 4 tables (`meta`, `projects`, `runs`,
    `cloud_requests`).
  - Remote project SQLite: `<remote-project>/.loaf-control-v3/state.sqlite3`,
    schema 5, 3 tables (`ownership`, `sync_state`, `runs`).
  - Machine queue SQLite: `~/.local/share/loaf/queue-stable-v1/state.sqlite3` for
    formal `1.x`, `queue-v2/state.sqlite3` for development and RCs. Schema 5,
    2 tables (`queue_owner`, `queue_requests`), with `FileControlPersistWAL`.
    Machine queue status/list and `enable` can rebind a clone only with no
    reserved, queued, or preparing requests. Explicit `reset` closes all
    unfinished donor requests on a clone; on the same host it refuses live or
    unconfirmed startup and keeps queued work. Machine queries can wake an
    unpaused backlog after reboot. Per-Run show never rebinds or wakes the queue.
- Compatibility begins at formal `v1.0.0`: newer formal `1.x` clients manage older
  formal `1.x` work through supported formats. Reject unsupported series and
  unknown formats before writes; do not import `v0.x`, development or RC work.
  Keep origin software versions, Run/Queue identity, saved bindings and receipts
  unchanged. Do not hot-replace active Supervisors or restart a compatible active
  Coordinator merely because the controlling CLI was updated.
- Use private SQLite files, WAL/FULL and short explicit transactions. Transactions
  never span network calls, file copying or runtime; OS locks own those lifetimes.

Transport uses existing SSH trust/authentication and preserves literal argv. Unix,
macOS and WSL2 clients use command-owned private ControlMasters for both static
and cloud targets plus per-process runner verification caching; cloud `loaf ssh`
reuses memory askpass for passwordless login; `machine ssh-config` exports native
OpenSSH blocks. Native Windows uses paired MSYS2 tools and independent connections.
Test changed process/file/transport behavior in the existing isolated SSH fixture;
never use research jobs or user-owned connections as test resources.
