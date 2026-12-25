# Loaf

**Code here. Run anywhere.**

[![CI](https://github.com/elebirds/loaf/actions/workflows/ci.yml/badge.svg)](https://github.com/elebirds/loaf/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/elebirds/loaf?include_prereleases)](https://github.com/elebirds/loaf/releases)
[![MIT License](https://img.shields.io/github/license/elebirds/loaf)](LICENSE)

[English](README.md) · [简体中文](README.zh-Hans.md)

Loaf is a lightweight, local-first remote compute CLI for developers,
researchers, and coding agents. Keep your editor and workflow on your laptop;
put the compute on a lab server or cloud GPU.

Loaf brings cloud GPU acquisition, SSH access, fast code sync, persistent
environments, multi-GPU queuing, background execution, and output retrieval
into one CLI. Run your working files, disconnect while the job continues, and
return to the same task ID for status, logs, and outputs.

## Why Loaf

- **Ready-to-use defaults, minimal setup.** Reuses the shared project `.venv`
  and Python/HF/Torch caches on remote machines, and uses `/root/autodl-tmp`
  automatically on AutoDL.
- **Fast and safe sync.** Excludes secrets and `loaf.toml`, blocks accidental
  large uploads (50 MiB/file, 200 MiB total), creates CoW (`FICLONE`) per-run
  snapshots, and symlinks persistent `shared_dirs` (`.venv`, `data`). Treat
  shared directories as read-only during concurrent runs.
- **One-turn Agent loop.** Structured `--json` responses, `--pull` in a
  single command, automatic 60-line `log_tail` on failure, idempotent `--job-key`,
  and a concise [execution Skill](skills/loaf/SKILL.md).
- **Multi-GPU queue & auto-shutdown.** Opt-in per-machine queue with
  automatic `CUDA_VISIBLE_DEVICES` assignment. FIFO by default. Higher
  `--priority` values go first among waiting runs.
  Cap a run with `--max-runtime`, or shut down an empty queue with
  `--idle-shutdown`.
- **AutoDL lifecycle built in.** Multi-tier `--pool` sniping, in-place
  `--clone-from --replace --release-source`, `--no-gpu` data rescue, explicit
  `cloud release`, passwordless `loaf ssh`, and `loaf machine ssh-config --write`
  for native `ssh`/VS Code/Cursor.
- **No daemon required.** Builds on OpenSSH, rsync, and an embedded Linux helper.

## Get started

[Install Loaf](manual/en/installation.md) on macOS, Linux, or WSL2; native Windows
x64 is a preview target. Have a Linux machine reachable via SSH—or an AutoDL
account.

The current development target is `v0.2.1`. The installer selects the latest
published release. Set `LOAF_VERSION` to pin a specific release tag.

```sh
# macOS / Linux / WSL
curl -fsSL https://raw.githubusercontent.com/elebirds/loaf/main/install.sh | sh
```

```powershell
# Native Windows (preview)
irm https://raw.githubusercontent.com/elebirds/loaf/main/install.ps1 | iex
```

The installer verifies the download, replaces its installed package, and adds it
to user PATH without retaining old binaries. OpenSSH and rsync are still
required locally.

### Quick CPU example

The archive and source tree both include a small CPU example. Replace `lab-gpu`
with your SSH Host alias and run:

```bash
cd examples/cpu
loaf machine add lab --ssh lab-gpu
loaf machine use lab
loaf run --pull
```

The task finishes with `succeeded` and downloads
`loaf-results/<run-id>/outputs/result.txt` containing `result=42`.

### Human AutoDL workflow

Rent a GPU from a price-tiered pool, connect native SSH/IDE tools, and recover
when stock changes. Use source release and auto-shutdown only when intended:

```bash
loaf cloud login --prompt main --default
# Read stock once. Add --watch 10m to monitor without renting.
loaf cloud search --gpu-model 'RTX 4090'
# Interactive inline flow:
loaf cloud acquire -i
# Or direct multi-tier snipe (inspect region IDs via `loaf cloud catalog region`):
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' \
  --region west-B,beijing-D --image IMAGE_ID --wait forever -y

# Export ~/.ssh/config.d/loaf for VS Code Remote, Cursor, and native `ssh gpu`
loaf machine ssh-config --write
loaf ssh --target gpu

# Manage an existing AutoDL Standard instance. Each -i asks for confirmation.
loaf cloud start gpu --wait-gpu 2h --wait 2m -i
loaf cloud resize gpu --data-disk 200GB --quote
loaf cloud resize gpu --data-disk 200GB --restart --wait 3m -i
loaf cloud stop --run RUN_ID -i  # Check a finished run's original instance

# Other choices when out of stock. Releasing the source deletes it permanently.
loaf cloud start gpu --no-gpu -y
loaf cloud acquire gpu --clone-from gpu --replace --release-source --max-compute-hourly-price 3.00 -y

# Dedicated instance. Pull results, then request shutdown if Loaf is idle.
loaf run --target gpu --pull --auto-stop -- python3 train.py

# Enable the queue once for the remote SSH user. Add --direct for a one-off bypass.
loaf queue enable --target gpu --slots 4 --idle-shutdown 15m
loaf run --target gpu -- python3 train.py
loaf run --target gpu --priority 10 -- python3 check.py
```

On a dedicated Standard pay-as-you-go instance, combine a run limit, shutdown on completion and an AutoDL deadline. The deadline can interrupt every job and download. See [shutdown options](manual/en/async.md).

```bash
loaf run --target gpu --direct --max-runtime 5h45m --auto-stop --shutdown-after 6h -- python3 train.py
loaf cloud info gpu
loaf cloud stop gpu --extend 1h -i
```

### Two projects on one GPU

[Set up a single slot](manual/en/async.md#share-one-gpu-across-projects) and let each agent submit from its own project. The host saves each session and its run ID. Using the same local state, it can run `loaf wait RUN_ID --pull --into ./results --json` per ID from one directory and resume each session when its result arrives. No public webhook endpoint is required.

### Coding Agent 1-turn loop

Give your coding agent [loaf](skills/loaf/SKILL.md) for execution and
[loaf-cloud](skills/loaf-cloud/SKILL.md) only when it needs to manage AutoDL.
On a configured machine, submit, wait and download in one call.

```bash
loaf run --target gpu --pull --json -- python3 train.py
```

`run --pull` waits for completion. For a local deadline, submit with `run` and then use `loaf wait RUN_ID --timeout 30m --pull`.
After a timeout, continue with `loaf wait RUN_ID --pull --json` from any directory using the same local state.
Use `loaf pull ID` to download one run later. Add `--into DIR` to download to `DIR/<run-id>`.
`loaf status` lists local project history offline. Check one run with `loaf status ID` or view the machine queue with `loaf queue list`.
If you submitted with a job key and only have that key, use
`loaf status --job-key KEY --json` to get the original ID and status together.
If a sync fails with `data.reason = "NOT_SUBMITTED"`, fix the reported problem
before submitting a new run. An uncertain submission needs a check of the
original ID with `loaf status ID --json`. See [submission recovery](manual/en/guide.md#recover-from-a-failed-submission).

Single-run results include up to 60 available log lines in `data.log_tail` on failure or loss. Lists and successful waits omit logs. Use `loaf logs ID` to read logs or add `-f` to follow live output. See
`loaf help <cmd> --json`, the [JSON reference](manual/en/json.md), and the
[command list](manual/en/commands.md).

## Compatibility

During `0.x`, commands and JSON responses can change without compatibility aliases.
Check your scripts against the [CLI reference](manual/en/commands.md) and [JSON guide](manual/en/json.md) when upgrading.

Starting with formal `v1.0.0`, newer formal `1.x` clients manage
earlier formal `1.x` work through supported formats. Development, `0.x`, and RC
state is not imported or migrated. Read [upgrading](manual/en/upgrading.md)
before replacing a development CLI used by active work.

## Documentation

- [Command reference](manual/en/commands.md) · [Usage guide](manual/en/guide.md)
- [Queues and webhooks](manual/en/async.md) · [AutoDL resources](manual/en/cloud.md)
- [Configuration](manual/en/configuration.md) · [JSON reference](manual/en/json.md)
- [Installation](manual/en/installation.md) · [Troubleshooting](manual/en/troubleshooting.md)
- [Upgrading](manual/en/upgrading.md) · [Development](manual/en/development.md)

## License

[MIT](LICENSE).
