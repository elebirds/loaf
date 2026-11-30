# Run and retrieve an experiment

[Home](../../README.md) · [Command reference](commands.md) · [Queues and webhooks](async.md) · [简体中文](../zh-Hans/guide.md)

## Use one command workflow

Run experiments directly; the same commands serve people and coding agents:

```bash
loaf run --wait 30m --pull -- python3 train.py
loaf status
loaf logs -f
loaf pull
```

Add `--json` for structured results, and `loaf help <command> --json` for
machine-readable flags. `-i` / `--interactive` enables lightweight inline
prompts only for commands that benefit (`loaf cloud acquire -i`,
`loaf machine add -i`, login, and destructive confirmations). Ordinary queries
stay finite even with `-i`; bare `loaf` and `loaf cloud` show offline help.
`--json` never prompts and cannot combine with `-i`.

## Set up a research machine

From your project directory:

```bash
# Register an SSH Host alias or pasted SSH command
loaf machine add lab --ssh lab-gpu
loaf machine add autodl --ssh "ssh -p 12345 root@example.com"
loaf machine use lab

# Inspect connectivity, disk free space, and per-GPU VRAM/utilization
loaf check
```

Connections with jump hosts, keys, ports, and `-F` configs work directly (use
`--replace` to update an existing alias, or `loaf machine add -i` for inline
prompts). Manage aliases locally with `loaf machine list`,
`loaf machine show lab`, `loaf machine set lab --run-mode direct|queue`, and
`loaf machine remove lab`. Removing an alias keeps saved runs and remote files
intact and removes its `Host` block from an existing `~/.ssh/config.d/loaf`.

### Export native OpenSSH config (`ssh-config`)

Export saved targets for native `ssh`, `scp`, VS Code Remote, and Cursor:

```bash
loaf machine ssh-config           # Preview generated SSH config blocks
loaf machine ssh-config --write   # Write ~/.ssh/config.d/loaf and Include it in ~/.ssh/config
```

Static targets emit standard `Host`/`HostName`/`User`/`Port`/`IdentityFile`
entries; cloud targets emit `ProxyCommand "<loaf>" __ssh-proxy <alias>` so your
IDE and terminal resolve the instance's current host and port. On AutoDL,
[binding](cloud.md) also attempts to authorize your default public key for
native clients.

### Check health, runner deployment, and multi-target diagnostics

```bash
loaf check --json
loaf check --runner
loaf check --targets lab-a,lab-b --timeout 20s --trace --report /tmp/loaf-diagnostic.json --json
```

- `loaf check` inspects SSH connectivity, platform, local/remote tools, and
  live remote health (`free_disk_gb`, `total_disk_gb`, `has_autodl_tmp`, and
  per-GPU VRAM/utilization/process counts from `nvidia-smi`).
- `--runner` explicitly uploads and verifies the bundled Linux helper.
- `--targets` checks 1–32 aliases concurrently (up to 4 at once in batch mode).
- `--report` atomically writes a redacted `0600` allowlisted diagnostic file
  omitting aliases, endpoints, paths, commands, and credentials.

Need an AutoDL GPU instead of a static SSH machine? See
[Use AutoDL resources explicitly](cloud.md).

## Run an experiment

```bash
loaf run --tag sweep --job-key lr-1e-4 --wait 30m --pull --json -- python3 train.py --lr 1e-4
```

`loaf run` checks prerequisites, deploys/verifies the cached Linux helper,
syncs working files (with size guardrails), prepares an isolated CoW
(`FICLONE`) work directory under the project lock, mounts any `shared_dirs`,
and launches an event-driven detached Supervisor. No prior `init`, `check`, or
`sync` is required.

Key flags on `loaf run`:
- `--name` / `--tag` (repeatable): immutable local metadata for filtering and
  batch waiting (`loaf wait --tag sweep`).
- `--job-key <key>`: idempotent project-scoped claim. Re-submitting the same
  key returns `JOB_KEY_EXISTS` alongside the existing run rather than starting a
  duplicate; resolve offline with `loaf inspect --job-key <key> --json`.
- `--queue` / `--direct`: submit through the machine's FIFO GPU queue or force
  direct execution (overriding `loaf machine set <alias> --run-mode`).
- `--wait <duration>` + `--pull [--into <dir>]`: wait up to the observation
  budget (0s–24h) and automatically download outputs if the task finishes with
  `succeeded`, returning `data.pull` in the same JSON envelope.
- `--max-runtime <duration>`: cap remote execution for a direct or queued run
  (default `0s`, unlimited; maximum `168h`). Unlike `--wait`, this stops the
  workload: the Supervisor reports `status: "stopped"` and
  `reason: "MAX_RUNTIME_EXCEEDED"` on expiry. Set a default in `[run] max_runtime`.
- `--allow-large`: bypass the default 50 MiB/file and 200 MiB total sync
  guardrail for this invocation.
- `--auto-stop`: authorize machine shutdown after a direct run finishes
  (`succeeded` or `failed`). A foreground cloud run prioritizes the provider
  API after any pull and keeps a 60s remote fallback. Queued runs reject this
  flag; use `queue enable --idle-shutdown` or `wait --auto-stop` instead. See
  [shutdown rules](async.md).
- `--webhook <url>`: override `[notify] webhook` for a stateless terminal JSON
  notification.
- `--dry-run`: preview the resolved plan, files, environment variable **names**,
  and per-field provenance completely offline.

### Persistent environments, `setup`, and auto-PATH

Configure optional project defaults in `loaf.toml`:

```toml
shared_dirs = [".venv", "data"]

[run]
command = "python3 train.py"
setup = "conda activate ml"
wait = "30s"
max_runtime = "2h"

[run.env]
EXPERIMENT_NAME = "baseline"
```

- **Persistent `shared_dirs`:** Use top-level directory names that do not
  overlap `outputs.paths`. Each shared directory is created
  under `<remote-project>/shared/<dir>` and symlinked into every run's isolated
  `runs/<run-id>/work/<dir>`. Dependencies in `.venv` and datasets in `data/`
  persist across runs without being re-uploaded or copied. Concurrent runs
  see the same live directories; treat them as read-only while jobs overlap.
- **Unified `setup` chaining:** When `[run] setup` is set, Loaf executes in
  `bash` (falling back to `/bin/sh`), auto-sources `conda.sh` if present, runs
  `setup` with `set -e`, and chains into your command via `exec "$@"`.
  `conda activate`, `export`, and `cd` persist into your training process.
  `setup` and the scripts it sources receive no workload positional arguments;
  the command receives literal argv after `loaf run --`.
- **Zero-config PATH & caches:** Unless overridden in `[run.env]`, Loaf
  automatically prepends existing `<project>/shared/.venv/bin`,
  `~/.local/bin`, Conda (`/root/miniconda3/bin`, `/opt/conda/bin`,
  `~/miniconda3/bin`, `~/anaconda3/bin`), and `/usr/local/cuda/bin` to `PATH`;
  sets `PYTHONUNBUFFERED=1`; and defaults `UV_CACHE_DIR`, `PIP_CACHE_DIR`,
  `HF_HOME`, and `TORCH_HOME` under the writable, user-owned project base's
  `.cache/` (or `<remote-project>/shared/.cache/` if the parent is unsuitable).

Try the [CPU example](../../examples/cpu/), [setup example](../../examples/setup/),
or [PyTorch GPU example](../../examples/torch/). Give coding agents
[loaf](../../skills/loaf/SKILL.md) to run and retrieve workloads, and
[loaf-cloud](../../skills/loaf-cloud/SKILL.md) only when managing AutoDL.

## Observe status, logs, and batch waits

```bash
loaf status                                 # Recent runs (cached for terminal runs)
loaf status <run-id> --wait 5m --json       # Live status / bounded wait
loaf status --refresh --json                # Force remote re-check for terminal runs
loaf status --local --tag sweep --json      # Offline saved facts
loaf inspect <run-id> --json                # Offline binding & version details
loaf inspect --job-key lr-1e-4 --json       # Offline lookup by job key
loaf logs <run-id> -n 100                   # Bounded log tail (default 100 lines, <= 256 KiB)
loaf logs <run-id> -f                       # Live follow (NDJSON with --json)
loaf wait --tag sweep --pull --json         # Wait for all tagged runs and pull outputs
```

- **Fast status with terminal caching & batch RPC:** `loaf status` returns
  already confirmed terminal runs (`succeeded`, `failed`, `stopped`, `lost`,
  `cleaned`) directly from local SQLite—preventing dead/destroyed cloud
  instances from causing permanent `QUERY_PARTIAL` errors. Active runs on the
  same machine are queried together via a single `status-batch` RPC. Pass
  `--refresh` to re-query remote hosts for terminal runs.
- **Automatic failure `log_tail`:** Whenever `status <id>`, `wait`, or
  `run --wait` observes a `failed` or `lost` run, Loaf automatically attaches
  up to the last 60 lines (<= 32 KiB) in `data.log_tail`.
- **Host reboot self-healing (`lost`):** If a remote host reboots (`boot_id`
  mismatch), Loaf automatically transitions active records to terminal
  `status: "lost"`, `reason: "HOST_REBOOTED"`, freeing any held queue slot.
- **Capped remote logs:** The remote Supervisor caps `output.log` at 256 MiB
  (rotating once to `output.log.prev`) so chatty progress bars never fill a
  small system disk.
- **Filtering history:** Filter `loaf status` with `--status`, `--name`,
  `--tag` (repeatable, AND-matched), `--target`, `--since`, `--until`
  (RFC3339), and `--limit` (default 20, range 1–1000).
- **Batch `wait`:** Freezes explicit run IDs or tag-matched runs (1–1000),
  waits through queuing and execution up to `--timeout` (default `30m`, max
  `24h`), and optionally auto-pulls succeeded runs (`--pull [--into dir]`).
  An explicit `--webhook URL` notifies only for newly observed terminal results.
  Canceling `wait` or `logs -f` never stops remote execution.

## Foreground machine commands, SSH, and port forwarding

```bash
loaf exec -- nvidia-smi
loaf exec --cwd /root/autodl-tmp -- ls -la
loaf ssh
loaf forward 6006 --local-port 16006
```

- `loaf exec` runs a foreground command with the same enhanced `PATH` as `run`
  (so `python`, `uv`, Conda, and `nvidia-smi` resolve cleanly). It does not
  sync code or create a run ID. `exec --json` streams bounded 32 KiB NDJSON
  chunks; SSH 255 or cancellation returns `EXEC_UNCONFIRMED` (exit 3).
- `loaf ssh` opens a native interactive shell. On AutoDL/cloud targets, it
  automatically authenticates passwordlessly via Loaf's memory askpass helper.
- `loaf forward <remote-port> [--local-port <port>]` opens a dedicated
  foreground loopback tunnel (exiting removes the tunnel without stopping jobs).
  `ssh` and `forward` reject `--json`.

## Stop a task or cancel a queued run

```bash
loaf stop                    # Latest submitted/queued run in this project
loaf stop <run-id> --grace 30s --json
```

`loaf stop` is unified:
- If the run is still queued and undispatched, `stop` cancels the queue request
  atomically (`status: "stopped"`, `reason: "QUEUE_CANCELED"`).
- If the run is already running, `stop` wakes the event-driven Supervisor
  immediately (`SIGUSR1`), sends `SIGTERM` to the managed process group, waits
  up to `--grace` (default `10s`, 0s–5m), and escalates to `SIGKILL` if needed.
- Lost confirmation returns `STOP_UNCONFIRMED` (exit 3); query the same
  `run_id` rather than starting a new run.

## Browse and retrieve experiment outputs

```bash
loaf outputs <run-id> --depth 2 --limit 200 --json
loaf pull <run-id> --json
loaf pull <run-id> --path outputs --path checkpoints --to ./export
loaf pull r_A r_B --into ./comparison --concurrency 2 --json
```

- Default outputs are `outputs/` or the `[outputs] paths` frozen at submission.
  Downloads go to `<project>/loaf-results/<run-id>/` (or `[pull] base_dir`),
  unless overridden with `--to` (single run) or `--into` (batch).
- **Symlinks in outputs:** Both `outputs` and `pull` allow symlinks—including
  absolute symlinks such as PyTorch Lightning / Hydra / WandB `latest`
  pointers—provided `filepath.EvalSymlinks` resolves strictly inside
  `runs/<run-id>/work`. Escaping links and special files are rejected.
- Default change detection compares size and mtime (`--checksum` is opt-in).
  Missing selections return `OUTPUT_MISSING` (exit 1) while preserving any
  available downloaded paths.

## Reclaim task data (`clean`)

```bash
loaf clean <run-id> --dry-run --json
loaf clean <run-id> -i
loaf clean <run-id> -y --json
loaf clean <run-id> --force -y --json
```

`loaf clean` requires explicit run IDs and authorization (`-y` or `-i`
confirmation). It unifies all run cleanup cases:
- **Terminal runs** (`succeeded`, `failed`, `stopped`, `lost`): verifies no
  live Supervisor (`owner.lock`, `boot_id`, `uid`), records a cleanup receipt,
  and deletes only `runs/<run-id>/`.
- **Unstarted preparations & canceled queued runs:** writes a durable
  `no_start_at` fence so delayed requests can never start, then deletes any
  prepared payload under `runs/<run-id>/`.
- **Dead or unreachable machines (`--force`):** may record cleanup locally
  when the remote host cannot be reached. It preserves any previously verified
  terminal status, exit code, and reason.

Cleanup never touches `cache/`, `shared/`, other runs, or local downloads in
`loaf-results/`.

## Sync working code

```bash
loaf sync --dry-run
loaf sync --allow-large
```

`sync` mirrors your project into `<remote_dir>/cache/` over native rsync using
fast size/mtime comparison (`-rlpt`; pass `--checksum` to opt in). The first
sync requires a new or empty project root; later syncs verify its project ID.
On Unix/macOS/WSL2, both static and cloud targets share an invocation-scoped
private OpenSSH ControlMaster.

### Guardrails and exclusions

- **Size guardrail (`SYNC_TOO_LARGE`):** By default, sync blocks any single
  file larger than **50 MiB** or total selected source larger than **200 MiB**,
  reporting the top-5 largest files. Adjust `[sync] max_file_size` /
  `max_total_size`, add exclusions, move persistent assets into `shared_dirs`,
  or pass `--allow-large` for one invocation.
- **Git & defaults:** Git projects follow native Git tracking and `.gitignore`
  rules; Git submodules are skipped gracefully and listed under `excluded`.
- **Always-excluded secrets & control files:** `.git`, `loaf.toml`, `.env`,
  `.env.*`, `.ssh/`, `id_rsa`, `id_dsa`, `id_ecdsa`, `id_ed25519`, `*.pem`,
  and `*.key` are always excluded and cannot be negated.
- **Default exclusions with `!pattern` negation:** `.venv/`, `venv/`,
  `__pycache__/`, caches, `node_modules/`, `*.pt`, `*.pth`, `*.ckpt`,
  `*.safetensors`, `loaf-results/`, configured outputs, and `shared_dirs` are
  excluded by default. You can re-include non-secret defaults in `sync.exclude`
  with `!pattern` (e.g. `exclude = ["!weights/small.pt"]`).

## Construct arguments without guessing

```bash
loaf run -- python3 train.py --label 'seed 1' --rate -1 --json
loaf pull ID --path 'outputs/a,b.csv' --path 'outputs/seed 1.pt'
loaf status --tag ablation --tag seed1
loaf sync --dry-run --respect-gitignore=false
loaf run --wait 0s -- python3 train.py
```

`--json` after the `run --` or `exec --` separator belongs to the remote
program, not Loaf. Quoted empty strings remain empty argv elements. `--path`,
`--tag`, `--status`, and `--exclude` take literal values and repeat for
multiple items (no glob expansion on `--path`). `check --targets`,
`queue enable --gpus`, and cloud `--gpu-model`, `--pool`, and `--region` accept
CSV and repeated flags; `--region=` explicitly clears configured regions.

Boolean overrides use `--checksum=false` or `--respect-gitignore=false`.
Omission inherits lower-precedence settings; explicit `false`, `0`, `0s`, and
valid empty strings override them. Durations require units (`10s`, `30m`),
memory floors use `GiB`, and compute price caps are decimal CNY strings.

For shell syntax in `exec`, invoke a shell explicitly:

```bash
loaf exec -- /bin/sh -c 'printf "%s\n" "$HOME"'
```

When a command returns `next_actions[].command`, execute that array directly as
argv without splitting on spaces, and put Loaf flags like `--json` before `--`.
