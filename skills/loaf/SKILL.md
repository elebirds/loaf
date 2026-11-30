---
name: loaf
description: Use Loaf CLI for remote SSH/AutoDL experiments, multi-GPU FIFO queues, preflight checks, log/status inspection, output pulling, and explicitly authorized AutoDL lifecycle operations. Always pass --json and never -i.
---

# Loaf CLI — Agent Playbook

## Hard Rules
1. Always pass `--json`; never pass `-i`. Discover exact flags with `loaf help <cmd> --json`.
2. Put all Loaf flags **before** `--`; tokens after `--` are literal remote argv (no shell expansion).
3. `ok: true` means the CLI call succeeded, **not** that the job succeeded—always inspect `data.status` and `data.exit_code`.
4. Never replay exit code `3` or `submission: "uncertain"`—query the saved `data.run_id` or `loaf inspect --job-key <key> --json` first.
5. Never execute paid or destructive commands (`cloud acquire/start/stop/release`, `clean -y`) without explicit user authorization.

## Standard Workflows

### 1. Single Experiment (1-Turn Loop)
```bash
loaf check --target <alias> --json                                 # disk/GPU preflight (data.report + data.health)
loaf exec --target <alias> --json -- python3 -c "import torch; print(torch.cuda.is_available())"
loaf run --target <alias> --tag <tag> --job-key <key> \
  --wait 30m --pull --json -- python3 train.py --lr 1e-4           # submits, waits, pulls outputs, or inlines log_tail
```
- On `data.status == "succeeded"` with `--pull`: read local files at `data.pull.destination`.
- On `data.status == "failed"` or `"lost"`: read `data.log_tail` (last 60 lines already inlined—do **not** run `loaf logs` unless you need more lines).

### 2. Multi-GPU Sweep (Queue + Batch Wait)
```bash
loaf queue enable --target <alias> --slots 4 --gpus-per-slot 1 --idle-shutdown 15m --json
loaf run --target <alias> --queue --tag sweep --job-key lr-1e-4 --json -- python3 train.py --lr 1e-4
loaf run --target <alias> --queue --tag sweep --job-key lr-3e-4 --json -- python3 train.py --lr 3e-4
loaf wait --tag sweep --pull --into ./sweep-out --auto-stop --json # pulls all succeeded runs, then stops cloud GPU via API
```
- Omit `--gpus` on `queue enable` to auto-detect GPUs; each slot injects `CUDA_VISIBLE_DEVICES` (`slot_index`, `gpu_ids` in `loaf queue list --json`).
- Set machine default mode with `loaf machine set <alias> --run-mode queue` (override once with `--direct`).
- Control queue: `loaf queue list|pause|resume|reset --target <alias> --json`.

### 3. Status, Logs, Stop & Clean
```bash
loaf status <run-id> --json                 # terminal runs read local cache; add --refresh to query remote
loaf logs <run-id> -n 200 --json            # full tail when 60-line data.log_tail is insufficient
loaf inspect --job-key <key> --json         # offline lookup by idempotent key
loaf stop <run-id> --json                   # cancels queued run OR terminates live process group
loaf clean <run-id> -y --json               # reclaims terminal/canceled/unstarted run (--force for dead/lost records)
```
- Canceling `wait`/`logs` never stops remote work. Host reboots auto-converge active runs to `status: "lost"` (`reason: "HOST_REBOOTED"`).

### 4. AutoDL Lifecycle (Requires Explicit User Authorization for Paid/Destructive Ops)
```bash
loaf cloud catalog region --json && loaf cloud catalog gpu --json && loaf cloud catalog image --json
loaf cloud list --json
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --region west-B,beijing-D --json
loaf cloud acquire <alias> --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --region west-B,beijing-D --image <id> --continuous -y --json
loaf cloud acquire <alias> --clone-from <alias> --replace --release-source -y --json
loaf cloud start <alias> --no-gpu -y --json # cheap data rescue when GPU host is NO_STOCK
loaf cloud stop <alias> -y --json           # power off instance
loaf cloud release <alias> -y --json        # permanent destruction
loaf machine ssh-config --write --json      # export ~/.ssh/config.d/loaf for native ssh / IDE Remote
```

## Exit Codes & Auto-Stop Semantics
| Exit | Meaning | Agent Action |
|---|---|---|
| `0` | Command succeeded | Check `data.status` / `data.exit_code` (a failed run still exits `0` from `run`/`status`) |
| `1` | Operation failed / partial | Read `error.code`, `error.hint`, `error.detail` (e.g. `SYNC_TOO_LARGE` lists top-5 files) |
| `2` | Invalid flags or config | Fix args/`loaf.toml`; run `loaf help <cmd> --json` |
| `3` | Unconfirmed mutation (`*_UNCONFIRMED`, `SUBMISSION_UNKNOWN`) | **Do not retry blindly**—query `status`/`inspect`/`cloud reconcile` |

- **Auto-stop**: Foreground `run --wait ... --auto-stop` and `wait ... --auto-stop` on cloud targets stop the instance via the provider `power_off` API **only** after runs finish and `--pull` succeeds. Detached `run --auto-stop` (no `--wait`) and `queue enable --idle-shutdown` trigger remote host `shutdown` (zero cloud credentials on remote).

## `loaf.toml` Schema & Remote Defaults
```toml
target = "gpu"
shared_dirs = [".venv", "data"]             # top-level ONLY; symlinked from <project>/shared/<dir> into CoW work/
[run]
setup = "conda activate ml"                 # runs in bash (auto-sources conda.sh), chains via exec "$@"
[outputs]
paths = ["outputs"]
[sync]
exclude = ["scratch/", "!weights/small.pt"] # default guard: 50 MiB/file, 200 MiB total (--allow-large to override)
[status]
limit = 20
```
- **Security**: `loaf.toml`, `.git`, `.env*`, and key files are always excluded from sync. `[notify].bearer_env` is **user `config.toml` only** (rejected in `loaf.toml`).
- **Auto-PATH & Cache**: Remote `run`/`exec` prepend `shared/.venv/bin`, `~/.local/bin`, Conda, and CUDA to `PATH`, set `PYTHONUNBUFFERED=1`, default `UV_CACHE_DIR`/`PIP_CACHE_DIR`/`HF_HOME`/`TORCH_HOME` under `<remote_base>/.cache/`, and auto-detect `/root/autodl-tmp` on AutoDL.
