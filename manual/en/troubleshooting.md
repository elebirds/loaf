# Recover the same operation

[Home](../../README.md) · [Command reference](commands.md) · [简体中文](../zh-Hans/troubleshooting.md)

## Correct local input before connecting

```bash
loaf help machine add --json
loaf help run --json
```

Use `error.argument` and `error.reason` to locate input problems. When
`error.issues` is present, fix all listed local issues together.
`error.help_command` is an argv array for the matching help page; it never
replays a failed mutation. Help and version remain available even when unrelated
configuration has errors, so no login, credential access, or SSH connection is
needed to inspect syntax.

Without `-i`, commands never open prompts, even on a TTY. Supply missing values
via flags or configuration, or pass `-i` for inline human prompts. Explicit
`0s`, `0`, `false`, and allowed empty strings differ from omission: `--wait 0s`
disables waiting, whereas `status --limit 0` is out of range. Input errors omit
argument values and config excerpts.

## Common v1.0 errors and recoveries

| Code / Condition | Meaning & next step |
| --- | --- |
| `SYNC_TOO_LARGE` | Selected files exceed the sync guardrail (default 50 MiB/file or 200 MiB total). Inspect the top-5 largest files printed in the error, exclude large assets in `loaf.toml` (`[sync] exclude`), move persistent datasets/venvs to `shared_dirs`, or pass `--allow-large` once. |
| `status: "lost"`, `reason: "HOST_REBOOTED"` | The remote host rebooted (`boot_id` changed) while the task was running. Loaf auto-converged it to terminal `lost`, freed any queue slot, and attached up to 60 lines in `log_tail`. Inspect `logs` or clean with `loaf clean <id> -y`. |
| `JOB_KEY_EXISTS` | That `--job-key` was already claimed in this project. Use `loaf status ID --json` with `error.existing_run_id`. If only the key is available, run `loaf status --job-key KEY --json`. |
| `SUBMISSION_UNKNOWN` / `STOP_UNCONFIRMED` / `CLEAN_UNCONFIRMED` (exit 3) | Confirmation was lost over SSH. Never start a replacement run; query the same `run_id` (`loaf status <id> --json`) or retry the same explicit `clean` ID. |
| Dead/destroyed cloud machine in history | `loaf status` serves cached terminal runs locally without SSH (use `--refresh` to force a live query). To clean a non-terminal or stuck record whose machine is permanently gone, run `loaf clean <id> --force -y`. |
| `QUEUE_IDENTITY_MISMATCH` after cloning a container | Run `loaf queue reset --target <alias>` (or re-run `loaf queue enable`) to rebind the new container identity and clear stale slot reservations. |
| `NO_STOCK` on `loaf cloud start <alias>` | Follow the returned `next_actions`: boot in low-cost maintenance mode with `loaf cloud start <alias> --no-gpu -y` to rescue data, or clone onto an available machine in place with `loaf cloud acquire <alias> --clone-from <alias> --replace --release-source -y`. |
| `CLOUD_UNCONFIRMED` (exit 3) | Paid or power request confirmation was lost. Check the provider console, inspect `loaf cloud requests <request-id>`, and reconcile with `loaf cloud reconcile` before acquiring again. |

## Diagnose transport without replaying an operation

```bash
loaf check --trace --json
loaf pull <run-id> --trace --json
```

`--trace` adds a bounded `trace` object to a finite JSON result, including stage
timings, connection resolutions, private ControlMasters established, reconnects,
and read retries. Human traces go to stderr. Collection is opt-in and omits
commands, endpoints, request bodies, passwords, tokens, and environment values.

Timings may be nested, so do not sum them. On Unix, macOS, and WSL2, Loaf uses
command-scoped private ControlMasters for **both static and cloud targets** and
caches remote runner verification per target within a CLI invocation; details
stop at 512 events with `truncated: true` while counters stay complete.
`check --trace` stays read-only remotely unless `--runner` is explicit. Trace is
not supported on following streams (`logs -f`), foreground `exec`, `ssh`,
`forward`, or `cloud search --watch`.

### Native Windows and WSL

On native Windows, `masters_established` stays zero because independent SSH
connections are intentional. A missing or mixed tool error requires MSYS2
`openssh` and `rsync` in one installation; set `LOAF_MSYS2_ROOT` to its root
(e.g. `C:\msys64`), not `usr\bin`. Use forward slashes in SSH config paths,
quote spaces, and keep host-key verification enabled.

Downloads reporting `UNSAFE_PATH` may contain Windows reserved names, trailing
spaces/dots, case collisions, reparse points, or unsupported links. Use
compatible output names or a Linux filesystem in WSL. Keep state and credentials
on local NTFS with private ACLs; preserve rejected stores when fixing
permissions. WSL uses separate Linux state and credentials.

## Interpret connection evidence

Connection failures include a stable `error.stage` (`cloud_connection`,
`ssh_connect`, `runner_verify`, `sync`, `launch`, `observe`, `pull`) alongside
the error code and safe failure classification:

- **Unknown host key:** Provider-backed connections accept new keys via
  `accept-new` during the original call. Static targets keep their OpenSSH
  policy; run `loaf ssh --target lab` when a first-use confirmation is needed.
- **Changed host key:** Investigate before changing `known_hosts`; Loaf never
  deletes existing host keys automatically.
- **Authentication or config error:** Inspect `loaf machine show lab` and your
  SSH user, key/agent, or config. Do not publish raw SSH diagnostics.
- **Timeout or disconnect:** Run `loaf check` for fresh evidence. An
  `EXEC_UNCONFIRMED` (exit 3) result requires checking remote effects before
  repeating a foreground command.

To share diagnostics safely, export the allowlisted `loaf check --report <path>`
file; ordinary `check --json` includes tool paths and live health details.

Finite read-only probes, status/log queries, output checks, and downloads make
at most one extra attempt after a recognized transient transport failure.
Authentication, host-key, configuration, and path failures are not retried.
Live `logs -f` streams are not restarted after partial output; query
`loaf status <id>` or read a fresh tail with `loaf logs <id>` after a
disconnect. Source sync, runner upload, submission, stop, cleanup, and
foreground commands are never automatically replayed.

For missing source files, run `loaf sync --dry-run` to inspect Git, default, and
`sync.exclude` rules (remember `!pattern` can re-include non-secret defaults,
while `loaf.toml` and secrets are always excluded). For a failed command, check
`data.log_tail` or `loaf logs <id>`.
