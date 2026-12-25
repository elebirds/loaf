# Upgrade without losing access to a task

[Home](../../README.md) · [Installation](installation.md) · [简体中文](../zh-Hans/upgrading.md)

## Update with the installer

Re-run the [installation command](installation.md#one-command-install-or-update)
to replace the installed package with the latest stable public release (set
`LOAF_VERSION` to opt into a specific prerelease/RC).
The installer keeps no older binaries and does not modify configuration,
credentials, task databases, or remote processes. This does not migrate
unsupported development histories; the formal compatibility boundary below
still applies.

## Compatibility starts with the first formal 1.0 release

The compatibility baseline is **`v1.0.0`**, not the development or RC builds
leading up to it. A newer formal `1.x` CLI supports existing operations on work
created by earlier formal `1.x` releases: Runs, job keys, machine queues, and
cloud operation receipts. Original Run IDs, origin software versions, machine
bindings, and frozen output selections remain unchanged.

After updating from `v1.0.0` to a newer formal `1.x` CLI, continue using the
same project and IDs:

```bash
loaf status RUN_ID --json
loaf logs RUN_ID
loaf pull RUN_ID
```

Stopping and cleanup keep their authorization and eligibility requirements.
Older compatible formal Coordinators can keep dispatching their original queue
while a newer CLI queries or submits tasks using the shared operation set. A new
feature unavailable in an older component requires upgrading that component
explicitly; it does not break existing operations.

Software identity is separate from supported JSON, wire, and database formats.
`loaf status ID --local` shows both the Run's origin `version` and the current
`client_version`; `compatible` checks format/series compatibility rather than
exact version-string equality. Helper deployment still verifies the exact
packaged helper at its versioned path. A new control helper never hot-replaces
or restarts an active Supervisor, replays a launch, or rewrites a saved Run
binding.

This promise covers newer formal `1.x` clients managing earlier formal `1.x`
work. Older clients reading newer formats, downgrades, and cross-major upgrades
are outside this policy. Unknown formats fail without overwriting data.

## Formal and development state stay separate

Formal `1.x` builds use the fixed local path `stable-v1/state.db` under the
platform's Loaf state directory. The directory names the supported release
series, not the SQLite schema, so a normal `1.x` update preserves your history.
Run `loaf version --json` to identify the installed build.

Development builds and prereleases (including `v1.0.0-rc.*`) use
`state-v4/state.db` and require matching development software identities for
saved work. The v1.0 SQLite layouts are:

- **Local database** (`stable-v1/state.db` or `state-v4/state.db`): **schema 7**,
  4 tables (`meta`, `projects`, `runs`, `cloud_requests`).
- **Remote project database** (`<remote-project>/.loaf-control-v3/state.sqlite3`):
  **schema 6**, 2 tables (`ownership`, `runs`).
- **Remote machine queue ledger**:
  `~/.local/share/loaf/queue-stable-v1/state.sqlite3` for formal `1.x`,
  `~/.local/share/loaf/queue-v2/state.sqlite3` for development and RC.
  **schema 6**, 2 tables (`queue_owner`, `queue_requests`).

This build refuses development queue schema 5. Use the original binary to
finish and disable the old queue. Once its Coordinator has exited, preserve
the entire old `queue-v2` directory under another name before enabling a new
queue. Changing the project root alone leaves the machine queue in place.

Every database records its formal or development compatibility series. Copying a
development database into the formal directory does not convert it into formal
state; unknown series and schemas are rejected before any write.

Use a fresh managed remote project root when moving from development builds to
formal `v1.0.0`. The formal and development queue ledgers do not coordinate GPU
capacity. Drain and retire the development queue before enabling a formal
queue on the same machine, and keep the old ledger while its Coordinator
still uses it.

## Move from development to formal releases once

This build requires remote project schema 6. Keep the old binary and directory
for schema 5 runs. Choose a fresh remote base for new work with
`loaf machine add NAME --ssh HOST --remote-dir '~/loaf-new'`.

`v0.x`, development, and RC histories are unsupported: no automatic import,
database conversion, legacy adapter, or rebinding is provided. Before replacing
your only development CLI, keep a copy under a versioned filename alongside the
data needed to finish, observe, stop, or retrieve active work and reconcile
uncertain paid cloud operations. A fresh formal history is not evidence that an
earlier cloud allocation did not happen.

Existing `config.toml` and `loaf.toml` files that satisfy the current TOML
format continue to work, and saved credentials are not deleted. Remove any
obsolete pre-1.0 settings if validation flags them. Do not move development
records into the formal store or replace active Supervisors.

## Version mismatch diagnostics

`VERSION_MISMATCH` retains `expected_version` and `actual_version` for
unsupported software pairs. Normal runner operations deploy and verify the
current packaged control helper automatically when needed; read-only previews
never deploy it.
