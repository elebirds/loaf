# Loaf

**Code here. Run anywhere.**

[![CI](https://github.com/elebirds/loaf/actions/workflows/ci.yml/badge.svg)](https://github.com/elebirds/loaf/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/elebirds/loaf?include_prereleases)](https://github.com/elebirds/loaf/releases)
[![MIT License](https://img.shields.io/github/license/elebirds/loaf)](LICENSE)

[简体中文](README.zh-Hans.md) · [Install](manual/en/installation.md) · [Commands](manual/en/commands.md) · [Releases](https://github.com/elebirds/loaf/releases)

Loaf is a lightweight, local-first remote compute CLI for developers, researchers and coding agents. Keep your editor on your laptop and run your code on a lab server or cloud GPU. Close your laptop after submission, then come back to the same run ID for logs and results.

## Why Loaf

- **Let Loaf wait for an AutoDL GPU.** Wait for a card on your original instance or rent a new machine within your budget. Connect with native SSH, VS Code or Cursor.
- **Share one GPU across projects.** Enable the queue once and let agents submit from their own directories. Jobs take turns on one card or split across slots on a multi-GPU machine.
- **Keep runs isolated and reuse your environment.** Each run gets its own copy of the code. Edit and resubmit without changing a running job. Use `shared_dirs` to reuse a project's `.venv` and datasets across runs.
- **Use the SSH setup you already have.** Loaf syncs changes with OpenSSH and rsync, filters common secret files and limits large uploads by default. The CLI bundles the Linux runner, so there's no daemon to install.

## Install

**macOS, Linux or WSL2**

```sh
curl -fsSL https://raw.githubusercontent.com/elebirds/loaf/main/install.sh | sh
```

**Native Windows x64 (preview) · PowerShell**

```powershell
irm https://raw.githubusercontent.com/elebirds/loaf/main/install.ps1 | iex
```

The installer selects the latest stable release. Run `loaf version --json` and use the README, examples and manuals next to that executable. To follow this branch exactly, [build it from source](manual/en/development.md). See [installation](manual/en/installation.md) for paths and Windows dependencies.

> **Using v0.2.1?** In your own project, use `run --wait 30m --pull` to wait up to 30 minutes for results. For a shared GPU, pass `--queue` on each run after enabling the queue. Plain `run` defaults to direct execution in [v0.2.1](https://github.com/elebirds/loaf/blob/v0.2.1/manual/en/async.md).

## Try it on an SSH machine

Start in the installation directory (`~/.local/share/loaf/cli` by default on macOS and Linux) or the source tree. Replace `lab-gpu` with a Linux host you can reach over SSH and run the [CPU example](examples/cpu).

```bash
cd examples/cpu
loaf machine add lab --ssh lab-gpu
loaf machine use lab
loaf run --pull
```

Look for `result=42` in `loaf-results/<run-id>/outputs/result.txt`. You can also try a [script with environment variables](examples/script) or [train a PyTorch model and verify it locally](manual/en/guide.md#try-the-bundled-projects).

## Get a GPU on AutoDL

If your existing instance is out of stock, [wait for a GPU on the original host](manual/en/cloud.md#wait-for-gpus-on-the-original-standard-host) to keep your environment and data. For a new rental, set a whole-instance hourly cap for each model in order of preference. This example prefers an RTX 4090 at up to ¥2.60, then an RTX 4090D at up to ¥2.20.

```bash
loaf cloud login --prompt main --default
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2'
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --wait 30m -i
```

`search` only checks stock. `acquire` prompts you to choose an image and confirm the cost, then waits up to 30 minutes for stock. Once ready, use `loaf ssh --target gpu` or [connect your editor](manual/en/guide.md#connect-your-editor).

## Run your own project

From your project directory, select the saved machine. For the AutoDL example above, replace `lab` with `gpu`. Have your program write results under `outputs/`.

```bash
loaf machine use lab
loaf exec -- nvidia-smi
loaf run -- python3 train.py
```

Save the returned ID. In a shell script, replace the last line with `id=$(loaf run -q -- python3 train.py)`. Use it from any directory with the same local state.

```bash
loaf logs ID -f
loaf wait ID --pull
```

For occasional [remote debugging](manual/en/guide.md#debug-a-project-remotely), use `loaf push` and open the printed directory in your editor or with `loaf ssh`. Both `run` and `run --push` execute a private copy of local sources. Only `--push` also refreshes the editable project before submission, overwriting matching files.

To inspect the [original run directory](manual/en/guide.md#inspect-a-run-in-place), use `loaf exec --workdir-of ID -- ls` or open a terminal with `loaf ssh --workdir-of ID`. Edits affect the original files.

## Work with a coding agent

For a short job, submit, wait and download successful outputs in one call. Check `data.status` for the outcome. On failure, `data.log_tail` includes up to 60 lines of available logs.

```bash
loaf run --target lab --pull --json -- python3 train.py
```

### Two projects on one GPU

Run `loaf queue enable --target lab` once for the machine and remote SSH user. Each agent submits from its own project. Explicit `--priority 0` keeps the default priority and requires a queue. A job key prevents duplicate submissions within one project, so both projects can use `baseline`.

```bash
loaf run --target lab --priority 0 --job-key baseline --json -- python3 train.py
```

After acceptance the host saves each session's `data.run_id` and the agent can pause. Using the same local state, the host runs `loaf wait ID --pull --json` in the background for each ID. Results go back to the original project and the host resumes only the matching session. This needs no model polling or public webhook. See the [queue guide](manual/en/async.md) for GPU assignment, priority and idle shutdown.

Evaluate a checkpoint from another checkout without downloading it. Use [`loaf path` and `run --on-run`](manual/en/guide.md#reuse-a-remote-file-across-projects) with the training ID.

## Documentation

Commands, JSON and the local database schema can change during 0.x. Read [upgrading](manual/en/upgrading.md) before replacing a client that manages active work or resetting local history.

| I want to… | Start here |
| --- | --- |
| Rent an AutoDL GPU, wait for stock or manage Colab | [Cloud resources](manual/en/cloud.md) |
| Debug, stop a run or retrieve files | [Run guide](manual/en/guide.md) · [Recovery](manual/en/troubleshooting.md) |
| Reuse a dataset, environment or command | [Configuration](manual/en/configuration.md) |
| Share GPUs, send notifications or shut down when idle | [Queues and webhooks](manual/en/async.md) |
| Automate the CLI | [JSON](manual/en/json.md) · [Run Skill](skills/loaf/SKILL.md) · [Cloud Skill](skills/loaf-cloud/SKILL.md) |
| Contribute to Loaf | [Build and test](manual/en/development.md) · [MIT license](LICENSE) |
