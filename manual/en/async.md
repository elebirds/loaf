# Share a machine and receive notifications

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/async.md)

## Share one GPU across projects

Enable the queue once for the machine and remote SSH user. A new queue defaults to one slot. If `loaf version --json` reports v0.2.1, follow the [v0.2.1 queue guide](https://github.com/elebirds/loaf/blob/v0.2.1/manual/en/async.md) and use `run --queue`.

```bash
loaf queue enable --target gpu
```

Submit from each project. Aliases for the same remote user share capacity. Ordinary runs use an enabled queue automatically. The example requires queuing by setting the default priority explicitly, so a disabled queue cannot lead to a direct launch.

```bash
loaf run --target gpu --priority 0 --job-key baseline --json -- python3 train.py
```

By the time a job enters the queue, Loaf has copied the selected code and saved its command and environment overrides. Later edits on your laptop affect future submissions. Shared directories such as `data/` and `.venv/` stay live. Finish uploads or package updates before submitting jobs that need them.

Before suspending a session, the host saves its ID and the full `data.run_id` together. Two projects can use the same job key, so always route results by run ID. With the same local state, start one background process per ID from any directory. Each download goes to `loaf-results/ID/` in the original project.

```bash
loaf wait ID --pull --json
```

The model can pause while this command runs. The host stays available to collect results and resume the matching session. If it disconnects, the remote queue continues. After a restart, restore each pending wait with its original ID and download options. Match the returned `data.run_id` and check [the outcome](json.md) before resuming that session. A timeout or interrupted wait leaves the mapping pending. A completed job frees its slot independently of download and analysis.

## Inspect or adjust the queue

| Command | Meaning |
| --- | --- |
| `loaf queue --target gpu` | Show active and waiting work. Locally known rows include project name and optional job key. Unmatched rows retain their remote IDs. |
| `loaf queue pause` | Accept new jobs and hold dispatch. Running jobs continue. |
| `loaf queue resume` | Resume dispatch, including after a reboot. |
| `loaf stop ID` | Cancel before launch when possible, otherwise stop the verified run. |
| `loaf queue disable` | When idle, turn off queuing and its shutdown timer. Subsequent runs start directly. |

The control commands use the selected machine unless given `--target`. A run uses the queue even when dispatch is paused. `run --priority 10` moves ahead of waiting jobs with lower priorities. Default priority is 0. Ties follow remote admission order. Existing reservations keep their slots.

`--priority` conflicts with `--direct`. If Loaf cannot determine whether a queue is enabled, it stops the submission. `run --direct` deliberately bypasses the queue once. Exec, native SSH and other remote users can also compete for the same GPU. The queue cannot enforce exclusivity outside Loaf.

A reservation occupies a slot before the program starts. Use `loaf status ID --refresh` to check execution. With no work or idle shutdown timer, the Coordinator normally exits after five idle minutes. If a reboot leaves work waiting, use `loaf queue resume`.

On a clone, listing the queue never changes its identity. `queue enable` can adopt the copy only when there are no queued or reserved jobs. Use `queue reset` only to recover a stuck queue. On the same host it refuses live or uncertain launches and retains waiting jobs. On a clone it closes unfinished requests inherited from the original. It clears the queue webhook. Check [recovery](troubleshooting.md) first.

## Multiple GPUs

```bash
loaf queue enable --target gpu --slots 2 --gpus 0,1,2,3 --gpus-per-slot 2
loaf queue enable --target gpu --idle-shutdown 0s
```

The first line assigns devices 0,1 to one slot and 2,3 to the other. The second turns off only idle shutdown. **Updating an enabled queue keeps every omitted capacity setting.** To change the split, provide all affected values together.

- First enable after setup or disable defaults to one slot, probes `nvidia-smi` and divides detected GPUs across slots, rounding down. With no GPUs it limits concurrency only. Explicit `--gpus-per-slot` requires detected or configured devices. Use `--gpus` to supply the pool if detection fails.
- Choose 1–64 slots and distinct device IDs. All slots must fit the pool. The queue sets `CUDA_VISIBLE_DEVICES`. Remove that variable from `run.env` and `-e` for queued runs. Wait for active reservations to finish before replacing their pool or width.
- `queue list --limit N` returns up to 100 rows by default, at most 1000. `position` counts waiting jobs from 1. `slot_index` counts allocated slots from 0. Local `status` remains a history view.

## Shutdown requires separate permission

| Goal | Option |
| --- | --- |
| Limit a task, keep the host on | `run --max-runtime 2h` |
| Shut down after the whole queue is idle | `queue enable --idle-shutdown 15m` |
| Shut down after a dedicated direct run | `run --direct --auto-stop` |
| Collect results before a supported cloud shutdown | `wait ID --pull --auto-stop` |
| Set an AutoDL power deadline that may interrupt any work | [Provider timer](cloud.md) |

- `--max-runtime` counts from program start, excluding queue time. At the limit, expect `stopped` with `MAX_RUNTIME_EXCEEDED`. A time limit alone never powers off the machine.
- `run --auto-stop` is for direct runs only. Success, failure and reaching the time limit qualify. Manual stops, queue cancellation and lost runs do not. A detached run uses remote shutdown. When waiting in the foreground for a cloud run or for downloads, Loaf delays the remote fallback by 60 seconds. It may remain armed after disconnection.
- `wait ID --pull --auto-stop` requires a supported cloud binding. A canceled or timed-out wait sends no shutdown request. On success the requested download must finish first. These rules govern this wait only. Check for earlier timers separately.
- If `auto_stop.status` is `skipped`, keep the run result and downloaded files. Check `auto_stop.error` for other work (`QUEUE_NOT_IDLE`, `MACHINE_NOT_IDLE`) or missing evidence (`QUEUE_STATUS_UNAVAILABLE`, `SHUTDOWN_UNVERIFIED`). Verify the original machine before taking further action.

Queue idle shutdown also checks for direct runs and active project transfers. It cannot account for external jobs or wait for offline clients to download files.

### Before destroying a disk

Finish or stop active work and pull the files you need. Local history, saved outcomes, job keys, cloud receipts and downloaded files survive. Destroying the disk removes the run control records, queue, shared data, logs and outputs stored on it. A cached `succeeded` result cannot recover those files.

## Optional HTTP notifications

In your personal `config.toml`, reference a secret by environment variable name. Set it in the submitting shell or omit `bearer_env` for an unauthenticated endpoint.

```toml
[notify]
webhook = "https://hooks.example/loaf"
bearer_env = "LOAF_HOOK_TOKEN"
```

Run uses the current settings. The queue captures its idle notification settings on fresh enable. To change them, disable the idle queue, update the file and enable again with the desired capacity and timer. Wait sends no webhook.

A `run.completed` POST carries `run_id`, `status`, `occurred_at` and any available `exit_code` after the result is saved. The queue sends `queue.idle_shutdown` before its final idle check. The optional `auto_stopped` flag signals shutdown intent. Verify power state separately.

A successful run can send this body.

```json
{"event":"run.completed","run_id":"r_0123456789abcdef01234567","target":"lab","status":"succeeded","exit_code":0,"occurred_at":"2026-01-01T00:00:02Z"}
```

Delivery has a 10-second timeout, follows no redirects and cannot change the run outcome. A failure before dispatch may produce no notification. Payloads can include job keys and failure logs. Avoid printing secrets. Bearer tokens require HTTPS. Plain HTTP outside loopback requires explicit `allow_insecure_http = true`.
