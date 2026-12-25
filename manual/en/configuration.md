# Configure a project and personal defaults

[Home](../../README.md) · [Command reference](commands.md) · [简体中文](../zh-Hans/configuration.md)

## Project configuration (`loaf.toml`)

Projects are detected from the nearest `loaf.toml`, then the Git worktree root,
then the current directory. No `init` is required. `loaf.toml` itself is always
excluded from source uploads.

```toml
shared_dirs = [".venv", "data"]

[run]
command = "python3 train.py"
setup = "conda activate ml"
max_runtime = "2h"

[run.env]
EXPERIMENT_NAME = "baseline"

[sync]
mode = "mirror"                # Or "update" to keep removed/excluded remote files
respect_gitignore = true
max_file_size = "50MiB"        # Single-file guardrail (default 50MiB)
max_total_size = "200MiB"      # Total selected-source guardrail (default 200MiB)
exclude = ["scratch/", "!weights/small.pt"]

[outputs]
paths = ["outputs", "checkpoints"]

```

### Target and remote directory

Use `loaf machine use NAME` once per project, or pass `--target NAME` for one
call. Loaf assigns each project a directory under the machine's `remote_base`.
Choose the base with `loaf machine add NAME --ssh HOST --remote-dir '~/projects'`.
Machines and remote paths stay out of the shared project file.

### Persistent `shared_dirs` and `[run]`

- Put `shared_dirs` at the top level of `loaf.toml` and use only top-level
  directory names such as `[".venv", "data"]`. An output cannot be that
  directory or a path within it (including default `outputs`). Each run's
  `runs/<run-id>/work/<dir>` links to the same live `<project>/shared/<dir>`,
  which is not part of the work snapshot. Treat shared directories as
  read-only during concurrent runs. They are excluded from uploads by default.
- Top-level `shared_dirs` and `[run]` `command`, `setup`, and `env` are
  **project-only**—they are never inherited from user configuration.
- `[run] setup` runs in `bash` (auto-sourcing `conda.sh` if found) and chains
  directly into the task via `exec "$@"`, so `conda activate`, `export`, and `cd`
  persist. Setup and sourced scripts receive no workload positional arguments;
  only the task receives literal argv after `loaf run --`.

## User configuration (`config.toml`) and state databases

`~/.config/loaf/config.toml` stores aliases, language, personal exclusions,
runtime limits, notification settings, cloud accounts and resource profiles.

```toml
format_version = 1
language = "en"

[sync]
exclude = ["scratch/"]

[run]
max_runtime = "12h"

[notify]`),
and cloud settings (`[cloud]`, `[resources.<profile>]`).

```toml
format_version = 1
language = "en"

[sync]
mode = "mirror"
respect_gitignore = true
exclude = ["scratch/"]

[run]

[logs]
tail = 100

[stop]
grace = "10s"

[status]
limit = 20

[exec]
cwd = ""

[notify]
webhook = "https://hooks.example/loaf"
bearer_env = "LOAF_HOOK_TOKEN"
```

### Local and remote SQLite stores

- **Local state database:** Formal `1.x` builds use
  `~/.local/state/loaf/stable-v1/state.db`; development and RC builds use
  `~/.local/state/loaf/state-v4/state.db`. `XDG_CONFIG_HOME` and
  `XDG_STATE_HOME` override the configuration and state bases. Local SQLite uses
  **schema 6** with **5 tables** (`meta`, `projects`, `runs`, `job_keys`,
  `cloud_requests`) and a pooled connection per CLI invocation. Credentials stay
  separate in the selected keyring or private `credentials/` directory.
- **Native Windows:** Defaults to `%APPDATA%\loaf\config.toml` and
  `%LOCALAPPDATA%\loaf\<series>\state.db` (`stable-v1` or `state-v4`). XDG
  overrides take precedence and append `loaf`. Configuration, state, credentials,
  and locks use private Windows ACLs; unsafe permissions are rejected. Keep WSL
  state and credentials in Linux home, separate from Windows. `LOAF_MSYS2_ROOT`
  selects the paired native transport installation; see
  [installation](installation.md).
- **Remote project state:** `<remote-project>/.loaf-control-v3/state.sqlite3`
  uses **schema 5** with **3 tables** (`ownership`, `sync_state`, `runs`).
  Sources (`cache/`), persistent shared directories (`shared/`), per-run working
  copies (`runs/<id>/work`), logs, and outputs remain ordinary files.
- **Remote machine queue state:** Formal `1.x` uses
  `~/.local/share/loaf/queue-stable-v1/state.sqlite3`; development and RC use
  `~/.local/share/loaf/queue-v2/state.sqlite3`. Both use **schema 4** with
  **2 tables** (`queue_owner`, `queue_requests`), storing GPU slot assignments
  (`slot_index`, `gpu_ids`) and `--idle-shutdown` policy.

All SQLite stores record their formal or development compatibility series,
reject foreign series or unknown schemas without conversion, and use private
permissions, WAL journaling with `SQLITE_FCNTL_PERSIST_WAL`, `synchronous=FULL`,
and bounded lock timeouts. Compatibility starts with formal `v1.0.0`; see
[upgrading](upgrading.md).

## Overrides and offline preview

- Personal and project `sync.exclude` lists append in that order, followed by
  `--exclude`. Sensitive files stay excluded. Use `--checksum` and
  `--allow-large` explicitly for a single transfer.
- The project can override the personal `run.max_runtime`. Use `--max-runtime`
  for one run. The maximum is 168h and `0s` clears the limit.
- Only user configuration stores `[notify]`. A different `--webhook` URL
  never receives the saved endpoint's bearer token.
- Waiting, log length, history size, stop grace, download options and the
  foreground working directory belong to each invocation. Full IDs use the
  saved binding even when the project file is missing or invalid.

```bash
loaf run --dry-run --json -- python3 train.py
loaf sync --dry-run --mode update
loaf sync --respect-gitignore=false --exclude 'scratch/' --exclude '!small.pt' --json
```

Help's `default` shows built-in values, not resolved project settings. Keep
explicit `0s`, `0`, `false`, and valid empty values when copying a plan; omitting
a flag falls back to configuration. Cloud CSV lists (`--gpu-model`, `--pool`,
`--region`) replace lower-priority lists, whereas `sync.exclude` appends. Run
previews expose environment variable **names** only, never their secret values.
