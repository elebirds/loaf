# Configure a project and personal defaults

[Home](../../README.md) · [Command reference](commands.md) · [简体中文](../zh-Hans/configuration.md)

## Project configuration (`loaf.toml`)

Projects are detected from the nearest `loaf.toml`, then the Git worktree root,
then the current directory. No `init` is required. `loaf.toml` itself is always
excluded from source uploads.

```toml
target = "gpu"
remote_dir = "/root/autodl-tmp/loaf/projects/my-research"
shared_dirs = [".venv", "data"]

[run]
command = "python3 train.py"
setup = "conda activate ml"
wait = "30s"
max_runtime = "2h"

[run.env]
EXPERIMENT_NAME = "baseline"

[sync]
mode = "mirror"                # Or "update" to keep removed/excluded remote files
respect_gitignore = true
checksum = false
max_file_size = "50MiB"        # Single-file guardrail (default 50MiB)
max_total_size = "200MiB"      # Total selected-source guardrail (default 200MiB)
exclude = ["scratch/", "!weights/small.pt"]

[outputs]
paths = ["outputs", "checkpoints"]

[pull]
base_dir = "loaf-results"
checksum = false

[notify]
webhook = "https://hooks.example/loaf"
# bearer_env is allowed only in user config.toml, never in shared loaf.toml.
```

### Target and remote directory

Target selection follows `--target`, the current project's `loaf machine use`
setting, then `loaf.toml`'s `target`. Personal selections never rewrite
`loaf.toml`. Without `remote_dir`, each project receives a stable ID and an
isolated directory under the target's `remote_base` (`~/.local/share/loaf/projects`
by default, or `/root/autodl-tmp/loaf/projects` automatically on AutoDL instances
where `/root/autodl-tmp` is writable). Set a custom base with
`loaf machine add ... --remote-dir '~/projects'`.

`--target` selects a machine for one call; `loaf machine use NAME` saves the
project's personal default. Neither changes `loaf.toml`.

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

User configuration lives in `~/.config/loaf/config.toml` (`format_version = 1`),
containing machine aliases (`[targets.<alias>]`), per-target run modes
(`[run_modes]` set by `loaf machine set`), personal preferences (`[sync]`,
`[run] wait` and `max_runtime`, `[status]`, `[logs]`, `[stop]`, `[pull]`, `[exec]`, `[notify]`),
and cloud settings (`[cloud]`, `[resources.<profile>]`).

```toml
format_version = 1
language = "en"

[sync]
mode = "mirror"
respect_gitignore = true
exclude = ["scratch/"]

[run]
wait = "10s"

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
  `~/.local/share/loaf/queue-v2/state.sqlite3`. Both use **schema 3** with
  **2 tables** (`queue_owner`, `queue_requests`), storing GPU slot assignments
  (`slot_index`, `gpu_ids`) and `--idle-shutdown` policy.

All SQLite stores record their formal or development compatibility series,
reject foreign series or unknown schemas without conversion, and use private
permissions, WAL journaling with `SQLITE_FCNTL_PERSIST_WAL`, `synchronous=FULL`,
and bounded lock timeouts. Compatibility starts with formal `v1.0.0`; see
[upgrading](upgrading.md).

## Precedence, explicit overrides, and preview

Full-ID status checks and plain waits use the saved binding without project
discovery. For `logs ID` and downloads by ID with `--into`, Loaf reads
`logs.tail` or `pull.checksum` at the original project root. If its
`loaf.toml` is gone, user settings and built-in defaults still apply.
Relative `--into` paths start at the calling directory.

Every preference follows **explicit CLI flag → project `loaf.toml` → user
`config.toml` → built-in default**, with each scalar inherited independently:

- `[run] wait`: default `"0s"` (0s–24h). Applies only to `loaf run`.
  To wait for a submitted task, use `loaf wait ID --timeout 5m`.
- `[run] max_runtime`: remote execution cap, default `"0s"` (unlimited),
  maximum `"168h"`. `loaf run --max-runtime` overrides it; an explicit `0s`
  clears an inherited cap. Queue time and `--wait` do not count against it.
- `[logs] tail`: default `100` (0–10000). `0` explicitly requests no initial
  lines.
- `[stop] grace`: default `"10s"` (0s–5m). `0s` allows immediate `SIGKILL`.
- `[status] limit`: default `20` (1–1000). Explicit `0` is an out-of-range error.
- `[exec] cwd`: default `""` (remote user home). An explicit empty string
  restores remote home even if a lower-priority setting set another directory.
- `[pull] base_dir` / `checksum`: defaults `"loaf-results"` and `false`.
- `[sync]`: defaults `mode = "mirror"`, `respect_gitignore = true`,
  `checksum = false`, `max_file_size = "50MiB"`, `max_total_size = "200MiB"`,
  `allow_large = false`. Exclusions append across scopes and support `!pattern`
  negation to re-include non-secret defaults (such as `!weights/small.pt`);
  secret rules (`.git`, `loaf.toml`, `.env*`, `.ssh/`, private keys, `*.pem`,
  `*.key`) can never be negated. `respect_gitignore = false` disables Git ignore
  rules without disabling Loaf's built-in safeguards.
- `[notify]`: `webhook` and `allow_insecure_http = false` may be set in user
  `config.toml` or project `loaf.toml`; `bearer_env` is **user-only**
  (`~/.config/loaf/config.toml`) and rejected in `loaf.toml` to prevent
  untrusted repositories from exfiltrating local environment variables.
  Overriding the webhook URL via `loaf.toml` or `--webhook` does not reuse a
  `bearer_env` configured for another endpoint. `wait` sends no notifications.
- `[run_modes]`: set via `loaf machine set <alias> --run-mode direct|queue`;
  overridden per call by `loaf run --queue` or `loaf run --direct`.

Use `loaf run --dry-run --json` to inspect effective values and per-field
provenance offline before submitting:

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
