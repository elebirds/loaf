# Keep access to existing work

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/upgrading.md)

Before replacing Loaf, run `loaf version --json`. Check active runs in each project, machine queues and outstanding cloud requests. The [installer](installation.md) replaces the executable and leaves configuration, credentials, databases and remote processes in place.

## Moving from 0.x, development or an RC

Keep the original executable and its data until you have retrieved outputs and resolved any uncertain purchases. There is no import or migration for these builds. An empty history in a new installation says nothing about earlier charges.

**Upgrading from v0.2.1 to v0.3.0 changes all three database formats.** The local schema changes from 6 to 7, remote projects from 5 to 7 and queues from 3 to 6.

1. Finish existing work and check pending cloud requests with the original client.
2. Drain and disable the old machine queue with that client. Wait for its Coordinator to exit before moving an incompatible queue directory aside. Different queues on the same machine can allocate the same GPUs.
3. Use a fresh remote project base for incompatible formats, for example `loaf machine add fresh --ssh lab-gpu --remote-dir '~/loaf-new'`. Changing the base leaves the machine queue in place. Check [storage paths](development.md) before switching.
4. Keep valid TOML and credentials. Correct obsolete settings if validation rejects them. Moving database files between release series cannot convert them.

Keep earlier project databases with their original executable. After draining and disabling an incompatible queue and verifying its Coordinator has exited, preserve the entire `queue-v2` directory under another name, including any SQLite WAL files. Start the new queue only after that.

### Reset incompatible local history

Only reset local history when Loaf identifies an older development database and explicitly suggests a backup. Otherwise preserve the database and use its original client. After the checks above, close all local Loaf processes. Move the directory containing the reported `state.db` (currently `state-v4`) to a backup location, including its WAL and SHM files. Leave the parent `loaf` directory in place.

The next write creates an empty database. Select a machine again with `loaf machine use NAME`. Old run IDs, job keys and cloud receipts remain in the backup.

### Update v0.2.1 scripts for v0.3.0

- Replace `sync` and `upload` with [`push`](guide.md#debug-a-project-remotely). Each checkout gets `<name>-<short ID>/` for editable files and `.loaf/<name>-<short ID>/` for private state and runs. Earlier directories stay in place. Set up shared inputs in the new directory before submitting.
- Replace `run --wait 30m --pull` with a detached submission followed by `loaf wait ID --timeout 30m --pull`. For an unlimited wait and download, use `loaf run --pull`.
- Remove `run --queue`. Ordinary runs join an enabled [machine queue](async.md) automatically. Use `--priority 0` to require queuing or `--direct` to bypass it once.
- Use `loaf status ID --local` for offline inspection. Pass the full run ID to `wait`, `logs`, `pull` and `stop`, even from another project.

## From one formal 1.x release to a newer one

Compatibility starts with **v1.0.0**. Newer formal 1.x clients can manage earlier formal 1.x runs, job keys, queues and cloud requests. Continue with the original ID and local state.

```bash
loaf status ID --local --json
loaf logs ID
loaf pull ID
```

`version` identifies the original client. `client_version` identifies the current one. `compatible` checks the release series and supported formats. Active Supervisors and compatible Coordinators continue running. A feature missing from an older component can require an explicit update.

Unknown formats are rejected before writes. For `VERSION_MISMATCH` compare `expected_version` and `actual_version` and return to the original client. Downgrades and cross-major updates have no compatibility guarantee.
