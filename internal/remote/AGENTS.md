# Remote execution rules

Apply these rules to remote code and its run, client, SSH and state callers.
See the [run guide](../../manual/en/guide.md), [queue behavior](../../manual/en/async.md)
and [storage layout](../../manual/en/development.md) for the public contracts.

## Prepare and submit once

- Keep the editable project at `<base>/<project>/` and private files under
  `<base>/.loaf/<project>/`. Verify the bound directory before writing or
  linking shared inputs. Keep run reads independent of the editable directory.
  SSH and Exec use home until a successful source push. Reject an inaccessible
  or replaced checkout before starting a command.
- Save the ID and frozen binding as `preparing` before sync. Serialize receipt
  into the private `cache/`, explicit source push and creation of `runs/<id>/work`
  under one project lock. Mirror only the cache. Push to the editable project
  root without deleting remote-only files. Honor cancellation while waiting.
  Keep locks until rsync exits. Copy only after transfer succeeds, using
  `FICLONE` with `copy_file_range` fallback. Run from the independent copy.
  Only declared shared directories link back to the project root via relative
  symlinks. Never hard-link writable source.
- Only a sender that failed sync or copy before dispatch can save
  `not_submitted` and release its job key atomically. Keep the original ID.
  Observers cannot infer that outcome from `preparing` or a missing record.
  Both `preparing` and `not_submitted` remain inspectable by ID with
  `status ID --local` but stay out of history, wait and pull.
- Save `uncertain` before sending launch or enqueue. Record acceptance as
  `submitted` or `queued`. Resolve lost responses by observing the same ID.
  Queries never launch, dispatch or rebind work.
- Exec and Run inherit noninteractive SSH PATH. Run may prepend the existing
  project `.venv/bin`. Respect explicit environment overrides including
  empty values. Default `PYTHONUNBUFFERED=1` and uv, pip, Hugging Face and
  Torch caches under a trusted base or project shared cache. Execute literal
  argv. Workloads own their environment setup.

## Keep admission separate from execution

- The optional Coordinator reserves free slots in one transaction, ordered
  by descending priority then arrival, and dispatches after commit. Keep the
  admission's ID and binding. Erase private launch data on acceptance or end.
  Cancellation requires proof of no start. Elapsed time proves nothing.
- A fresh enable detects GPUs unless supplied. Edits retain omitted settings.
  Keep slot assignments disjoint and let the queue own `CUDA_VISIBLE_DEVICES`.
  Never change a reserved GPU pool or width. Direct runs have no queue dependency.
- Verify `coordinator.lock`, boot ID, PID and start time before `SIGUSR1`.
  Exit after five idle minutes or honor authorized idle shutdown. Check for
  unfinished admissions and active project locks and send the webhook first.
- Enable may rebind a clone only with no queued or reserved work. Explicit
  reset closes unfinished donor requests on a clone. On the original host it
  preserves queued work and refuses live or uncertain launches. Resume after
  reboot. Keep a compatible running Coordinator through client updates.

## Observe and stop safely

- The Supervisor owns the process group. Block on `cmd.Wait()` and wake for
  stop via `SIGUSR1`. Avoid polling SQLite for stop requests. Forward external
  TERM and INT to the group. Rotate `output.log` once at 256 MiB.
- Only success, failure and a stop for `MAX_RUNTIME_EXCEEDED` qualify for
  authorized auto-stop. Persist the outcome and finish webhook delivery first.
  A foreground submission delays remote shutdown for downloads or cloud power
  control. If its download fails or cloud shutdown is skipped, try to disarm
  that submission's fallback.
- `stop` cancels queued work, records intent before command start or signals a
  verified Supervisor. Check locks, boot ID, ownership and process start time.
  Verify session and UID before stopping an orphan group. Check the full
  group with `kill(-pgid, 0)` and inspect `/proc` for a missing or zombie leader.
- A changed boot ID proves old processes dead (`lost / HOST_REBOOTED`). A
  surviving same-boot group after Supervisor loss stays
  `unknown / SUPERVISOR_LOST_CHILD_ALIVE`. Retain capacity until verified exit.
- Ordinary status and wait can reuse confirmed terminal results. Refresh on
  explicit request and before decisions needing live checks. Lists omit logs.
  Single-run failures can include up to 60 lines or 32 KiB. Keep retrieval
  errors separate. Resume with the original ID and download options, without
  repeating authorization to shut down.

## Protect files and state

- For `path`, confirm the launch and check one regular file without transferring it.
  Use the same ownership, cleanup and link checks as downloads.
- `ssh` and `exec` with `--workdir-of` share the launch checks with `path`.
  Verify and enter the real directory in the executing SSH session. Never
  fall back, sync, queue or replay the run environment. Preserve the terminal
  or command streams and release entry locks on exec.
- Download only regular files and directories. Resolve symlinks and require
  targets strictly inside the run's work directory. Reject escapes and devices.
- `clean` needs explicit IDs and confirmation. Record a tombstone and erase
  private payloads for terminal runs. Fence unstarted preparations and canceled
  admissions with durable `no_start_at` even for missing or empty roots.
  Reject nonempty unowned roots. Require explicit `--force` for dead, lost or
  unreachable records. Local cleanup cannot prove remote deletion.
- Under the project lock rule out a live Supervisor and same-boot group even
  with force. Remove only the private `runs/<id>` via `os.OpenRoot`. Preserve
  shared data, cache, neighbors and local downloads. Lost confirmation or
  partial deletion returns exit 3. Allow explicit retries with the same ID.
- Use private SQLite files, one pooled `*sql.DB` per store, WAL/FULL and
  persistent WAL for queues. OS locks own transfers and process lifetimes.

Preserve native SSH authentication and trust. Unix and WSL2 use command-owned
ControlMasters, per-process helper verification and in-memory cloud askpass.
Windows uses paired MSYS2 tools and separate connections. Exercise changes
with the isolated SSH fixture. Keep research jobs and user connections out
of tests.
