# Recover a run

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/troubleshooting.md)

## Did the command start?

Keep the original response and ID. `loaf status ID --json` checks one job. `loaf status ID --local --json` shows the saved binding without SSH. If you only have the job key, use `loaf status --job-key KEY --json` from the submitting project.

| What you see | What to do |
| --- | --- |
| `reason=NOT_SUBMITTED` | Sync or copying failed before launch or enqueue. Fix the cause and submit explicitly. When the local save succeeded the key is available again. Check the original ID with `status ID --local`. Preparations stay out of the history list. |
| `submission=preparing` alone | Preparation may still be in progress. Check the original caller. This alone cannot establish that a new attempt is safe. |
| `JOB_KEY_EXISTS` | Follow `error.existing_run_id`. A different key would create a different task. |
| `submission=uncertain`, `SUBMISSION_UNKNOWN` or `QUEUE_ENQUEUE_UNCONFIRMED` | Query the original ID. A disconnect or missing row cannot prove the remote rejected the request. Never resubmit automatically. |
| `WAIT_TIMEOUT`, lost connection or canceled observer | Repeat `wait ID` with your download flags. A command in `next_actions` may already include them. |
| `succeeded` with a download error | Check `pull.missing_paths` and the destination. Retry `loaf pull ID --into ./results` with the intended parent. |
| `state_error` | Keep the returned facts and ID. Check local disk space and permissions before relying on saved state. |
| `failed` | Read `exit_code`, `reason` and `log_tail`. Use `loaf logs ID` for more. A dispatch failure can precede any process or log. |

## Fix the cause

- **Input.** Check `loaf help run --json` and `error.issues`. The installed command determines valid flags. For a missing executable, check the noninteractive PATH or pass an absolute path. Run adds a project virtual environment when present.
- **SSH.** Run `loaf check --target lab --trace --json`. Check the saved host, key, port and trust decision with native SSH. Verify rsync at both ends. For Windows, check the [paired MSYS2 tools](installation.md). An unconfirmed `exec` may already have run.
- **Source.** For `SYNC_TOO_LARGE` inspect `loaf sync --dry-run` and [move large assets](configuration.md). For `PROJECT_BUSY` let the other transfer finish. For `PROJECT_MISMATCH` or `PROJECT_UNOWNED` leave the directory intact. Use a separate storage base, for example `loaf machine add fresh --ssh lab-gpu --remote-dir '~/loaf-new'`, then `--target fresh`.
- **Queue.** Inspect `loaf queue`. Resume paused dispatch with `loaf queue resume`. For `QUEUE_INVALID_SLOTS` check that slots times GPUs per slot fits the pool. On `QUEUE_IDENTITY_MISMATCH` confirm the actual host before [recovering a clone](async.md).
- **Machine loss.** `HOST_REBOOTED` means the old process has gone. `SUPERVISOR_LOST_CHILD_ALIVE` means work still exists. Stop the original ID if authorized. Even forced cleanup refuses a verified live group.
- **Cleanup.** For `CLEAN_UNCONFIRMED` inspect the original ID before an authorized same-ID retry. `clean ID --force --dry-run` previews cleanup of a lost record. When the host cannot be reached, local cleanup cannot prove remote deletion. Preserve a copy of anything you still need.

For a paid operation, keep the request ID and follow [cloud recovery](cloud.md). For incompatible state, see [upgrades](upgrading.md).
