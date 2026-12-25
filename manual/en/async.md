# Share a machine and receive notifications

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/async.md)

## Share one GPU across projects

Enable the queue once for the machine and remote SSH user. One slot is enough to run one job at a time.

```bash
loaf queue enable --target gpu
```

Submit from each project. Different aliases for the same remote user share capacity.

```bash
loaf run --target gpu --job-key baseline --json -- python3 train.py
```

For each accepted task, the host saves the originating session and `data.run_id`. With the same local state, start one background process per ID from a common directory.

```bash
loaf wait ID --pull --into ./results --json
```

The model can pause while this command runs. The host stays available to collect results and resume the matching session. If it disconnects, the remote queue continues. Start the wait again with the saved ID. Check [the outcome](json.md) before resuming. A completed job frees its slot independently of download and analysis.

## Inspect or adjust the queue

| Command | Meaning |
| --- | --- |
| `loaf queue --target gpu` | Show active and waiting work. Locally known rows include project name and optional job key. Unmatched rows retain their remote IDs. |
| `loaf queue pause` | Accept new jobs and hold dispatch. Running jobs continue. |
| `loaf queue resume` | Resume dispatch, including after a reboot. |
| `loaf stop ID` | Cancel before launch when possible, otherwise stop the verified run. |
| `loaf queue disable` | When idle, turn off queuing and its shutdown timer. Subsequent runs start directly. |

The control commands use the selected machine unless given `--target`. A run uses the queue even when dispatch is paused. `run --priority 10` moves ahead of waiting jobs with lower priorities. Default priority is 0. Ties follow remote admission order. Existing reservations keep their slots.

`run --direct` deliberately bypasses the queue once. Exec, native SSH and other remote users can also compete for the same GPU. The queue cannot enforce exclusivity outside Loaf.

Use `queue reset` only to recover a stuck queue. On the same host it refuses live or uncertain launches and retains waiting jobs. On a clone it closes unfinished requests inherited from the original. It clears the queue webhook. Check [recovery](troubleshooting.md) first.

## Multiple GPUs

```bash
loaf queue enable --target gpu --slots 2 --gpus 0,1,2,3 --gpus-per-slot 2
loaf queue enable --target gpu --idle-shutdown 0s
```

The first line assigns devices 0,1 to one slot and 2,3 to the other. The second turns off only idle shutdown. **Updating an enabled queue keeps every omitted capacity setting.** To change the split, provide all affected values together.

- First enable after setup or disable defaults to one slot, probes `nvidia-smi` and divides detected GPUs across slots, rounding down. With no GPUs it limits concurrency only.
- Choose 1–64 slots and distinct device IDs. All slots must fit the pool. The queue sets `CUDA_VISIBLE_DEVICES`. Remove that variable from `run.env` and `-e` for queued runs. Wait for active reservations to finish before replacing their pool or width.
- `queue list --limit N` returns up to 100 rows by default, at most 1000. `position` counts waiting jobs only. Local `status` remains a history view.

## Shutdown requires separate permission

| Goal | Option |
| --- | --- |
| Limit a task, keep the host on | `run --max-runtime 2h` |
| Shut down after the whole queue is idle | `queue enable --idle-shutdown 15m` |
| Shut down after a dedicated direct run | `run --direct --auto-stop` |
| Collect results before a supported cloud shutdown | `wait ID --pull --auto-stop` |
| Set an AutoDL power deadline that may interrupt any work | [Provider timer](cloud.md) |

Single-run auto-stop applies after success, failure or a runtime limit. A foreground direct run can defer remote shutdown for retrieval. A disconnected client may leave the remote fallback armed. If a shutdown is skipped, inspect `auto_stop` and other work before acting. Queue idle checks include other Loaf activity. External work and offline downloads are outside that guarantee.

## Optional HTTP notifications

In your personal `config.toml`, reference a secret by environment variable name. Set it in the submitting shell or omit `bearer_env` for an unauthenticated endpoint.

```toml
[notify]
webhook = "https://hooks.example/loaf"
bearer_env = "LOAF_HOOK_TOKEN"
```

Run uses the current settings. The queue captures its idle notification settings on fresh enable. To change them, disable the idle queue, update the file and enable again with the desired capacity and timer. Wait sends no webhook.

A `run.completed` POST carries `run_id`, `status`, `occurred_at` and any available `exit_code` after the result is saved. The queue sends `queue.idle_shutdown` before its final idle check. Verify power state separately.

Delivery has a 10-second timeout, follows no redirects and cannot change the run outcome. A failure before dispatch may produce no notification. Payloads can include job keys and failure logs. Avoid printing secrets. Bearer tokens require HTTPS. Plain HTTP outside loopback requires explicit `allow_insecure_http = true`.
