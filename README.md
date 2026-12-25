# Loaf

[简体中文](README.zh-Hans.md) · [Install](manual/en/installation.md) · [Commands](manual/en/commands.md) · [Releases](https://github.com/elebirds/loaf/releases)

Edit locally, run on a Linux machine, and bring the results back. Loaf uses OpenSSH and rsync. Each run gets its own working copy, log and ID. Close your laptop after submission and the remote process keeps running.

## Try it on an SSH machine

Install the latest stable release on macOS, Linux or WSL2. See [installation](manual/en/installation.md) for Windows, source builds and version selection. This branch may be ahead of the release.

```sh
curl -fsSL https://raw.githubusercontent.com/elebirds/loaf/main/install.sh | sh
```

From the source tree or extracted package, replace `lab-gpu` with a working SSH host. The [CPU example](examples/cpu) runs a shell script and writes `result=42` to `loaf-results/<run-id>/outputs/result.txt`.

```bash
cd examples/cpu
loaf machine add lab --ssh lab-gpu
loaf machine use lab
loaf run --pull
```

## Run your own project

From your project directory, select the saved machine. Have your program write results under `outputs/`.

```bash
loaf machine use lab
loaf exec -- nvidia-smi
loaf run -- python3 train.py
```

Save the returned ID. Use it from any directory with the same local state.

```bash
loaf logs ID -f
loaf wait ID --pull
```

For multiple projects on one GPU, run `loaf queue enable --target lab` once. Ordinary runs from all projects using that remote SSH user will take turns. An agent host can start one `loaf wait ID --pull --json` per session and resume each session when its result arrives.

| I want to… | Start here |
| --- | --- |
| Rent an AutoDL GPU, wait for stock or manage Colab | [Cloud resources](manual/en/cloud.md) |
| Debug, stop a run or retrieve files | [Run guide](manual/en/guide.md) · [Recovery](manual/en/troubleshooting.md) |
| Reuse a dataset, environment or command | [Configuration](manual/en/configuration.md) |
| Share GPUs, send notifications or shut down when idle | [Queues and webhooks](manual/en/async.md) |
| Automate the CLI | [JSON](manual/en/json.md) · [Run Skill](skills/loaf/SKILL.md) · [Cloud Skill](skills/loaf-cloud/SKILL.md) |
| Change or update Loaf | [Development](manual/en/development.md) · [Upgrades](manual/en/upgrading.md) · [MIT license](LICENSE) |
