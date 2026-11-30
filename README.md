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
environments, multi-GPU FIFO queuing, background execution, and output retrieval
into one CLI. Run your working files, disconnect while the job continues, and
return to the same task ID for status, logs, and outputs.

## Why Loaf

- **Ready-to-use defaults, minimal setup.** Auto-discovers `.venv`/Conda/CUDA on
  remote machines, caches Python/HF/Torch artifacts, and uses `/root/autodl-tmp`
  automatically on AutoDL.
- **Fast and safe sync.** Excludes secrets and `loaf.toml`, blocks accidental
  large uploads (50 MiB/file, 200 MiB total), creates CoW (`FICLONE`) per-run
  snapshots, and symlinks persistent `shared_dirs` (`.venv`, `data`).
- **One-turn Agent loop.** Structured `--json` responses, `--wait --pull` in a
  single command, automatic 60-line `log_tail` on failure, idempotent `--job-key`,
  and a concise [Agent Skill](skills/loaf/SKILL.md).
- **Multi-GPU FIFO queue & auto-shutdown.** Opt-in per-machine queue with
  automatic `CUDA_VISIBLE_DEVICES` slot assignment, `--idle-shutdown`,
  cloud-API `run --wait --auto-stop` / `wait --auto-stop`, detached remote
  `--auto-stop`, and optional stateless webhooks.
- **AutoDL lifecycle built in.** Multi-tier `--pool` sniping, in-place
  `--clone-from --replace --release-source`, `--no-gpu` data rescue, explicit
  `cloud release`, passwordless `loaf ssh`, and `loaf machine ssh-config --write`
  for native `ssh`/VS Code/Cursor.
- **No daemon required.** Builds on OpenSSH, rsync, and an embedded Linux helper.

## Get started

[Install Loaf](manual/en/installation.md) on macOS, Linux, or WSL2; native Windows
x64 is a preview target. Have a Linux machine reachable via SSH—or an AutoDL
account.

Install the current `v1.0.0-rc.2` release candidate (once formal `v1.0.0` is
published, omitting `LOAF_VERSION` installs the latest stable release):

```sh
# macOS / Linux / WSL
LOAF_VERSION=v1.0.0-rc.2 curl -fsSL https://raw.githubusercontent.com/elebirds/loaf/main/install.sh | sh
```

```powershell
# Native Windows (preview)
$env:LOAF_VERSION = "v1.0.0-rc.2"; irm https://raw.githubusercontent.com/elebirds/loaf/main/install.ps1 | iex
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
loaf run --wait 10s --pull
```

The task finishes with `succeeded` and downloads
`loaf-results/<run-id>/outputs/result.txt` containing `result=42`.

### Human AutoDL workflow

Snipe a GPU across a price-tiered pool, connect native SSH/IDE tools, rescue or
clone when stock changes, and shut down automatically after overnight jobs:

```bash
loaf cloud login --prompt main --default
# Interactive inline flow:
loaf cloud acquire -i
# Or direct multi-tier snipe (inspect region IDs via `loaf cloud catalog region`):
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' \
  --region west-B,beijing-D --image IMAGE_ID --continuous -y

# Export ~/.ssh/config.d/loaf for VS Code Remote, Cursor, and native `ssh gpu`
loaf machine ssh-config --write
loaf ssh --target gpu

# Out of stock on restart? Boot without GPU to rescue data, or clone & replace:
loaf cloud start gpu --no-gpu -y
loaf cloud acquire gpu --clone-from gpu --replace --release-source -y

# Pull outputs then stop the cloud instance via AutoDL API, or run an overnight queue:
loaf run --target gpu --wait 2h --pull --auto-stop -- python3 train.py
loaf queue enable --target gpu --slots 4 --idle-shutdown 15m --webhook https://hooks.example/loaf
loaf run --target gpu --queue -- python3 train.py
```

### Coding Agent 1-turn loop

Give your coding agent the standalone [Loaf Skill](skills/loaf/SKILL.md). Agents
check GPU/disk health, submit with idempotent `--job-key`, wait, and pull outputs
or inspect inline failure tracebacks in one structured call:

```bash
loaf check --target gpu --json
loaf run --target gpu --tag sweep --job-key lr-1e-4 --wait 30m --pull --json -- python3 train.py --lr 1e-4
loaf wait --tag sweep --pull --auto-stop --json
```

Failed or host-rebooted (`lost`) tasks automatically include the last 60 lines
in `data.log_tail`. Discover any command's flags with `loaf help <cmd> --json`;
see the [JSON reference](manual/en/json.md) and [command list](manual/en/commands.md).

## Compatibility

Compatibility begins with formal `v1.0.0`: newer formal `1.x` clients manage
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
