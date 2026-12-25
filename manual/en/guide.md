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

# Inspect connectivity and available compute resources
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

- `loaf check` uses one SSH probe per target to check the platform and tools
  and report CPU, RAM, disk space, and per-GPU readings. It shows the AutoDL
  data disk when writable and GPU compute process counts when available.
  [JSON](json.md) puts these observations in `report`.
- `--runner` verifies the bundled Linux helper and deploys it if needed.
  Plain `check` never installs it.
- `--targets` checks 1–32 aliases concurrently (up to 4 at once in batch mode).
- `--report` atomically writes a redacted `0600` allowlisted diagnostic file
  omitting aliases, endpoints, paths, commands, and credentials.

Need an AutoDL GPU instead of a static SSH machine? See
[Use AutoDL resources explicitly](cloud.md).

## Run an experiment

```bash
loaf run --tag sweep --job-key lr-1e-4 -e MODE=pilot --wait 30m --pull --json -- python3 train.py --lr 1e-4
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
  key returns `JOB_KEY_EXISTS` and `error.existing_run_id`. Check the original
  run with `loaf status --job-key KEY --json`.
- `-e KEY=VALUE` / `--env KEY=VALUE`: repeat before `--` to set the workload's
  environment for this run. The last value for a key wins over `[run.env]`;
  `-e KEY=` sets an empty value. Loaf shows only names in previews and does not
  echo the values into results or logs. Your workload can still print its own
  environment.
- `--queue` / `--direct`: submit through the machine's FIFO GPU queue or force
  direct execution (overriding `loaf machine set <alias> --run-mode`).
- `run --pull` downloads outputs on success and returns `data.pull`. Set a
  positive wait of up to 24 hours with `--wait` or `[run] wait`. The same
  check applies to `--dry-run`. On `run` and `wait`, use `--into DIR` with `--pull`.
- `--max-runtime <duration>`: cap remote execution for a direct or queued run
  (default `0s`, unlimited; maximum `168h`). Unlike `--wait`, this stops the
  workload: the Supervisor reports `status: "stopped"` and
  `reason: "MAX_RUNTIME_EXCEEDED"` on expiry. Set a default in `[run] max_runtime`.
- `--allow-large`: bypass the default 50 MiB/file and 200 MiB total sync
  guardrail for this invocation.
- Use `--shutdown-after 6h` or `--shutdown-at 2030-01-02T23:00:00+08:00` to schedule whole-instance shutdown before a direct run on AutoDL Standard pay-as-you-go. The deadline can interrupt jobs and transfers. See [shutdown options](async.md).
- `--auto-stop`: authorize machine shutdown after a direct run succeeds, fails,
  or hits `--max-runtime`. Queued runs reject this flag; use
  `queue enable --idle-shutdown` or `wait --auto-stop` instead. See
  [shutdown rules](async.md).
- `--webhook <url>`: override `[notify] webhook` for a stateless terminal JSON
  notification.
- `--dry-run`: preview the resolved plan, files, environment variable **names**,
  and per-field provenance completely offline.

### Recover from a failed submission

Keep the run ID. If `loaf run` reports `NOT_SUBMITTED` during sync, this
invocation sent no launch or enqueue request. Correct the problem before
starting a new run. A claimed `--job-key` stays with its original ID.
Use a fresh key for an intentional new attempt.

For `PROJECT_MISMATCH`, preserve the other project's directory. Remove the
top-level `remote_dir` from your project's `loaf.toml` for automatic isolation.
If it was already unset, choose a separate empty directory explicitly.
If you used the queue, abandon the prepared request with `loaf stop ID`
in the original project when authorized.

For `submission: "uncertain"`, check `loaf status ID --json` and keep the
same ID. A timeout, a failed query or a saved `preparing` record alone
cannot tell you whether a task started.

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
- **Default PATH and caches:** Unless overridden in `[run.env]` or with `-e`, Loaf
  automatically prepends existing `<project>/shared/.venv/bin`,
  `~/.local/bin`, Conda (`/root/miniconda3/bin`, `/opt/conda/bin`,
  `~/miniconda3/bin`, `~/anaconda3/bin`), and `/usr/local/cuda/bin` to `PATH`;
  sets `PYTHONUNBUFFERED=1`; and defaults `UV_CACHE_DIR`, `PIP_CACHE_DIR`,
  `HF_HOME`, and `TORCH_HOME` under the writable, user-owned project base's
  `.cache/` (or `<remote-project>/shared/.cache/` if the parent is unsuitable).

### Upload shared inputs once

With `shared_dirs = ["data"]` in `loaf.toml`, put a local dataset on the
selected machine before starting its consumers:

```bash
loaf upload ./prepared-dataset data --dry-run
loaf upload ./prepared-dataset data
loaf run -- python3 train.py --input data/train.csv
```

`upload <local-path> <shared-dir>` copies a file by basename or merges a
directory's **contents** into the declared shared directory. It overwrites
matching files as needed but doesn't delete unrelated files. It uses the sync
size limits (`--allow-large` overrides them) and supports `--checksum`.
`--dry-run` validates the local selection without SSH or writes. Upload before
starting runs that read the same shared files.

Try the [CPU example](../../examples/cpu/), [setup example](../../examples/setup/),
or [PyTorch GPU example](../../examples/torch/). Give coding agents
[loaf](../../skills/loaf/SKILL.md) to run and retrieve workloads, and
[loaf-cloud](../../skills/loaf-cloud/SKILL.md) only when managing AutoDL.

## Observe status, logs, and batch waits

```bash
loaf status                                 # Recent runs (cached for terminal runs)
loaf status <run-id> --json                 # Check once
loaf wait <run-id> --timeout 5m --json      # Wait up to five minutes
loaf status --refresh --json                # Force remote re-check for terminal runs
loaf status --local --tag sweep --json      # Offline saved facts
loaf status --job-key lr-1e-4 --json        # Original ID and status in one call
loaf status <run-id> --local --json         # Saved binding and version, offline
loaf logs <run-id> -n 100                   # Bounded log tail (default 100 lines, <= 256 KiB)
loaf logs <run-id> -f                       # Live follow (NDJSON with --json)
loaf wait --tag sweep --pull --json         # Wait for all tagged runs and pull outputs
loaf wait r_A r_B --fail-fast --json        # Return on first confirmed failure
```

With the same local state, a full ID works from any directory for
`status ID`, `status ID --local`, `logs ID` (including `-f`) and `wait ID`.
Use `status ID --local` to find the original project root without SSH.
For downloads outside that project, choose a parent explicitly with
`pull ID --into DIR` or `wait ID --pull --into DIR`. These commands and
plain `wait` can take IDs from several projects together.

Lists, job keys, tags, latest-run selection, default download locations,
`stop`, `clean` and shutdown (including `wait --auto-stop`) stay scoped to
the submitting project. Use `status --job-key KEY` there if you only have
the key. Add `--local` for saved details.

- **Fast status with terminal caching & batch RPC:** `loaf status` returns
  already confirmed terminal runs (`succeeded`, `failed`, `stopped`, `lost`,
  `cleaned`) directly from local SQLite—preventing dead/destroyed cloud
  instances from causing permanent `QUERY_PARTIAL` errors. Active runs on the
  same machine are queried together via a single `status-batch` RPC. Pass
  `--refresh` to re-query remote hosts for terminal runs.
- **Failure context:** Loaf attaches up to 60 lines (32 KiB) for a
  `failed` or `lost` run. Read `log.text` if present (such as finite
  `run --wait --json`), otherwise `log_tail`. Use `loaf logs` for more.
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
  `--fail-fast` returns the batch on the first confirmed `failed` or `lost`
  run, marks `data.failed_fast`, and leaves the other runs alone.
  For one selected task, read `data.status` and `data.timed_out` directly.
  For multiple tasks, read `data.runs[]`.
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
loaf stop r_A r_B --json
loaf stop --tag sweep --json
```

Use explicit IDs or repeat `--tag` to match all given tags in the current
project. The batch selection is fixed before sending any stop and reports
each run's outcome separately. For each selected run:
- If the run is still queued and undispatched, `stop` cancels the queue request
  atomically (`status: "stopped"`, `reason: "QUEUE_CANCELED"`).
- If the run is already running, `stop` wakes the event-driven Supervisor
  immediately (`SIGUSR1`), sends `SIGTERM` to the managed process group, waits
  up to `--grace` (default `10s`, 0s–5m), and escalates to `SIGKILL` if needed.
- If the Supervisor dies on the same boot but its child group is still alive,
  status reports `unknown / SUPERVISOR_LOST_CHILD_ALIVE` and retains any queue
  slot. Use `stop <run-id>`: it checks group ownership and, after confirming
  exit, records `stopped / USER_STOPPED` and releases the slot.
- Lost confirmation returns `STOP_UNCONFIRMED` (exit 3); query the same
  `run_id` rather than starting a new run.

## Browse and retrieve experiment outputs

```bash
loaf outputs <run-id> --depth 2 --limit 200 --json
loaf pull <run-id> --json
loaf pull <run-id> --path outputs --path checkpoints --into ./export
loaf pull r_A r_B --json
loaf pull r_A r_B --into ./comparison --concurrency 2 --json
```

- Default outputs are `outputs/` or the `[outputs] paths` frozen at submission.
  One or more runs go to `loaf-results/<run-id>` under the project by default.
  Set `[pull] base_dir` relative to the project or pass `--into DIR` relative to
  the current directory. On `pull`, `run --pull` and `wait --pull`, each run
  gets its own `DIR/<run-id>` directory.
- `pull --into DIR` selects the latest run in the project. For one run, read
  `data.destination`. For multiple IDs, read `data.runs[].result.destination`.
  Only multiple IDs accept `--concurrency`.
- Each command reads its download preferences once. Editing `loaf.toml`
  during a wait affects the next command. Loaf checks destination safety
  immediately before transfer.
- **Symlinks in outputs:** Both `outputs` and `pull` allow symlinks—including
  absolute symlinks such as PyTorch Lightning / Hydra / WandB `latest`
  pointers—provided `filepath.EvalSymlinks` resolves strictly inside
  `runs/<run-id>/work`. Escaping links and special files are rejected.
- Default change detection compares size and mtime (`--checksum` is opt-in).
  A missing path returns `OUTPUT_MISSING` for one run. A partial batch returns
  `PULL_PARTIAL` with errors on individual rows. Both exit 1 and retain the
  paths that downloaded successfully.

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
`loaf-results/`. While a same-boot workload group is still alive, even
`clean --force` returns `CLEAN_BUSY`. Stop the run first.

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
