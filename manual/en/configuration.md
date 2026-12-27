# Project files and personal settings

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/configuration.md)

You can run a command without a configuration file. Loaf looks for the nearest `loaf.toml` above or in the current directory, then the Git worktree root, then the current directory. That root determines source selection, history, shared files and job keys. A second checkout gets its own remote project directory.

## Which file owns a setting?

| Where | What belongs there |
| --- | --- |
| `loaf.toml` | Project command, environment, shared directories, output paths and source selection. The file itself stays local. |
| Personal `config.toml` | Machine aliases, language, notifications, cloud accounts and spending ceilings. `machine use` saves the project selection in local state. |
| Either file | Runtime limit, sync exclusions and named [resource profiles](cloud.md). The merge rules differ by setting. |
| Command line only | Waiting, log length, stop grace, download destination, `run --push`, `exec --cwd`, `--workdir-of` and transfer overrides such as `--allow-large`. |

Help shows built-in defaults. From the project directory, inspect the effective plan with `loaf run --dry-run --json`. If the project has no default command, append `-- python3 train.py`.

## Project settings

Start with the sections you need. This example makes `loaf run` execute `bash train.sh` and keeps the environment and dataset between runs.

```toml
shared_dirs = [".venv", "data"]

[run]
command = "bash train.sh"
max_runtime = "2h"

[run.env]
MODE = "baseline"

[outputs]
paths = ["outputs", "checkpoints"]

[sync]
respect_gitignore = true
exclude = ["scratch/", "!weights/small.pt"]
max_file_size = "50MiB"
max_total_size = "200MiB"
```

- `run.command` runs through `/bin/sh -c`. An explicit program after `--` replaces it. Repeated `-e KEY=VALUE` overrides `run.env`, last value wins. `-e KEY=` sets an empty value.
- Run prepends an existing project `.venv/bin` to PATH unless you supply PATH. It defaults `PYTHONUNBUFFERED` to `1` and provides reusable uv, pip, Hugging Face and Torch caches when their variables are unset.
- `shared_dirs` takes names at the remote project root. Loaf reserves `.loaf`. Source pushes skip shared directories. At launch Loaf creates missing directories and links the work copy to live shared storage. Keep it read-only while other runs use it. Output paths must stay separate. Only list paths you expect the run to produce.

If you ran `pip install -e .` in the editable project using a shared virtual environment, a run can import code from that directory. Check `module.__file__` or install a wheel when you need isolated imports.

For a tool outside PATH, give its absolute path or run a project script. To reuse a remote Conda environment, for example, use `loaf run -- conda run -n ml python train.py` when `conda` is on PATH.

The cache defaults for `UV_CACHE_DIR`, `PIP_CACHE_DIR`, `HF_HOME` and `TORCH_HOME` use `.cache/` under the remote project base when the SSH user owns it and Loaf can safely write there. Otherwise Loaf uses `.loaf/<project>/.cache/` under the same base. Explicit values win.

## Decide what to transfer

```bash
loaf push --dry-run
loaf run --dry-run --json
```

Run and [source push](guide.md#debug-a-project-remotely) select the same files. Inspect the list with `push --dry-run`. The Run preview summarizes counts, command, destination and environment names. It cannot check remote queue settings offline.

### Why a file is missing

Inspect `data.excluded` in `loaf push --dry-run --json`. Look for the path or an excluded parent and read `reason` and `rule`.

- Git selection includes tracked files and untracked files Git allows. It skips submodules. A Loaf exception cannot bring back a file excluded by Git.
- Loaf normally skips environments, caches, `node_modules/` and weights such as `*.pt`, `*.pth`, `*.ckpt` and `*.safetensors`. The example's `!weights/small.pt` makes an exception to the weight rule.
- Source sync skips declared outputs, shared directories, the default `loaf-results/` and private state. For a custom download folder inside the project, such as `--into ./results` from the project root, add `"results/"` to `[sync].exclude`.
- Even tracked files matching `.git`, `.loaf`, `loaf.toml`, `.env`, `.env.*`, `.ssh/`, standard SSH private key names, `*.pem` or `*.key` are excluded. Check file contents for secrets yourself.

The default limits are 50 MiB per file and 200 MiB total. `--allow-large` bypasses them for one transfer.

`run` and source `push` compare contents by default so same-size edits within one second reach the machine. Use `--checksum=false` for a faster size and modification time check during transfer. Data transfers such as `push ./data data` and `pull` use the faster check by default and accept `--checksum` to compare contents.

### Upload shared inputs once

Declare `data` in `shared_dirs` as above and put `train.csv` in the project's `data/`. Source sync skips this directory. An explicit upload sends its contents without the source exclusion rules, so check the directory for private files first.

```bash
loaf push ./data data --dry-run
loaf push ./data data
loaf run -- python3 train.py --input data/train.csv
```

For a dataset over the limits, add `--allow-large` to both upload commands. A single file keeps its basename. Upload can overwrite matching files and leaves unrelated files in place. Finish uploading before starting readers. Later runs reuse the same remote data.

## Personal settings

Use `loaf machine use lab` to select a machine for the current project. Keep personal preferences in `~/.config/loaf/config.toml`. See [installation](installation.md) for platform paths and [Cloud](cloud.md) for accounts and profiles.

```toml
format_version = 1
language = "en"

[sync]
exclude = ["scratch/"]

[run]
max_runtime = "12h"
```

Personal exclusions apply before project exclusions. For runtime limits the command line wins over the project, then personal settings. `0s` removes the limit, `168h` is the maximum. Explicit zero, false and allowed empty values count as choices. `--lang` overrides `LOAF_LANG` and the file. Configure [notifications](async.md) only in the personal file.
