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
   data center), hourly compute price cap, and how long to wait for stock (`--wait`).
   When cloning, keep the inherited GPU spec or change the model, card count, or ordered price pool. The source region and image stay fixed.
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
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --watch 10m --json

# Multi-tier priority pool sniping (prefers RTX 4090 <= 2.6, else RTX 4090D <= 2.2):
loaf cloud acquire gpu \
  --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' \
  --region northwest,neimeng \
  --image IMAGE_UUID \
  --wait forever --webhook https://hooks.example/loaf -y

# Pin an exact offer returned by `cloud search` (never substitutes another host):
loaf cloud acquire gpu --offer OFFER_ID \
  --image IMAGE_UUID --max-compute-hourly-price 2.50 -y --json
```

`cloud search` reads once, even when a profile specifies a purchase wait.
Only `--watch DURATION` starts monitoring (positive, up to 24h). It keeps
watching through matches and never places an order. Use `--poll-interval`
with `--watch` to set the polling interval. With `--json`, a single query
returns one object and a watch streams [NDJSON](json.md#consume-ndjson-streams-one-line-at-a-time).

Both forms report counts by rejection reason in
`rejected_summary`. Add `--show-rejected` to include reasons by offer ID in
`rejected`; the counts remain available and empty maps are omitted.

How acquisition works:
- **Priority pool matching:** Tiers in `--pool` are evaluated in order; within
  the highest-priority tier that has stock, offers are ranked by hourly compute
  price ascending. `--pool` cannot combine with `--gpu-model` in the same layer.
- **Bounded concurrent quotes (Standard):** A single `cloud search` quotes up to 25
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
  429/5xx responses. `--wait 0s` tries once. Set a duration up to 24h or
  use `--wait forever` to keep trying until success, cancellation or error.
  Indefinite AutoDL acquisition requires a price cap. A fixed `--offer` tries once.
- **Silent 401 session renewal:** When an AutoDL web session expires during
  overnight `--wait forever` sniping and a login digest is saved, Loaf silently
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
replace lower-priority lists completely. Resource profiles omit `currency`. Budgets use exact decimal CNY for the
**whole instance's hourly compute fee**; paid disk expansion uses a separate
`--max-storage-daily-price`.

`wait_timeout` accepts the same values as `cloud acquire --wait`. For example,
`--wait 10m` overrides `wait_timeout = "forever"` for one call. New instances
default to one attempt and clones default to 30 minutes.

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

### Wait for GPUs on the original Standard host

```bash
loaf cloud info gpu
loaf cloud start gpu --wait-gpu 2h --wait 2m -i
loaf cloud start --run RUN_ID --wait-gpu forever --max-compute-hourly-price 3.00 --wait 2m -y --json
```

A stopped pay-as-you-go instance needs enough free GPUs on its own host.
Use `--wait-gpu` to set how long to wait for stock before acceptance. Omit it
or pass `0s` for a single attempt, set a duration up to 24h, or pass `forever`
to wait in the foreground until acceptance, cancellation or an error.
`--wait-gpu` conflicts with `--no-gpu`. The separate `--wait` window observes
power after acceptance (default 0s, maximum 30m). Check SSH separately with `loaf check --target gpu`.

GPU waiting requires a price cap. Use `-i` to confirm the current quote or
provide `--max-compute-hourly-price` in CNY per whole instance. With `-y`,
set the flag or a user safety ceiling. Loaf checks the latest price before
submission and applies the lower cap. AutoDL sets the actual price on startup.
The command stays on one instance, stops before submission if its alias moved,
and never clones or launches a workload. It polls host availability when
reported. Only a definite out-of-stock refusal allows another power request.
Ctrl+C ends observation and leaves any accepted start in effect.

Use `--progress=json` for stderr updates. `--webhook URL` reports
`cloud.start.accepted`, `cloud.start.completed` or `cloud.start.failed`.
Waits inherit the user notification default. Pass `--webhook ''` to disable.
A failed observation can still have an accepted start. Check the receipt.

### Power by original run

```bash
loaf cloud start --run RUN_ID -i
loaf cloud stop --run RUN_ID --wait 2m -i
```

Use `loaf status RUN_ID --local` offline to check the original instance and see if
the alias now points to another cloud instance.

Both commands use the run's saved account, product and instance even after
alias replacement. Use one ID in the current project and omit the target,
`--account` and `--product`. Stop checks immediately for success, failure or
a runtime limit, the same boot and no other Loaf activity or unfinished queue
work for that SSH user. A busy machine or an unverifiable check (including an
older runner without this check) prevents shutdown. Check external jobs and
other users yourself. A new job could start after the check. Power-off affects
the whole instance and does not pull files. To wait for completion and pull
successful results first, use `loaf wait RUN_ID --pull --auto-stop`.

### Set, extend or cancel provider shutdown

On Standard pay-as-you-go instances, add `--shutdown-after 6h` to acquisition, cloning or power-on. The countdown starts when Loaf observes a running instance and prepares the timer. Stock waiting is excluded. Remaining copy, SSH setup and downloads can use part of that time. Use `--shutdown-at 2030-01-02T23:00:00+08:00` for a fixed deadline. These options apply to one invocation. Acquisition never launches a workload. Direct runs accept both options too. See [shutdown choices](async.md).

```bash
loaf cloud acquire gpu --image IMAGE_ID --max-compute-hourly-price 3.00 --wait forever --shutdown-after 6h -i
loaf cloud start gpu --wait-gpu 2h --shutdown-after 6h -i
loaf cloud info gpu
loaf cloud stop gpu --after 3h -i
loaf cloud stop gpu --at 2030-01-02T23:00:00+08:00 -i
loaf cloud stop gpu --extend 1h -i
loaf cloud stop gpu --cancel-schedule -i
```

These are independent examples. Bare `cloud stop gpu` powers off now. For a running instance choose one edit. `--after` counts from now, `--at` replaces the time, `--extend` adds to the current deadline and `--cancel-schedule` removes only the provider timer. Omit `--run` and `--wait` when editing. Durations use whole minutes. A new countdown requires at least 2m and rounds down to the minute. Absolute RFC3339 timestamps require a zone, zero seconds and at least a minute of lead time. Loaf converts them to Beijing time. Acquisition, start and run refuse to postpone an earlier timer implicitly.

A confirmed timer survives client exit. It shuts down the entire machine without checking for work or waiting for downloads. Canceling it leaves completion and idle shutdown policies in place. `cloud list/info` show the deadline, remaining time and estimated remaining compute cost at the current rate when available. Storage costs extra. A newly created or started instance can keep billing if setup fails. Check `cloud info` with its exact ID and reconcile any unconfirmed schedule request with `cloud reconcile REQUEST`. Resume binding with `cloud bind --request REQUEST` using the acquisition ID. Binding never arms another timer. Avoid another purchase.

### Choose total disk capacity at creation or cloning

```bash
loaf cloud acquire gpu-copy --clone-from gpu --data-disk 300GB --max-storage-daily-price 2.00 -i
```

For Standard creation or cloning, `--data-disk 300GB` sets the total and overrides profile expansion. With 100 GB included, Loaf filters, quotes and orders 200 GB of paid space. Alternatively `--expand-data-disk 200` specifies the paid portion. Choose one flag. A clone must cover both source total and paid capacity. Unknown capacity cannot satisfy a requested total. Include a daily storage cap when combining a total with `--wait forever` or `--offer`.

### Expand an existing Standard pay-as-you-go data disk

```bash
loaf cloud resize gpu --data-disk 200GB --quote --json
loaf cloud resize gpu --data-disk 200GB -i
loaf cloud resize gpu --data-disk 200GB --max-storage-daily-price 1.20 -y --json
```

Choose one execution form after reviewing the live, read-only quote.
`--data-disk` includes the free allowance and any earlier expansion. The
existing `acquire --expand-data-disk` counts only the paid portion.
The same size requires no change. Shrinking is unsupported. Noninteractive
changes require the total daily cap in CNY. Loaf rechecks the quote and
capacity before sending one change. For `accepted` or uncertain results,
use `loaf cloud reconcile REQUEST` to check the original capacity request.
A running instance needs a restart for the change to take effect. By default Loaf only resizes. Choose either a combined operation or a separate restart later.

```bash
loaf cloud resize gpu --data-disk 200GB --restart --wait 3m -i
loaf cloud restart gpu --max-compute-hourly-price 3.00 --wait 3m -i
```

Combined restart requires a confirmed increase on a running instance. A stopped instance, unchanged size or pending expansion skips restart. Standard pay-as-you-go restart uses the native API after a fresh price check and an SSH check for Loaf activity and queue work. Check other users and external programs yourself. A busy machine, failed check or price above the limit leaves the confirmed expansion in place. Avoid repeating the resize. Loaf never powers off to compete for GPUs again. `--wait` defaults to 0s and allows up to 30m. `accepted` means the provider acknowledged the request. Completion requires a return to running after a transition or a newer boot time.

Paid data disks keep accruing fees while stopped. AutoDL bills the day's
peak capacity. `cloud list` checks daily quotes for up to 25 stopped paid
disks. Missing prices are unknown. Use `cloud info` for one instance.
Both commands show host GPU availability, paid capacity and available
expansion when reported. Back up data before release or host retirement.
Warnings appear within three and seven days respectively. Estimated release
dates follow the Standard console retention rules when the needed dates and
region are known. Check the provider for the authoritative deadline.

### Out-of-stock rescue (`--no-gpu`), power control, and release

```bash
loaf cloud start gpu --wait 2m -y
loaf cloud start gpu --no-gpu --wait 2m -y     # Low-cost no-GPU mode to rescue data
loaf cloud stop gpu --wait 2m -y               # Stop whole instance (not just a Loaf run)
loaf cloud release gpu -y                      # Permanently destroy instance
```

- When `loaf cloud start <alias>` fails with `NO_STOCK`, Loaf returns
  a Standard same-host wait suggestion and recovery `next_actions` for `loaf cloud start <alias> --no-gpu` (to
  boot cheaply and pull data) and
  `loaf cloud acquire <alias> --clone-from <alias> --replace`.
- `loaf cloud release <alias> -y` permanently destroys an instance. Finish
  active work and pull needed outputs first. For `acquire`, `start`, `stop`, `resize`, `restart`,
  and `release`, agents must obtain explicit user authorization, then pass
  both `-y` and `--json`. Loaf writes an intent receipt before the mutation.
- When shutdown is authorized, use `run --auto-stop` for a direct run, or
  `queue enable --idle-shutdown <duration>` or `wait --auto-stop` for queued
  work. See [shutdown and queue safety rules](async.md).

## Monitoring, Pro APIs, and reconciliation

| Operation | Behavior |
| --- | --- |
| `cloud search` | Bounded read-only inventory and price snapshot. |
| `cloud search --watch 10m` | Read-only monitoring for ten minutes. |
| `cloud acquire <alias>` | Explicitly authorized allocation for at most one instance. |

Session-backed Pro supports `search` and `acquire` across data centers
(`westDC3`, `beijingDC2`) with `--gpu-spec-id`. Supply `--cuda-from` for acquisition.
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

## Google Colab runtimes (dual backend: `api` and `tun`)

Loaf supports Google Colab cloud compute management (including Google AI Pro/Ultra
Compute Units) through two explicit backends without silently falling back between
them:

- **`api` (`colaboratory.googleapis.com/v1beta`, preferred when configured):**
  Requires a GCP project with `colaboratory.googleapis.com` enabled and a
  `--quota-project` (or `gcloud` ADC with a quota project). Uses standard REST
  and long-running operations (`operation_id`) for deterministic `cloud reconcile`.
- **`tun` (`colab.research.google.com/tun/m/*`, zero-GCP default):**
  Works directly with a personal Google OAuth2 Desktop login (or an existing
  local `google-colab-cli` login via `--from-colab-cli`) without setting up a
  GCP project, and reads Compute Units balance, hourly burn rate, and eligible
  GPU/TPU accelerators from `/tun/m/ccu-info` (enriching from `v1/user-info`
  when available).

```bash
# Option A: Official v1beta API via gcloud ADC + quota project
loaf cloud account add ultra-api --provider colab --auth adc --quota-project YOUR_GCP_PROJECT --default

# Option B: Reuse an existing local google-colab-cli login (zero-GCP tun default)
loaf cloud login ultra --provider colab --from-colab-cli --default

# Option C: Zero-GCP OAuth2 Desktop login (uses tun by default, or add --quota-project for api)
loaf cloud login ultra --provider colab --oauth-client-file /path/to/client_secret.json --default
loaf cloud login ultra --provider colab --oauth-client-file /path/to/client_secret.json --no-browser

# Discover eligible accelerators and preview safely offline
loaf cloud catalog gpu --account ultra --json
loaf cloud acquire colab-gpu --pool 'H100,G4,A100,L4' --colab-high-mem --min-ccu-balance 50 --dry-run --json

# Safe sniping with ordered fallback (minimum 30s poll interval, default 60s, backoff up to 10m)
loaf cloud acquire colab-gpu --pool 'H100,G4,A100,L4' --colab-high-mem --min-ccu-balance 50 --wait 30m -y

# Inspect runtime, Jupyter kernel activity, and short-lived proxy token
loaf cloud list --account ultra
loaf cloud info colab-gpu
loaf cloud credentials colab-gpu --show-token

# Explicit time-bounded foreground keep-alive (no hidden background daemon)
loaf cloud keepalive colab-gpu --for 30m
loaf cloud keepalive colab-gpu --for 2h --release-on-exit -y

# Permanently release when finished (Colab has no stop/preserve-disk mode)
loaf cloud release colab-gpu -y
```

Key Colab safety rules:
- **Anti-abuse protection:** Colab enforces a `30s` minimum polling interval
  (default `60s`, exponential backoff up to `10m`, plus a `5m` cooldown after
  repeated fast `503` rejections). `CLOUD_ACCOUNT_RESTRICTED` (`outcome=5`),
  `CLOUD_QUOTA_EXCEEDED`, `CLOUD_TOO_MANY_INSTANCES` (`HTTP 412`),
  `CLOUD_PRECONDITION_FAILED`, and `CLOUD_QUOTA_PROJECT_DENIED` stop immediately
  without retrying.
- **No SSH in Phase 1:** Colab targets bind via HTTPS Runtime Proxy readiness and
  are excluded from `loaf machine ssh-config`. `cloud search`, `start`,
  `stop`, `restart`, `resize`, and `--clone-from` return `UNSUPPORTED_CAPABILITY`.
