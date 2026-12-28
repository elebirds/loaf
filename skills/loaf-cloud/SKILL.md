---
name: loaf-cloud
description: Find AutoDL GPU capacity or Google Colab runtimes and manage authorized purchases, bindings, power, storage and release with Loaf.
---

# Loaf cloud operations

Check `loaf help cloud acquire --json` for the installed contract. Terminal examples with `-i` require human interaction and conflict with `--json`. Pin the account, product and instance or purchase conditions. Explicit approval must cover the operation, costs and wait duration. Only then use `-y --json`. Obtain separate authority for restart, shutdown, source release or destruction. Keep credentials and proxy tokens out of transcripts.

## Choose an operation

- Existing AutoDL instance. Read `loaf cloud info gpu --json`. For `NO_STOCK` on a stopped Standard instance, wait on the original host within the approved budget. In `loaf cloud start gpu --wait-gpu 2h --max-compute-hourly-price 3.00 --wait 2m -i`, the first wait is for stock, the second for power. Use the approved cap and duration. Use `--run ID` to follow a run's original instance. Maintenance startup with `--no-gpu` also needs approval.
- New rental. Find IDs with `cloud catalog gpu`, `cloud catalog region` and `cloud catalog image`. AutoDL Standard defaults to public regions. Use `--region` for a specific scope, including enterprise regions. Search once or watch inventory with `cloud search --watch 10m --json` (NDJSON). Watching continues after a match and never places an order. Use `--show-rejected` to diagnose an empty search. Replace the example limits and image with the user's choices.

```bash
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --json
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --image IMAGE --wait 30m --dry-run --json
```

A preview is offline. Remove `--dry-run` and add `-y` only for an authorized order. Each invocation can rent one instance. Acquisition leaves workload submission to the caller. Compute caps apply to the whole instance per hour. Paid storage has a separate daily cap and can keep billing while stopped. For `PRICE_LIMIT_EXCEEDED` or `PRICE_UNVERIFIABLE`, recheck the quote and keep the approved caps.

- Clone a stopped source with `cloud acquire gpu-copy --clone-from gpu`. Use `--replace` only to rebind an alias after copying and SSH readiness. The alias can still point to the old instance during recovery. Omit `--release-source` unless destruction is approved.
- Quote total disk capacity with `loaf cloud resize gpu --data-disk 200GB --quote --json`. Pin the quoted instance and daily limit for a purchase. Check `restart.status` separately.
- Colab uses `api` with a quota project or `tun` with OAuth. Keep the selected backend. Check `cloud catalog gpu` and CCU limits. Use bounded foreground `cloud keepalive ALIAS --for 30m`. Colab uses a short-lived HTTPS proxy and cannot run SSH commands. `--release-on-exit` needs explicit destruction approval.

## Power and timer checks

- For `cloud start --run ID` or `cloud stop --run ID`, read `loaf status ID --local --json` and return to `data.project_root`. Omit the alias, account and product. Check other users and external work and retrieve needed outputs before shutting down. `RUN_BOOT_CHANGED` means the original boot could not be verified. Never bypass a refused shutdown by stopping the alias.
- On AutoDL Standard, `cloud stop INSTANCE` without a timer option powers off immediately. To edit the provider deadline use exactly one of `--after`, `--at`, `--extend` or `--cancel-schedule`. Verify `cloud info` even after launch or timer failure. The instance may keep billing or the timer may still interrupt downloads.
- Save `shutdown.request_id` separately. Reconcile a pending timer, resize, power change or release with its own `cloud reconcile REQUEST`. Resume binding with the acquisition request.

## Recover the original operation

For `error.reason=local_schema_mismatch`, check receipts with the original client before any [local reset](../../manual/en/upgrading.md). An empty database cannot rule out an earlier order.

Save request and instance IDs, including on failure. On exit 3 or `CLOUD_UNCONFIRMED` inspect `loaf cloud requests REQUEST --json`. Use `error.blocking_request_id` when present.

For AutoDL, read `provider_code` and `provider_message` in the error or receipt for the platform's explanation. An acquisition receipt with `status=not_created` and `attempts=0` can explain a failed inventory or price lookup. Provider messages may contain sensitive text. Base recovery on Loaf's `error.code` and verified instance state. For an uncertain AutoDL order, check the original account and product with the suggested `cloud list` command and `--json`. Check `data.complete` and compare instance IDs. If you identify the instance, use `cloud reconcile REQUEST --instance INSTANCE`. Never repeat a purchase or declare `--no-instance` without verification and permission.

If the initial local write failed with `not_created`, zero attempts and an empty request ID, no order was sent. Fix local storage first. For `error.stage=save_acquisition`, keep both IDs and run the suggested reconciliation after verifying the instance. Check the shutdown timer separately.

For a saved `created` receipt, continue with `loaf cloud bind --request REQUEST --json`. Before an approved release, retrieve needed outputs and confirm the instance ID, account and product from the receipt. `loaf stop ID` affects only one run. Removing an alias leaves the instance in place.

For native AutoDL access, check `ssh_key_authorized` and the matching local private key. Preview `loaf machine ssh-config` before exporting with `loaf machine ssh-config --write --json`.

[Cloud guide](../../manual/en/cloud.md) · [Run Skill](../loaf/SKILL.md)
