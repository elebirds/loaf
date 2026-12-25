# Working on Loaf

Loaf lets people and coding agents find a machine, send local code and collect
results. Several projects can share one GPU. The host can wait for a run ID and
resume its own session. Leave workload logic and session management to the caller.

## Choose the smallest useful change

- Start from a real user action. Extend one existing workflow and keep one owner
  for each fact. Prefer direct control flow, mature tools and fewer steps. Add
  state, abstractions or recovery machinery only for a concrete need.
- Reuse OpenSSH, rsync and the user's environment. Direct execution needs no
  Coordinator, daemon or database service. Queueing and stateless webhooks are
  optional. Keep experiment retries, preemption, DAGs, multi-node scheduling
  and Agent orchestration outside Loaf.
- Put dependency wiring in `cmd/`, parsing and rendering in `internal/cli`,
  and project, machine, queue and resource workflows in `internal/client`.
  Domain packages own policy. Use consumer-owned interfaces for side effects.
  Keep CLI and i18n out of run and remote code, and local config and transport
  out of remote code. Read configuration per command. Resources may refresh
  after an explicit save.

## Keep commands predictable

Use composable commands with discoverable flags, actionable errors and explicit
next actions. Preserve literal argv, explicit zero, false and empty overrides,
public JSON keys, error codes and stream behavior when extending a command.
Keep the English and Simplified Chinese catalogs aligned. The CLI must be usable
without a Skill.

Use inline `huh` prompts only for opted-in acquisition choices, machine input,
login and confirmations. Prompts fill the same typed input as flags. `-i` never
implies `--yes`. JSON never prompts. Native authentication and login retain
their own input contracts. Bare root and cloud show offline help. Queries stay
finite even with `-i`. Keep run, observation, pulls, queues and webhooks direct.

## Protect work and data

- Keep the run ID and original binding through submission, queueing and
  observation. Report remote facts, query errors and local save failures
  separately. Canceling observation leaves accepted work running.
- Reads can be retried. Never automatically replay a possibly accepted launch,
  payment, stop or deletion. Preserve uncertain requests. Require explicit
  authority for paid actions, shutdown and deletion. Use verified identities
  and the existing confirmations. Keep private values out of output,
  notifications and synced files.
- Commit related state changes in one short SQLite transaction. Keep network
  operations, file copies and process lifetimes outside it.
- Compatibility begins with formal `v1.0.0`. Newer formal 1.x clients manage
  older formal 1.x work through supported formats. Preserve origin versions,
  bindings and active Supervisors. Reject unknown formats before writes.
  Keep old binaries and data for development, 0.x and RC work. Do not add
  migration or compatibility layers for unreleased changes.

## Follow the affected path

1. Read `git status --short`, the diff, nearest `AGENTS.md`, callers and tests.
   Preserve unrelated work. Do not reset or clean the checkout.
2. Read the relevant contracts, including when editing callers outside the
   owning directory.

   | Change | Read |
   | --- | --- |
   | CLI, configuration or output | [Guide](manual/en/guide.md), [configuration](manual/en/configuration.md), [JSON](manual/en/json.md) |
   | Execution, state, transport, queue or webhooks | [Remote rules](internal/remote/AGENTS.md), [queue guide](manual/en/async.md) |
   | Accounts, resources or providers | [Cloud rules](internal/cloud/AGENTS.md), [cloud guide](manual/en/cloud.md) |
   | Builds or upgrades | [Development](manual/en/development.md), [installation](manual/en/installation.md), [upgrading](manual/en/upgrading.md) |

3. Update affected callers, tests, examples, READMEs, bilingual manuals and
   relevant Skills. Regenerate command references after grammar or help changes
   with `LOAF_UPDATE_MANUAL=1 go test ./internal/cli -run TestCommandReferenceAndExamples`.
   Keep generated build assets and ignored `docs/` out of Git and public dependencies.
4. Use reviewed `mise.toml` or PATH tools. Check `command -v` before diagnosing
   a missing runtime. Format Go with `go run ./scripts/format.go -- path.go directory/`
   (four spaces). Start with affected tests. Use `scripts/check.sh` or
   `scripts/integration.sh` as warranted. Exercise real failure paths for process
   and billing changes. Use `scripts/build.sh` for a complete binary and run it
   when behavior needs checking. For prose, inspect the diff, links and
   `git diff --check`.
5. Report the result, checks and remaining limitations. Commit, push, tag,
   publish or use real servers, paid resources or Agent sessions only when
   authorized. Use English `type(module): description` subjects and English
   bodies for authorized commits.
