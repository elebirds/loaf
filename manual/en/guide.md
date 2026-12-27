# Run a project on a Linux machine

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/guide.md)

## Connect once

Use an SSH host that already works in your terminal. From the directory you want to run, give the connection a short name and select it.

```bash
loaf machine add lab --ssh lab-gpu
loaf machine use lab
loaf check
```

`--ssh` also accepts a quoted command such as `'ssh -p 2222 user@host'`. Set the storage base with `machine add --remote-dir '~/projects'`. A saved machine is available to all local projects. Each project remembers its own choice. Use `--target lab` for a single call.

`loaf check` reports the OS, tools, CPU, RAM, available disk space and GPU readings, including process counts when available. It also searches common installation directories, so a detected tool may need its absolute path in `exec` or `run`. Add `--runner` to verify or install the embedded helper. Ordinary runs handle this automatically. For a rented machine see [Cloud](cloud.md).

Use `loaf machine add -i` for guided input or paste an SSH command with an identity file path, port, jump host or `-F` config. Inspect the saved destination with `loaf machine show lab`. To update an existing alias, repeat `machine add` with `--replace`.

## Connect your editor

Preview the saved machines, then export their aliases if you want to use native `ssh`, `scp`, VS Code Remote SSH or Cursor.

```bash
loaf machine ssh-config
loaf machine ssh-config --write
```

The second command writes `~/.ssh/config.d/loaf` and adds an Include to `~/.ssh/config`. Select the alias in your editor. For an AutoDL alias such as `gpu`, try `ssh gpu` in your terminal first. Loaf resolves the instance's current host and port through an SSH proxy. Native clients still need the private key corresponding to the authorized public key.

`loaf machine remove lab` removes the alias and its managed block while retaining saved runs and remote files.

## Debug a project remotely

Work locally as usual. When you need an editable copy on the machine, run these commands from your local project.

```bash
loaf push
loaf exec -- ls
loaf ssh
```

Open the directory printed by `push` in your editor. With `~/projects` as the storage base, the [selected local files](configuration.md) keep their original structure in a directory such as `~/projects/vision-17bc1a2d3e4f/`. Loaf keeps its database, cache, logs and run copies separately under `~/projects/.loaf/vision-17bc1a2d3e4f/`.

After the first successful source push, `loaf ssh` and `loaf exec` from this checkout default to the editable directory on that machine. Until then they start in the remote home, even after a run or a data upload. If Loaf cannot verify or enter the pushed directory, it stops [before running the command](troubleshooting.md). Use `loaf exec --cwd '' -- pwd` to select home explicitly. Native SSH and editor connections keep their usual defaults.

**Both forms of `run` execute a private copy of selected local sources.** A helper you create only in the remote editor stays out of that copy.

| Command | Effect on the editable directory |
| --- | --- |
| `loaf run -- python3 train.py` | Leaves your remote source edits alone. |
| `loaf run --push -- python3 train.py` | Also refreshes editable files from the same upload once, before launch or queue admission. |
| `loaf push` | Refreshes editable files without submitting a job. |

Before refreshing, `loaf push --dry-run` lists the local selection offline. It cannot see remote edits. After a source push, compare a file you edited on the machine with the local version from the same project root.

```bash
loaf exec -- diff -u train.py - < train.py
```

This sends the local file to `diff` on the machine. It leaves both files intact. Exit 1 from `diff` means they differ. Lines marked `-` are remote and `+` are local.

A refresh overwrites matching files. Delete `train.py` remotely and the next push restores it if still selected locally. Delete it locally and the remote file stays. Save remote edits you need with Git or `scp` before pushing again. If a refresh fails, some files may already have changed and submission stops. If submission fails later, the refresh remains in place.

Source pushes skip [shared directories](configuration.md#upload-shared-inputs-once). Upload declared data separately with `loaf push ./data data` and set up the remote environment yourself. At launch Loaf creates any missing declared directories and links them into the run.

## Inspect the machine or run local code

| Need | Command | Effect |
| --- | --- | --- |
| Check a remote tool | `loaf exec -- nvidia-smi` | Foreground without sync, a run ID or a queue slot. |
| Open a terminal | `loaf ssh` | Native interactive SSH. |
| Expose a remote server locally | `loaf forward 6006 --local-port 16006` | Keeps a loopback tunnel open in the foreground. |
| Submit and disconnect | `loaf run -- python3 train.py` | Syncs this project, makes a private copy and returns the accepted ID. |
| See the outcome now | `loaf run --wait -- python3 test.py` | Waits through any queue and execution. |
| Bring back results too | `loaf run --pull -- python3 train.py` | Waits and downloads on success. |

`exec --cwd DIR` selects a remote working directory. Exec and Run start with the noninteractive SSH PATH. Run also uses the [project environment](configuration.md). Put setup steps in the entry script. Run `loaf run -- bash train.sh` to use the local script you just edited.

The first submission can take longer while the runner and project files transfer. Later calls update a cache. Each run uses its own copy, so editing a local file and submitting again leaves the previous copy alone. Concurrent submissions to one project wait for the copy in progress. For ordering across projects, enable a [machine queue](async.md).

### Capture a run ID in a script

```bash
id=$(loaf run -q -- python3 train.py) && loaf wait "$id" --json
```

`-q` (`--quiet`) prints just the ID and a newline once the queue or runner accepts a detached submission. Progress goes to stderr. A failed submission leaves stdout empty and reports any known ID on stderr. Check that ID before retrying. For structured recovery, use `run --json`. Combining `-q` with `--json`, `--wait`, `--pull` or `--dry-run` is an input error.

### Try the bundled projects

From the source tree or extracted package, open [examples/script](../../examples/script). Its `loaf.toml` runs `train.sh` with `EXPERIMENT_NAME=baseline`. Override that value for one run and check `outputs/experiment.txt` in the download.

```bash
loaf run --target lab --pull -e EXPERIMENT_NAME=trial
```

For a GPU with PyTorch and CUDA installed, open [examples/torch](../../examples/torch). Train on generated data, then replace `ID` with the returned run ID. The local verifier uses only the Python standard library to check the downloaded model against the remote predictions.

```bash
loaf run --target lab --pull
python3 verify.py loaf-results/ID
```

## Follow one job

Keep the full ID from `run`. With the same local state, `status ID`, `logs`, `wait`, `path`, `pull`, `stop` and `clean` follow that ID from any directory, even if the alias changes. For power operations see [Power by run ID](cloud.md#power-by-run-id).

```bash
loaf status
loaf status ID
loaf logs ID -f
loaf wait ID --timeout 30m --pull
```

- Bare `status` lists this project's local history, newest first. Filter with `--target` or `--limit` (default 20, range 1–1000). `status ID --local` shows the original root, binding and planned remote working directory offline. It does not check file availability.
- `status ID` and ordinary `wait ID` reuse a confirmed terminal result. Use `status ID --refresh` to ask the machine again. Logs and files still require access to the machine.
- `logs ID` reads up to 100 lines by default. Use `-n 30` for less. Interrupting follow or wait leaves the run alone.
- `wait` has no deadline unless you set `--timeout`. On timeout or disconnect, repeat the wait for that ID. Limit execution on the server with `run --max-runtime 2h`.
- Optional `run --job-key baseline` prevents a second submission with that key in this project. Recover the ID with `status --job-key baseline`. See [recovery](troubleshooting.md) for a failed submission.

The remote log rotates at 256 MiB and keeps one previous file. For a permanent training record, write metrics to a file under `outputs/`. If a saved failure has no log tail, try `loaf status ID --refresh` while the machine is still available.

## Inspect a run in place

From any checkout, use the run ID to read the first few lines of its configuration or open an interactive shell.

```bash
loaf exec --workdir-of ID -- head -n 8 train.yaml
loaf ssh --workdir-of ID
```

Both commands verify the saved run on the original machine and enter its **writable working directory**. They skip source sync and the queue. They use the current SSH environment. Check the logs for the interpreter and settings used during training. Writes can change evidence, affect a running program or modify shared data. Keep the run until you finish inspecting it.

The runner must have taken over the job. A job still waiting in the queue has no accessible work directory through this option. If verification fails or the directory is missing, the command exits without falling back to another machine or directory. Omit `--target` and `--cwd` when using `--workdir-of`.

`loaf pull ID --path train.py --checksum` reads only that run's working copy. If you edited the script via `--workdir-of ID`, review the downloaded file in `loaf-results/ID/` and merge your changes locally. For edits made via ordinary `loaf ssh` in the editable project, use Git or `scp`.

**`run --on-run ID` uploads the current local project** into a new directory on the original machine. It requires a verifiable run record and works even if the old working directory is missing. Cleaning the run with `loaf clean` invalidates both `--on-run` and `--workdir-of`.

## Reuse a remote file across projects

`loaf path ID outputs/best.pt` prints the absolute path of a file on the original machine without downloading it. It checks the run and the file over SSH. Use a literal path relative to the run’s working directory. Links must resolve to regular files inside that directory. A live file can still change. Check the outcome with `wait ID` before using a finished model and keep the run until all readers finish.

After training succeeds, switch to your evaluation project and replace `ID` with the training run ID.

```bash
model=$(loaf path ID outputs/best.pt) &&
    loaf run --on-run ID -- python3 evaluate.py --model "$model"
```

`--on-run ID` selects the original machine once, even if you replaced its alias. Loaf verifies the original run there before sending code. The evaluation gets a new ID, the current project's files, environment settings, job keys and output rules, and the machine's current queue. Your default target stays unchanged. Use either `--target` or `--on-run`. A cleaned run can no longer verify the binding.

## Collect, stop or delete

```bash
loaf pull ID
loaf pull ID --path outputs/metrics.csv --path checkpoints
loaf stop ID --grace 30s
loaf clean ID --dry-run
```

`pull` copies the output paths saved at submission, defaulting to `outputs/`, into the original project's `loaf-results/ID/`. If the project has moved, use `--into DIR` to change the parent. Relative paths start at the caller's directory. Each ID keeps its own directory. Pick a destination outside your source tree or [exclude it from sync](configuration.md).

Repeat `--path` to select literal work-relative paths. Symlink targets must stay inside the working copy. Absolute links such as a framework's `latest` pointer are allowed if they resolve inside the copy. Special files are rejected. Use `--checksum` for files whose contents may have changed without a size or timestamp change.

`OUTPUT_MISSING` leaves successful downloads in place. Check `downloaded_paths` and `missing_paths` before retrying the download alone. For a literal comma or space in a file name, use `loaf pull ID --path 'outputs/a,b.csv' --path 'outputs/seed 1.pt'`. Loaf does not expand wildcards.

`stop` cancels one waiting job or terminates its verified process group. After the grace period (default 10 seconds, range 0–5 minutes), remaining processes can be killed. It leaves the machine on.

Review the preview before `loaf clean ID -i`. This permanently removes that run's remote working copy, logs and outputs. It preserves the editable project, shared data, caches and downloads. Only remote confirmation marks the run as cleaned. See [recovery](troubleshooting.md) if the machine is unreachable.

You can preview several IDs together with `loaf clean ID_A ID_B --dry-run --json`. Check `path` and `eligible` for each row. Cleaning an unstarted preparation or a canceled queue entry also prevents a delayed launch. For unattended deletion, use `-y` only after approval of those exact IDs.

## Construct arguments without guessing

```bash
loaf run -e MODE=trial --json -- python3 train.py --label 'seed 1' --json
loaf exec -- /bin/sh -c 'printf "%s\n" "$HOME"'
loaf help run --json
```

The first `--json` belongs to Loaf. Every token after `--` belongs to the remote program, including the second `--json` and any quoted empty argument. Invoke a shell explicitly for expansion or pipes. Repeat `-e` and `--path` for literal values. GPU lists and cloud filters support CSV. Use durations with units such as `30m`.

Bare `loaf` and `loaf cloud` show offline help. `-i` enables prompts for the current command in a terminal. It never grants approval. Queries such as `loaf queue` still return once. For scripts, read the [JSON contract](json.md).
