# Use AutoDL resources explicitly

[Home](../../README.md) · [Command reference](commands.md) · [简体中文](../zh-Hans/cloud.md)

## Choose the operation

Use direct commands to manage cloud accounts and instances:

```bash
loaf cloud login --prompt main --default
loaf cloud list
loaf cloud info INSTANCE_ID
loaf cloud acquire -i
```

`loaf cloud acquire -i` opens a concise 4-step inline interactive flow for
choosing GPUs, environments, and budgets (or cloning an existing cloud alias).
Other operations execute directly with explicit arguments and single
confirmations when needed. `loaf cloud --help` groups common commands
(`list`, `search`, `acquire`, lifecycle operations) separately from advanced
commands such as `catalog`, `profile`, `requests` and `reconcile`. Bare
`loaf cloud`, with or without `-i`, shows the same offline help. Use `--json`
for automation; it cannot combine with `-i`.
Give agents the [loaf-cloud Skill](../../skills/loaf-cloud/SKILL.md) for
discovery and explicitly authorized instance changes.

`cloud list` and `cloud info` show the GPU model and count, hourly instance
price, payment mode, and a no-GPU indicator when the provider reports them.
A no-GPU boot can still show the instance's configured GPU model and count.

## Rent or clone a GPU interactively (`-i`)

```bash
loaf cloud acquire -i
```

With `-i`, Loaf runs four lightweight inline prompts (automatically skipping
steps already supplied by flags or a `--profile`):

1. **Mode:** Create a blank instance or clone an existing saved cloud machine
   (skipped if `--clone-from` is set or no cloud aliases exist yet).
2. **Compute & budget:** Search GPU models, card count, regions (grouped by
   data center), hourly compute price cap, and waiting mode (`--continuous` or
   finite `--wait`). When cloning, keep the inherited GPU spec or change the
   model, card count, or ordered price pool. The source region and image stay fixed.
3. **Environment & alias:** Pick a base or private image (skipped in clone
   mode), choose the target alias, and optionally confirm `--replace` /
   `--release-source`.
4. **Review & confirm:** Displays the resolved summary plus an equivalent
   single-line CLI command on stderr, optionally saves the selection as a
   personal profile, and asks for explicit confirmation before placing at most
   one order.

During polling, clone copying, and SSH readiness probing, Loaf prints concise
timestamped single-line progress updates to stderr (`--progress=auto|plain|json|none`).
Ctrl+C cancels waiting without shutting down an instance that was already
created. Passing `--yes`, `--dry-run`, or `--json` skips interactive prompts
completely.

### Discover choices and reuse profiles

```bash
loaf cloud catalog gpu --query 4090
loaf cloud catalog region
loaf cloud catalog image --query PyTorch
loaf cloud catalog image --kind private
loaf cloud account use main
loaf cloud profile list
loaf cloud profile show train
loaf cloud profile save train --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --image IMAGE
loaf cloud profile remove train -y
```

Catalog commands return canonical IDs, not live stock. Standard regions and Pro
data centers use different IDs. `profile save` stores personal preferences
offline in `~/.config/loaf/config.toml` (use `--replace` to overwrite);
`profile remove` deletes only the personal profile, leaving any project profile
in `loaf.toml` untouched.

## Fast multi-tier sniping and automation

Use `--pool` to express ordered GPU/price priority tiers in a single command
(or `pool = [...]` in a profile):

```bash
# Offline validation: no credentials, network, IDs, or state writes.
loaf cloud acquire gpu --profile train --dry-run --json

# Get a bounded, read-only stock and price snapshot first.
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --json
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --show-rejected --json

# Multi-tier priority pool sniping (prefers RTX 4090 <= 2.6, else RTX 4090D <= 2.2):
loaf cloud acquire gpu \
  --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' \
  --region northwest,neimeng \
  --image IMAGE_UUID \
  --continuous --webhook https://hooks.example/loaf -y

# Pin an exact offer returned by `cloud search` (never substitutes another host):
loaf cloud acquire gpu --offer OFFER_ID \
  --image IMAGE_UUID --max-compute-hourly-price 2.50 -y --json
```

`cloud search --json` returns counts by rejection reason in
`rejected_summary`. Add `--show-rejected` to include reasons by offer ID in
`rejected`; the counts remain available and empty maps are omitted.

How acquisition works:
- **Priority pool matching:** Tiers in `--pool` are evaluated in order; within
  the highest-priority tier that has stock, offers are ranked by hourly compute
  price ascending. `--pool` cannot combine with `--gpu-model` in the same layer.
- **Bounded concurrent quotes (Standard):** `cloud search` quotes up to 25
  shortlisted candidates, with at most 5 live quotes in flight. An above-cap
  list price can still make the shortlist if a potential 15% member or
  student discount would put it within budget. The live quote, not the list
  hint, must meet the effective price cap.
- **Direct ordering without redundant rescans:** Loaf writes a durable local
  intent receipt, performs one exact pre-creation quote check on the winning
  offer, and submits immediately without a second full-page rescan.
- **Concurrent polling for different aliases:** Independently authorized
  acquisitions can poll concurrently, even on the same account. Loaf allows
  one acquisition per alias at a time and serializes paid attempts per account;
  a competing attempt can return `CLOUD_BUSY`. Each command may buy one instance.
- **High-frequency jittered polling:** `poll_interval` defaults to **`2s`**
  (configurable down to `1s`, up to `10m`) with jitter and automatic backoff on
  429/5xx responses. `--continuous` waits until matched or canceled; `--wait`
  caps finite waiting up to `24h`; `--wait 0s` tries once.
- **Silent 401 session renewal:** When an AutoDL web session expires during
  overnight `--continuous` sniping and a login digest is saved, Loaf silently
  reauthenticates and updates the local credential store (failing immediately on
  `AUTH_CHALLENGE_REQUIRED` without looping).

Use `cloud acquire --webhook URL` for a foreground result notification:
`cloud.acquire.ready` on success or `cloud.acquire.failed` with a reason code
when available. It uses the user `[notify]` default if omitted; use
`--webhook ''` to disable it for that call. Delivery does not change the
acquisition result or start a workload. See [webhook rules](async.md).

## Accounts and credentials

Existing static SSH targets need no cloud account. For AutoDL, log in with a
main account phone number or `subuser@master-id`. One verified session accesses
both ordinary (`standard`) and Pro (`pro`) instances:

```bash
loaf cloud login --prompt main --username 'your-subuser@master-id' --default
loaf cloud list --account main
loaf cloud list --account main --product pro
```

Choose where to store credentials (`keyring` default, or private `file` mode
under `$XDG_STATE_HOME/loaf/credentials/` with `0700`/`0600` permissions):

```bash
loaf cloud login --prompt main --credential-store keyring
loaf cloud login --prompt main --credential-store file
```

You can set a default for new logins in `~/.config/loaf/config.toml` (never in
project `loaf.toml`):

```toml
[cloud]
credential_store = "file"    # Or "keyring"
```

By default (`--remember-password=true`), Loaf stores the session token and
AutoDL's SHA-1 password digest (a password equivalent) in the credential store
so expired sessions renew automatically. Pass `--remember-password=false` to
store only the session token. Main-account SMS/CAPTCHA challenges return
`AUTH_CHALLENGE_REQUIRED`; verify with AutoDL and pass `--verify` for an SMS
code.

For automation with explicit environment variables (TOML stores only the env
var name):

```bash
loaf cloud account add autodl-pro --product pro --auth developer --token-env AUTODL_PRO_TOKEN
loaf cloud account add autodl-session --product standard --auth session --token-env AUTODL_WEB_TOKEN
```

## Connect instances, auto-detect `/root/autodl-tmp`, and native SSH

```bash
loaf cloud credentials <instance-id>            # Redacts password unless --show-password
loaf cloud bind gpu --instance <instance-id>
loaf machine use gpu
loaf machine ssh-config --write                 # Native `ssh gpu`, VS Code Remote, Cursor
loaf ssh --target gpu                           # Passwordless via memory askpass
```

- **Automatic `/root/autodl-tmp` detection:** On the first SSH-verified bind
  when `--remote-dir` was not explicitly overridden, Loaf probes whether
  `/root/autodl-tmp` is writable and automatically sets
  `remote_base = "/root/autodl-tmp/loaf/projects"`, keeping data off the small
  30 GB AutoDL system disk.
- **Passwordless SSH & native interop:** Provider-backed connections use
  OpenSSH `accept-new` on first connect, prefer keys, and automatically supply
  fetched passwords through a private in-memory askpass helper (including for
  interactive `loaf ssh`). Passwords are never written to TOML, argv, or logs.
- **Authorize a key on bind:** Once SSH is ready, `cloud bind` attempts to
  append the first usable local public key in this order: `id_ed25519.pub`,
  `id_ecdsa.pub`, `id_rsa.pub`. It adds the line to the remote user's
  `~/.ssh/authorized_keys` only if absent. Native clients with the
  corresponding private key can then log in without the instance password.
  Binding can still succeed if no public key is available or the append fails;
  `ssh_key_authorized: true` confirms the key is in place.
- **Export native SSH hosts:** `loaf machine ssh-config --write` writes
  `~/.ssh/config.d/loaf` and adds its `Include` to `~/.ssh/config` once. Native
  `ssh`/`scp`, VS Code Remote, and Cursor resolve the live instance through
  `loaf __ssh-proxy <alias>`, which caches the host, port, and user for 30s
  per instance without storing passwords. If dialing a cached endpoint fails,
  Loaf looks up the endpoint again. `machine remove <alias>` removes the matching
  `Host` block from an existing export without touching the instance.
- **Private ControlMaster:** Unix/macOS/WSL2 reuse one command-scoped private
  OpenSSH master per target across probes, runner RPCs, and rsync.
- **Resume binding without re-renting:** If SSH readiness times out after an
  instance was created, recover the same instance with:
  ```bash
  loaf cloud bind --request <request-id>
  ```

## Conditions, profiles, and spending ceilings

Configure reusable conditions in `loaf.toml` (`[resources.<name>]`) or user
`config.toml` (`[resources.<name>]` and `[cloud.defaults]`):

```toml
[resources.train]
pool = ["RTX 4090<=2.6", "RTX 4090D<=2.2"]
gpu_count = 1
min_gpu_memory_gib = 24       # Per card
min_memory_gib = 32
regions = ["northwest-region", "neimeng-region"]
wait_timeout = "30m"
poll_interval = "2s"

[resources.train.autodl]
image = "your-image-uuid"
```

Precedence is **CLI flags → project profile → user profile → defaults**,
independently per field. List fields (`--gpu-model`, `--pool`, `--region`)
replace lower-priority lists completely. Budgets use exact decimal CNY for the
**whole instance's hourly compute fee**; paid disk expansion uses a separate
`--max-storage-daily-price`.

Set a user-only safety ceiling in `~/.config/loaf/config.toml` that neither
project `loaf.toml` nor CLI flags can raise:

```toml
[cloud.safety]
max_compute_hourly_price = "3.00"
currency = "CNY"
```

## Clone in place, boot without GPU, and release instances

### Clone in place without touching the source (`--clone-from --replace`)

When a stopped AutoDL instance cannot start because its host has no free GPU,
clone its system and data disks onto an available host in the same region:

```bash
loaf cloud acquire gpu --clone-from gpu --replace \
  --max-compute-hourly-price 3.00 --ready-timeout 30m -y
```

- **Full spec inheritance:** Automatically inherits the source instance's
  `gpu_model`, `gpu_count`, `region`, image, and data-disk expansion unless you
  explicitly override GPU model/count/pool or increase `--expand-data-disk`.
- **In-place takeover (`--replace`):** Rebinds the `gpu` alias to the new
  instance only after disk copy and SSH readiness. Loaf then refreshes a
  writable managed `~/.ssh/config.d/loaf` export if one already exists.
  Older runs keep their original bindings. If readiness fails, the alias
  stays unchanged.
- **Automatic source cleanup (`--release-source`):** Permanently releases the
  old source instance **only after** the clone's data-disk copy finishes and
  SSH readiness succeeds. Use it only with separate approval for destruction;
  the result includes the release receipt in `source_release`.
- **Large data-disk support:** Clone `--ready-timeout` accepts up to **`2h`**
  (default `30m` when `--clone-from` is set, vs `5m` for new instances; pass
  e.g. `1h` for very large disks) and separates `starting`, `copying` (with
  stall detection), and `connecting` stages. If observation times out, resume
  with `loaf cloud bind gpu --request <request-id> --ready-timeout 1h`.
- After cloning, `queue list` or `queue enable` can adopt a ledger only if it
  has no unfinished work. Use `queue reset` on the clone to close unfinished
  donor requests rather than running them again. See [queue rebinding](async.md).

### Out-of-stock rescue (`--no-gpu`), power control, and release

```bash
loaf cloud start gpu --wait 2m -y
loaf cloud start gpu --no-gpu --wait 2m -y     # Low-cost no-GPU mode to rescue data
loaf cloud stop gpu --wait 2m -y               # Stop whole instance (not just a Loaf run)
loaf cloud release gpu -y                      # Permanently destroy instance
```

- When `loaf cloud start <alias>` fails with `NO_STOCK`, Loaf returns
  actionable `next_actions` for both `loaf cloud start <alias> --no-gpu` (to
  boot cheaply and pull data) and
  `loaf cloud acquire <alias> --clone-from <alias> --replace`.
- `loaf cloud release <alias> -y` permanently destroys an instance. Finish
  active work and pull needed outputs first. For `acquire`, `start`, `stop`,
  and `release`, agents must obtain explicit user authorization, then pass
  both `-y` and `--json`. Loaf writes an intent receipt before the mutation.
- When shutdown is authorized, use `run --auto-stop` for a direct run, or
  `queue enable --idle-shutdown <duration>` or `wait --auto-stop` for queued
  work. See [shutdown and queue safety rules](async.md).

## Monitoring, Pro APIs, and reconciliation

| Operation | Behavior |
| --- | --- |
| `cloud search` | Bounded read-only inventory and price snapshot. |
| `cloud watch` | Foreground read-only monitoring (`--wait` required); never rents. |
| `cloud acquire <alias>` | Explicitly authorized allocation for at most one instance. |

Session-backed Pro supports `search`, `watch`, and `acquire` across data
centers (`westDC3`, `beijingDC2`) with `--gpu-spec-id` and `--cuda-from`.
Developer-token Pro supports `list`, `info`, `credentials`, `start`, `stop`,
`release`, and `acquire --gpu-spec <uuid> --allow-unquoted` (never bypassing an
effective price ceiling).

```bash
loaf cloud requests --json
loaf cloud requests <request-id> --json
loaf cloud reconcile <request-id> --instance <known-instance-id> --json
loaf cloud reconcile <request-id> --no-instance -y --json
```

Receipts are committed in local SQLite before paid, power, or release requests.
Ambiguous failures return `CLOUD_UNCONFIRMED` (exit 3). An unresolved allocation
blocks further paid attempts on that account; an unresolved power or release
request blocks further lifecycle changes to that instance. If a saved receipt
blocks a request, inspect `error.blocking_request_id`. Verify the outcome in
the AutoDL console and reconcile the original request.

An acquisition receipt in `created` has a known instance but is not yet
bound. It blocks reuse of that alias, even on another account. Bind it with
`cloud bind --request REQUEST` if you intend to keep it. If release is
authorized, use the **instance ID** from the receipt and its account/product
(the alias may still point to an older instance). A confirmed release settles
the acquisition receipt as `released`. If it was removed outside Loaf,
`loaf cloud reconcile REQUEST --json` verifies that the saved instance is gone
and marks it `released`; an instance that still exists stays `created`.
