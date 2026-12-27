# Recover a run

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/troubleshooting.md)

## Did the command start?

Keep the original response and ID. `loaf status ID --json` checks one job. `loaf status ID --local --json` shows the saved binding without SSH. If you only have the job key, use `loaf status --job-key KEY --json` from the submitting project.

| What you see | What to do |
| --- | --- |
| `reason=NOT_SUBMITTED` | Sync or copying failed before launch or enqueue. Fix the cause and submit explicitly. When the local save succeeded the key is available again. Check the original ID with `status ID --local`. Preparations stay out of the history list. |
| `submission=preparing` alone | Preparation may still be in progress. Check the original caller. This alone cannot establish that a new attempt is safe. |
| `JOB_KEY_EXISTS` | Follow `error.existing_run_id`. A different key would create a different task. |
| `JOB_KEY_NOT_FOUND` | Check the original project and local state. If you saved the ID, query it directly. A missing local key cannot rule out a launch. |
| `submission=uncertain`, `SUBMISSION_UNKNOWN` or `QUEUE_ENQUEUE_UNCONFIRMED` | Query the original ID. A disconnect or missing row cannot prove the remote rejected the request. Never resubmit automatically. |
| `WAIT_TIMEOUT`, lost connection or canceled observer | Repeat `wait ID` with your download flags. A command in `next_actions` may already include them. |
| `succeeded` with a download error | Check `pull.missing_paths` and the destination. Retry only `loaf pull ID`. If you used `--into`, keep the same parent. |
| `state_error` | Keep the returned facts and ID. Check local disk space and permissions before relying on saved state. |
| `failed` | Read `exit_code`, `reason` and `log_tail`. Use `loaf logs ID` for more. A dispatch failure can precede any process or log. |

### PROJECT_MISMATCH

Leave the remote directory intact. Check the original submission response before deciding whether to retry.

- **`error.stage=sync` and `data.reason=NOT_SUBMITTED`.** No launch or enqueue request was sent. Choose another storage base as shown below and submit explicitly. Reuse the job key only after a successful local save.
- **`error.stage=observe` or `data.submission=uncertain`.** The job may already have started. Check the saved machine and path with `loaf status ID --local --json`. Restore access to the original binding and query `loaf status ID --json`. Do not resubmit or change keys.

## Lost contact during an operation

| Error | Check before acting |
| --- | --- |
| `STOP_UNCONFIRMED` or `QUEUE_CANCEL_UNCONFIRMED` | Check `loaf status ID --refresh --json`. Cancellation before dispatch reports `stopped` with `QUEUE_CANCELED`. If the job started, check its actual state before another stop. |
| `QUEUE_CONTROL_UNCONFIRMED` | Read `loaf queue --target lab --json` on the same machine. Check capacity, pause state and timer before another edit. |
| `EXEC_UNCONFIRMED` | Foreground execution has no run ID. Inspect the remote files or process first. A lost connection can hide a command that already ran. |
| `CLOUD_UNCONFIRMED` | Keep the request ID and [reconcile the original operation](cloud.md#recover-the-same-request). |

## Fix the cause

- **Input.** Check `loaf help run --json` and `error.issues`. The installed command determines valid flags. For a missing executable, check the noninteractive PATH or pass an absolute path. Run adds a project virtual environment when present.
- **SSH.** Check the saved host, user and port with `loaf machine show lab`. Verify rsync at both ends. Confirm a new static host through `loaf ssh --target lab` after checking its fingerprint. Investigate changed host keys before editing `known_hosts`.
- **Source size.** For `SYNC_TOO_LARGE` during source sync, check `error.detail` for up to five of the largest files. Use `loaf push --dry-run --allow-large --json` to list the full selection locally. [Exclude large inputs or upload them separately](configuration.md). For an explicit upload, preview that upload with `--dry-run --allow-large`.
- **Project directory.** For `PROJECT_BUSY` let the other transfer finish. For a sync conflict or `PROJECT_UNOWNED`, preserve the existing files. To use a new base on a static SSH host, run `loaf machine add fresh --ssh lab-gpu --remote-dir '~/loaf-new'` and select `--target fresh` for new work.
- **SSH working directory.** If `ssh` or `exec` rejects the project, use `loaf exec --cwd '' -- pwd` to enter home explicitly. Check access to the storage base, editable directory and private `.loaf/<project>/` directory. `UNSAFE_PATH` can indicate missing permissions, a symlink or an editable directory whose private state is missing. For `PROJECT_UNOWNED` after a move or remount, restore the original directory and mount or select a fresh storage base. Keep old run files intact.
- **`PUSH_FAILED`.** The editable project may have been partially refreshed. Check write access, free space and file or directory conflicts before pushing again. A failed refresh during `run --push` prevents launch and queue admission.
- **Queue.** Inspect `loaf queue`. Resume paused dispatch with `loaf queue resume`. For `QUEUE_CAPACITY_BUSY`, check waiting and reserved jobs and let conflicting work finish before changing capacity or disabling the queue. For `QUEUE_INVALID_SLOTS` check that slots times GPUs per slot fits the pool. On `QUEUE_IDENTITY_MISMATCH` confirm the actual host before [recovering a clone](async.md).
- **Machine loss.** `HOST_REBOOTED` means the old process has gone. `SUPERVISOR_LOST_CHILD_ALIVE` means work still exists. Stop the original ID if authorized. Cleanup refuses a live process group.
- **Cleanup.** For `CLEAN_UNCONFIRMED` inspect the original ID before an authorized same-ID retry. Use `loaf clean ID --dry-run` for a confirmed `lost` run too. If the host is unreachable, restore access first. An unknown outcome blocks deletion.

## Find where SSH time went

```bash
loaf check --target lab --trace --json
```

Plain `check` leaves the remote installation alone. Look at `error.stage` for the failing step and `trace.stages` for timings. Stages may overlap, so use `trace.total_millis` for elapsed time. `read_retries` and `reconnects` count extra attempts. The trace omits commands and credentials. Check the rest of the machine report before sharing it.

A transient read or download may get one retry. Source sync, launch, foreground execution, stop and deletion are never replayed automatically. After `logs -f` disconnects, use `loaf logs ID -n 30` for a fresh tail. Trace is unavailable on streaming and native SSH commands.

Native Windows uses separate connections, so `masters_established=0` is expected. For mixed SSH tools, check the [MSYS2 root](installation.md). For `UNSAFE_PATH` check reserved names, trailing spaces or dots, case collisions and symlinks. Keep state and credentials on local NTFS with private permissions. Preserve the files while fixing access. WSL uses its own state and credentials. For incompatible state, see [upgrades](upgrading.md).
