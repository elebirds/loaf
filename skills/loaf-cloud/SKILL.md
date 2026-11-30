---
name: loaf-cloud
description: Discover AutoDL GPU offers, manage explicitly authorized instance acquisition and lifecycle, and connect bound instances to native SSH.
---

# Loaf AutoDL lifecycle

## Establish authority before changing an instance

- For `cloud acquire`, `start`, `stop`, or `release`, get explicit user authorization for the account, instance or purchase conditions, and operation. Then pass **both** `-y` and `--json`; never use `-i`. Confirmation flags do not grant authority. Get separate explicit approval for source release and automatic shutdown.
- Never replay exit `3` or `CLOUD_UNCONFIRMED`. Inspect `loaf cloud requests REQUEST --json`, verify the outcome in the provider console, then reconcile the original request with `loaf cloud reconcile REQUEST --instance INSTANCE --json`. Use `--no-instance -y` instead only after confirming there was no allocation and receiving approval to resolve the receipt.
- If the instance exists but SSH readiness did not finish, use `loaf cloud bind gpu --request REQUEST --json`; do not order a replacement.

## Discover and acquire

```bash
loaf cloud catalog region --json
loaf cloud catalog gpu --json
loaf cloud catalog image --json
loaf cloud list --json
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --json
# After approval: order at most one instance, polling within the approved pool.
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --image IMAGE --continuous -y --json
```

Use canonical catalog IDs and the approved account/product. Confirm the effective price cap (CNY per instance per hour) and use `cloud acquire ... --dry-run --json` to inspect the plan offline before ordering.

## Recover, replace, or shut down

```bash
loaf cloud start gpu --no-gpu -y --json
loaf cloud acquire gpu --clone-from gpu --replace --release-source --max-compute-hourly-price 3.00 -y --json
loaf cloud stop gpu -y --json
loaf cloud release gpu -y --json
```

On `NO_STOCK`, use no-GPU boot to retrieve data, or clone a **stopped** source in place. Omit `--release-source` unless the user also approved destroying the original instance; release happens only after copy and SSH readiness. Finish active work and pull needed outputs before an authorized release. Use `cloud stop` for the entire instance and `loaf stop ID` for a run.

## Connect with native SSH and IDEs

- Bind an existing instance with `loaf cloud bind gpu --instance INSTANCE --json`. After SSH readiness, Loaf attempts to add the first usable local `id_ed25519.pub`, `id_ecdsa.pub`, or `id_rsa.pub` once to remote `~/.ssh/authorized_keys`. This enables native key login without a remote password prompt when it succeeds and your client has the corresponding private key.
- On first bind without `--remote-dir`, a writable `/root/autodl-tmp` becomes the base for `/root/autodl-tmp/loaf/projects`.
- Export with `loaf machine ssh-config --write --json` for native `ssh gpu`, VS Code Remote, and Cursor. `loaf machine remove gpu --json` also removes the matching `Host` block from an existing `~/.ssh/config.d/loaf`; it does not release the instance.

See the [AutoDL guide](../../manual/en/cloud.md) for provider options, and [loaf](../loaf/SKILL.md) for submitting and observing work.
