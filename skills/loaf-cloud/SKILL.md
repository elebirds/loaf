---
name: loaf-cloud
description: Discover AutoDL GPU offers, manage explicitly authorized instance acquisition and lifecycle, and connect bound instances to native SSH.
---

# Loaf AutoDL lifecycle

## Inspect before ordering

- Use `loaf cloud list --json` or `loaf cloud info INSTANCE --json` for GPU model/count, hourly instance price, billing mode and `no_gpu` when reported.
- Use `loaf cloud catalog gpu|region|image --json` to find canonical IDs. `cloud search --json` shows matching offers and `rejected_summary` by reason; add `--show-rejected` for details per offer.

```bash
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --json
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --image IMAGE --dry-run --json
```

## Act only within the approved scope

- For `acquire`, `start`, `stop`, or `release`, get explicit authorization for the account/product, instance or purchase conditions, and operation. Then pass `-y --json`, not `-i`. Get separate approval for automatic shutdown.
- `cloud acquire` can order at most one instance per invocation; `--continuous` polls within the approved pool. Compute limits are CNY per instance per hour. Add `--webhook URL` for the foreground acquisition result; acquiring does not start a workload.
- On `NO_STOCK`, use an authorized `loaf cloud start gpu --no-gpu -y --json` to retrieve data, or clone a stopped source with `cloud acquire gpu --clone-from gpu --replace`. The alias switches only after copy and SSH readiness. Omit `--release-source` unless destruction of the old instance is separately approved.
- Finish active work and retrieve needed data before release. Use `cloud stop` for the entire instance and `loaf stop ID` for one run.

## Recover the original request

- On exit 3 or `CLOUD_UNCONFIRMED`, do not replay. Inspect `loaf cloud requests REQUEST --json`, using `error.blocking_request_id` when present. Verify the outcome in AutoDL; reconcile the original request with `cloud reconcile REQUEST --instance INSTANCE --json` when needed.
- If a receipt is `created`, resume with `loaf cloud bind --request REQUEST --json`. For an authorized release, use the receipt's instance ID and account/product, not the alias. If it was already removed, `cloud reconcile REQUEST --json` can settle it as `released`.
- Use `--no-instance -y` to settle an uncertain purchase only after confirming no instance was created and obtaining approval.

## Connect

- Bind a known instance with `loaf cloud bind gpu --instance INSTANCE --json`. `ssh_key_authorized: true` means the default local public key is installed; native SSH also needs its private key.
- Export with `loaf machine ssh-config --write --json` for `ssh gpu` and IDEs. `loaf machine remove gpu --json` removes the alias and its exported block, not the instance.

See the [AutoDL guide](../../manual/en/cloud.md) and [loaf](../loaf/SKILL.md) for running workloads.
