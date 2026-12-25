---
name: loaf-cloud
description: Find AutoDL GPU capacity or Google Colab runtimes and manage authorized purchases, bindings, power, storage and release with Loaf.
---

# Loaf cloud operations

Check `loaf help cloud acquire --json` for the installed contract. Pin the account, product and instance or purchase conditions. Explicit approval must cover the operation, costs and wait duration. Only then use `-y --json`. Obtain separate authority for restart, shutdown, source release or destruction. Keep credentials and proxy tokens out of transcripts.

## Choose an operation

- Existing AutoDL instance. Read `loaf cloud info gpu --json`. If stopped and short of GPUs, use an approved `cloud start gpu --wait-gpu 2h --max-compute-hourly-price 3.00 --wait 2m`. The first wait is for stock, the second for power. Use `--run ID` to follow a run's original instance. Maintenance startup with `--no-gpu` also needs approval.
- New rental. Find IDs with `cloud catalog gpu`, `cloud catalog region` and `cloud catalog image`. Search once or watch inventory with `cloud search --watch 10m --json` (NDJSON). Replace the example limits and image with the user's choices.

```bash
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --json
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --image IMAGE --wait 30m --dry-run --json
```

A preview is offline. Remove `--dry-run` and add `-y` only for an authorized order. Each invocation can rent one instance. Compute caps apply to the whole instance per hour. Paid storage has a separate daily cap and can keep billing while stopped.

- Clone a stopped source with `cloud acquire gpu-copy --clone-from gpu`. Use `--replace` only to rebind an alias. Omit `--release-source` unless destruction is approved.
- Quote total disk capacity with `loaf cloud resize gpu --data-disk 200GB --quote --json`. Pin the quoted instance and daily limit for a purchase. Check `restart.status` separately.
- Colab uses `api` with a quota project or `tun` with OAuth. Keep the selected backend. Check `cloud catalog gpu` and CCU limits. Use bounded foreground `cloud keepalive ALIAS --for 30m`. Release only with approval.

## Recover the original operation

Save request and instance IDs, including on failure. On exit 3 or `CLOUD_UNCONFIRMED` inspect `loaf cloud requests REQUEST --json`. Use `error.blocking_request_id` when present. Check provider state, then `cloud reconcile REQUEST --instance INSTANCE` if needed. Never repeat a purchase or declare `--no-instance` without verification and permission.

For a created instance, continue with `loaf cloud bind --request REQUEST --json`. Acquisition leaves workload submission to the caller. Colab exposes a proxy, while AutoDL supports SSH. Before powering off or releasing an instance, check other users and retrieve needed outputs. `loaf stop ID` affects only one run.

[Cloud guide](../../manual/en/cloud.md) · [Run Skill](../loaf/SKILL.md)
