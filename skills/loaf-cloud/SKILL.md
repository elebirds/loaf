---
name: loaf-cloud
description: Discover AutoDL GPU offers or Google Colab runtimes, manage explicitly authorized instance acquisition and lifecycle, and connect bound AutoDL instances to native SSH.
---

# Loaf AutoDL lifecycle

## Inspect before ordering

- Use `loaf cloud list --json` or `loaf cloud info INSTANCE --json` for GPU model/count, hourly instance price, billing mode and `no_gpu` when reported.
- Use `loaf cloud catalog gpu|region|image --json` to find canonical IDs. `cloud search --json` shows matching offers and `rejected_summary` by reason; add `--show-rejected` for details per offer.
- `cloud search` reads once. Use `loaf cloud search --watch 10m --json` to monitor stock without ordering. Read NDJSON through `end` or `error`. A match does not stop monitoring or authorize acquisition.

```bash
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --json
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --image IMAGE --dry-run --json
```

## Act only within the approved scope

- For `acquire`, `start`, `stop`, `resize`, `restart`, or `release`, get explicit authorization for the account/product, instance or purchase conditions, and operation. Then pass `-y --json`, not `-i`. Get separate approval for automatic shutdown.
- `cloud acquire` can order at most one instance per invocation; set `--wait 0s` for one try or pass the approved duration. Use `--wait forever` only for authorized indefinite polling within the approved pool. Compute limits are CNY per instance per hour. Add `--webhook URL` for the foreground acquisition result; acquiring does not start a workload.
- For an existing Standard pay-as-you-go instance, check `idle_gpus`, `paid_data_disk_gb`, `storage_daily_price`, `release_at` and `rent_deadline`. An estimated release is marked `release_estimated`. Stopped paid disks still cost money.
- On `NO_STOCK`, prefer waiting on the same host when requested. With approved time and price limits use `loaf cloud start gpu --wait-gpu 2h --max-compute-hourly-price 3.00 --wait 2m -y --json`. Use `--wait-gpu forever` only for authorized indefinite foreground waiting. `--wait` observes power after acceptance. Use `--run RUN_ID` instead of the alias to follow the original cloud binding.
- Quote a target total with `loaf cloud resize gpu --data-disk 200GB --quote --json`. After approval use the returned instance ID, account and product, same target, approved `--max-storage-daily-price` and `-y --json`. Reconcile accepted or uncertain changes. Never restart to apply a change without permission.
- With separate restart approval use `cloud resize ... --restart` or `cloud restart gpu --wait 3m -y --json` on a running Standard pay-as-you-go instance. Check external work and the approved hourly cap. Read `restart.status` separately from resize status. If busy or pending, avoid another resize.
- Standard creation and cloning accept `--data-disk 300GB` for total capacity, or `--expand-data-disk 200` for paid capacity. Check source and destination constraints and the approved `--max-storage-daily-price`.
- With permission to interrupt all work on a Standard pay-as-you-go instance, use `--shutdown-after 6h` or `--shutdown-at` with a zoned RFC3339 minute on acquire, start or direct run. Confirm `shutdown.status` and `cloud info`. For an authorized timer edit use `cloud stop INSTANCE` with exactly one of `--after 3h`, `--at TIMESTAMP`, `--extend 1h` or `--cancel-schedule` and `-y --json`. Omitting the edit powers off immediately. A timer failure can leave the instance billing. Verify the exact ID and reconcile the timer request before any further edit. Resuming a binding does not set a timer.
- For a finished task, `loaf cloud stop --run RUN_ID -y --json` shuts down the entire original instance after checking Loaf activity. Verify other users and external work separately. Never bypass a refusal by stopping the alias.
- Other recovery choices need their own approval. Use an authorized `loaf cloud start gpu --no-gpu -y --json` to retrieve data, or clone a stopped source with `cloud acquire gpu --clone-from gpu --replace`. The alias switches only after copy and SSH readiness. Omit `--release-source` unless destruction of the old instance is separately approved.
- Finish active work and retrieve needed data before release. Use `cloud stop` for the entire instance and `loaf stop ID` for one run.

## Recover the original request

- On exit 3 or `CLOUD_UNCONFIRMED`, do not replay. Inspect `loaf cloud requests REQUEST --json`, using `error.blocking_request_id` when present. Verify the outcome in AutoDL; reconcile the original request with `cloud reconcile REQUEST --instance INSTANCE --json` when needed.
- If a receipt is `created`, resume with `loaf cloud bind --request REQUEST --json`. For an authorized release, use the receipt's instance ID and account/product, not the alias. If it was already removed, `cloud reconcile REQUEST --json` can settle it as `released`.
- Use `--no-instance -y` to settle an uncertain purchase only after confirming no instance was created and obtaining approval.

## Connect

- Bind a known instance with `loaf cloud bind gpu --instance INSTANCE --json`. `ssh_key_authorized: true` means the default local public key is installed; native SSH also needs its private key.
- Export with `loaf machine ssh-config --write --json` for `ssh gpu` and IDEs. `loaf machine remove gpu --json` removes the alias and its exported block, not the instance.

## Google Colab (`api` and `tun` backends)

- Choose the backend explicitly (`api` for `colaboratory.googleapis.com/v1beta` with `--quota-project` / `adc`; `tun` for zero-GCP OAuth2 or `cloud login --provider colab --from-colab-cli`). Never silently switch backends during a mutation.
- Discover eligible models with `loaf cloud catalog gpu --account ACCOUNT --json` and preview offline with `--dry-run --json`.
- Enforce safe polling (`>= 30s`, default `60s`) and use ordered fallback pools (`--pool 'H100,G4,A100,L4'`, `--colab-high-mem`, optional `--min-ccu-balance`). Stop immediately on `CLOUD_ACCOUNT_RESTRICTED`, `CLOUD_QUOTA_EXCEEDED`, `CLOUD_TOO_MANY_INSTANCES`, `CLOUD_PRECONDITION_FAILED`, or `CLOUD_QUOTA_PROJECT_DENIED`.
- Colab targets bind via HTTPS proxy readiness (no SSH yet). Reveal short-lived proxy tokens only when needed via `loaf cloud credentials ALIAS --show-token --json`.
- Use explicit time-bounded `loaf cloud keepalive ALIAS --for 30m` when holding a runtime before handoff (add `--release-on-exit -y` only with destruction approval), and always `loaf cloud release ALIAS -y --json` when finished.

See the [cloud guide](../../manual/en/cloud.md) and [loaf](../loaf/SKILL.md) for running workloads.
