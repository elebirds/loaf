# Build and develop Loaf

[Home](../../README.md) · [Command reference](commands.md) · [简体中文](../zh-Hans/development.md)

## Architecture

Loaf is a single-module Go monolith (`go.mod`) with two executables and no
required daemon or API server:

```text
loaf: Kong declarations → command adapters / inline huh prompts / rendering
                        → client.Projects / Machines / Queues / Resources
                        → run / cloud / queue / webhook / sync
                        → OpenSSH / rsync / AutoDL / SQLite state / credentials
                                      │
loaf-runner: short control request ← SSH / rsync (ControlMaster + runner cache)
          → cache/ + shared/ + runs/<id>/work (FICLONE CoW)
          → event-driven Supervisor (process group + SIGUSR1 + runtime cap)
          → on-demand Coordinator (SIGUSR1 + coordinator.pid + GPU slots)
          → project SQLite (.loaf-control-v3) + machine queue SQLite (per release series)
```

The CLI is the shared workflow for people and agents. Only GPU acquisition
(`loaf cloud acquire -i`) uses a focused 4-step inline `huh` prompt flow;
login, machine registration, and destructive confirmations use single inline
prompts. There is no full-screen wizard, dashboard, or cross-command menu.
Configuration is a command-local snapshot; a Resources workflow refreshes its
own settings after an explicit save.

### Responsibilities and dependencies

- `cmd/loaf` composes concrete dependencies and process cancellation (including
  the hidden `__ssh-proxy` helper for `machine ssh-config`). `internal/cli`
  converts declared arguments into typed requests and renders finite results,
  NDJSON streams, stderr progress lines, or native streams. `internal/cli/prompt`
  supplies inline `huh` and plain-terminal input; forms and progress use
  stderr, and JSON never prompts. `command_display.go` only POSIX-quotes
  public argv for display and rejects control bytes; it neither expands shell
  syntax nor reparses the CLI grammar at runtime. Use the argv array in JSON.
- `internal/client` owns complete local workflows: **Projects** plans, submits,
  observes, stops, pulls, and cleans runs, and handles shared uploads;
  **Machines** manages aliases, run modes, `ssh-config`, checks, and
  foreground operations; **Queues** coordinates
  optional machine queues; **Resources** handles AutoDL discovery, acquisition,
  cloning, binding, power, release, and authentication.
- `internal/run` owns execution semantics, `ResolveExecution` (command, `setup`,
  `env`, `shared_dirs`, outputs), cached terminal history, and unified
  stop/clean. `internal/cloud` owns resource requirements, `--pool` priority
  tiers, lifecycle intents, and provider capabilities. `internal/queue` defines
  admission and dispatch contracts; `internal/webhook` sends stateless terminal
  JSON HTTP POSTs; `internal/sync` owns selection, `!pattern` negation, and
  size guardrails (`SYNC_TOO_LARGE`). Consumer-owned interfaces isolate real
  side effects.
- `internal/ssh`, `internal/autodl`, and `internal/credentials` implement
  external boundaries. Unix/macOS/WSL2 use invocation-scoped private OpenSSH
  ControlMasters for both static and cloud targets, per-process runner
  verification caching, and memory askpass for cloud `loaf ssh`.
- `internal/task` holds frozen run locators, metadata, and `--job-key`
  validation. `internal/config` reads TOML, discovers projects, and merges
  preferences. `internal/state/db`, `internal/state/local`,
  `internal/state/receipts`, `internal/state/remote`, and
  `internal/state/queue` use `database/sql` and `modernc.org/sqlite` directly
  without an ORM.
- `internal/remote` owns Linux directories, `FICLONE` CoW snapshots,
  `shared_dirs` mounts, unified `bash` + `exec "$@"` execution, event-driven
  Supervisors, on-demand GPU Coordinators, `status-batch`, `machine-health`,
  output validation (including internal absolute symlinks inside `work`), and
  unified stop/clean. It does not depend on CLI, local configuration, or cloud
  accounts. `cmd/loaf-runner` dispatches control requests, Supervisors, and
  Coordinators.

### Deploy or reuse the Linux runner

`scripts/build.sh` builds Linux amd64 and arm64 runners, compresses them into
`internal/bundle/assets/loaf-runner-linux-*.gz`, and embeds those gzip streams
in the CLI. First deployment streams gzip over SSH, checks the decompressed
length, publishes the executable atomically at its versioned remote path,
and verifies its identity. Loaf sends the raw binary only if the remote
explicitly reports that `gzip` is unavailable.

On a warm target, `run`, queue setup, `sync` and `upload` use the
`loaf-probe-3` shell response to check prerequisites and verify the installed
runner's exact version in one SSH round trip. A verified path skips a
separate deployment probe; rsync, launch, and health reads are separate
operations.

### Submission, state schemas, and cleanup

The client saves the Run ID and frozen binding as `preparing`
before sync; source sync populates `cache/` and creates an independent CoW work
copy (`runs/<id>/work`) under the project lock (committing `sync_state` before
`copyWork`). The client records `uncertain` before sending a launch or enqueue
request, then records acceptance as `submitted` or `queued`, respectively.
An unstarted preparation stays out of history and tag waits. If a response is
lost, observe the same ID rather than replaying the mutation.

SQLite layouts in v1.0:
- **Local database** (`stable-v1/state.db` or `state-v4/state.db`): **schema 5**,
  5 tables (`meta`, `projects`, `runs`, `job_keys`, `cloud_requests`), using a
  pooled `*sql.DB` per store lifecycle.
- **Remote project database** (`.loaf-control-v3/state.sqlite3`): **schema 5**,
  3 tables (`ownership`, `sync_state`, `runs`).
- **Remote machine queue database** (under `~/.local/share/loaf`):
  `queue-stable-v1/state.sqlite3` for formal `1.x` and `queue-v2/state.sqlite3`
  for development and RC. **Schema 3**, 2 tables (`queue_owner`,
  `queue_requests`), with `FileControlPersistWAL`.

SQL transactions cover short metadata updates only; they never span SSH, HTTP,
file copying, or process lifetimes. `internal/state/queue.Store.Reserve`
computes free capacity, selects queued rows in FIFO order
(`ORDER BY sequence, id LIMIT ?`), assigns free GPU slots, and persists
reservations in a single SQLite transaction. The Coordinator launches
after commit.

OS locks own sync/copy, Supervisor lifetimes, and payload deletion.
`Clean` verifies ownership, no live Supervisor, and no live same-boot child
group. It records a tombstone or `no_start_at` fence while erasing private
request data, and deletes only `runs/<id>` via `os.OpenRoot`.

### Formal release compatibility

Starting with formal `v1.0.0`, newer formal `1.x` clients manage earlier formal
`1.x` work through supported wire, record, and database formats. Validate those
formats before checking software compatibility; preserve the origin version and
frozen binding instead of rewriting them. Active Supervisors keep their
original process and binary. Development, `0.x`, and RC state is never imported
or migrated; see [upgrading](upgrading.md).

## Product boundaries

Keep direct execution simple: `loaf run` handles checking, runner deployment,
sync, snapshot preparation, and submission in one step. Inline prompts and
flags call the same typed workflows. Optional FIFO queuing, `--auto-stop`,
`--idle-shutdown`, and stateless webhooks do not authorize experiment retries,
preemption, DAGs, multi-node scheduling, or a central control daemon.

## Development

```bash
go run ./scripts/format.go    # Four-space Go formatting (never standalone gofmt)
go tool depguard ./...        # Package dependency boundaries (depguard.toml)
bash scripts/check.sh         # Format, depguard, unit tests, vet, race, govulncheck, diff check
bash scripts/build.sh         # Sole complete build (embeds gzipped Linux runners)
bash scripts/integration.sh   # Isolated Docker SSH/Linux/credential integration suite
bash scripts/integration.sh -run TestProjectRunWaitSetupAndRecovery
LOAF_V1_COMPAT=1 bash scripts/integration.sh  # Include formal v1 upgrade acceptance
```

When changing CLI grammar in `internal/cli/schema.go` or help copy, regenerate
and verify the bilingual command reference:

```bash
LOAF_UPDATE_MANUAL=1 go test ./internal/cli -run TestCommandReferenceAndExamples
go test ./internal/cli -run 'TestCommandReferenceAndExamples|TestPublicDocumentationLinks|TestPublicJSONContractExamples'
```

The integration fixture runs isolated Docker SSH containers with temporary keys
and CPU scripts, exercising real OpenSSH, rsync, `shared_dirs`, `setup` argv
isolation, `FICLONE`, sync size guardrails, cross-project FIFO and GPU slot
assignment, orphan stop and runtime limits, `boot_id` recovery, shared
uploads with `run -e`, `wait --pull` and `--fail-fast`, `stop --tag`, native
SSH config, health summaries, gzip deployment and warm runner reuse.
AutoDL flows use simulated providers.

Maintainers publish by pushing a `vX.Y.Z` or prerelease tag; the release
workflow runs CI and SSH checks, calls `scripts/build.sh`, attests archives,
and creates the GitHub Release.
