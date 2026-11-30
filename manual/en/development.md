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
  exposes thin inline `huh` and plain-terminal primitives (`Select`,
  `MultiSelect`, `Input`, `Confirm`, `ConfirmTypedYes`, `PlainText`, `Secret`,
  `ReadSecretLine`, and `WithNative` stdin serialization); forms and progress
  use stderr, and JSON never prompts.
- `internal/client` owns complete local workflows: **Projects** plans, submits,
  observes, pulls, and cleans runs; **Machines** manages aliases, run modes,
  `ssh-config`, checks, and foreground operations; **Queues** coordinates
  optional machine queues; **Resources** handles AutoDL discovery, acquisition,
  cloning, binding, power, release, and authentication.
- `internal/run` owns execution semantics, `ResolveExecution` (command, `setup`,
  `env`, `shared_dirs`, outputs), cached terminal history, and unified
  stop/clean. `internal/cloud` owns resource requirements, `--pool` priority
  tiers, lifecycle intents, and provider capabilities. `internal/queue` owns
  FIFO admission/policy contracts; `internal/webhook` sends stateless terminal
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
file copying, or process lifetimes. OS locks own sync/copy, Supervisor
lifetimes, and payload deletion. Unified `Clean` verifies ownership and no live
Supervisor (`owner.lock`, `boot_id`, `uid`), records a tombstone or `no_start_at`
fence while erasing private request data, and deletes only `runs/<id>` via
`os.OpenRoot`.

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
bash scripts/build.sh         # Sole complete build (embeds Linux amd64/arm64 runners)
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
assignment, Supervisor loss and runtime limits, `boot_id` recovery,
`wait --pull`, inline failure `log_tail`,
`machine ssh-config`, `check` health, and simulated AutoDL flows without
touching real servers or paid accounts.

Maintainers publish by pushing a `vX.Y.Z` or prerelease tag; the release
workflow runs CI and SSH checks, calls `scripts/build.sh`, attests archives,
and creates the GitHub Release.
