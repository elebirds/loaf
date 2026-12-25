# Project files and personal settings

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/configuration.md)

You can run a command without a configuration file. Loaf looks for the nearest `loaf.toml` above or in the current directory, then the Git worktree root, then the current directory. That root determines source selection, history, shared files and job keys. A second checkout gets its own remote project directory.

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
- Run prepends an existing project `shared/.venv/bin` to PATH unless you supply PATH. It defaults `PYTHONUNBUFFERED` to `1` and provides reusable uv, pip, Hugging Face and Torch caches when their variables are unset.
- `shared_dirs` takes top-level names. Each work copy links to live shared storage. Keep it read-only while other runs use it. Output paths must stay separate. Only list paths you expect the run to produce.

## Decide what to transfer

```bash
loaf sync --dry-run
loaf upload ./prepared-data data --dry-run
loaf upload ./prepared-data data
loaf run --dry-run --json
```

`sync` mirrors selected files into the project cache. Run does this automatically. Inspect the file list with `sync --dry-run`. The Run preview summarizes counts, command, destination and environment names. It cannot check remote queue settings offline.

Git selection respects tracking and ignore rules by default. Submodules, environments, results and common large artifacts are normally skipped. Use `!pattern` to include an ordinary exclusion. Control files and sensitive names such as `.git`, `loaf.toml`, `.env` and `*.key` stay excluded. Review your own files for secrets.

The example shows the default 50 MiB per file and 200 MiB total limits. `--allow-large` bypasses the size guard for one transfer. `--checksum` compares contents instead of relying on size and modification time. Upload a file or directory contents into a declared shared directory with `upload`. It merges without removing siblings. Finish writes before submitting readers.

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
