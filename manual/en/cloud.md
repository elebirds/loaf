# Find a GPU or manage an existing instance

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/cloud.md)

Ordinary SSH machines need no cloud account. Start with the instance you already have. Acquisition can incur charges and creates at most one instance per invocation. It runs in the foreground and leaves workload submission to you.

## AutoDL login

```bash
loaf cloud login --prompt main --default
loaf cloud list
loaf cloud info INSTANCE
```

Use a phone number or `subuser@master-id`. Select the account with `--account` and product with `--product standard` or `--product pro`. Session login supports both products. Keyring is the default credential store. Choose `--credential-store file` explicitly for a private local file. Keep both the session token and saved password digest private. Use `--remember-password=false` to retain only the session. If challenged, complete verification and use `--verify` as prompted.

For unattended access, `cloud account add NAME --product pro --auth developer --token-env NAME_OF_VARIABLE` references an environment variable. For Pro, select a GPU with `--gpu-spec-id` for a session or `--gpu-spec UUID` for a developer token. Supply `--cuda-from` when creating a Pro instance. An unquoted purchase needs explicit `--allow-unquoted` and cannot bypass a price cap. Check `loaf help cloud acquire --json` for the installed options.

## Wait for GPUs on the original Standard host

```bash
loaf cloud info gpu
loaf cloud start gpu --wait-gpu 2h --max-compute-hourly-price 3.00 --wait 2m -i
```

On a stopped Standard pay-as-you-go instance, these two waits cover different steps.

- `--wait-gpu` waits for stock on this host. Omit it or set `0s` to try once. For a wait of up to 24 hours or `forever`, confirm the quote with `-i` or provide a price cap. Replace the example cap with your own. A separate maintenance start with `--no-gpu` can help recover data and conflicts with GPU waiting.
- `--wait` observes power after acceptance (default `0s`, maximum `30m`). Canceling observation leaves an accepted start in effect. Verify SSH separately with `loaf check --target gpu`.

If a Standard GPU start returns `NO_STOCK`, use `--wait-gpu` on the original instance within the approved budget. Cloning creates a separate billable instance.

### Power by run ID

Use `loaf status RUN_ID --local --json` from any directory, then return to `data.project_root` for `loaf cloud start --run RUN_ID -i` or `loaf cloud stop --run RUN_ID -i`. Omit the alias, account and product. These commands follow the saved instance even if the alias moved.

Shutdown requires an eligible run result, the same boot and an idle machine. `RUN_BOOT_CHANGED` means Loaf could not verify the same boot. For this error, `RUN_NOT_ELIGIBLE`, `MACHINE_NOT_IDLE` or `SHUTDOWN_UNVERIFIED`, check the original instance and current work. Never bypass the refusal by stopping the alias.

## Search without buying

```bash
loaf cloud catalog gpu --query 4090
loaf cloud catalog region
loaf cloud catalog image --query PyTorch
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --show-rejected
loaf cloud search --gpu-model 'RTX 4090' --watch 10m --json
```

AutoDL Standard searches and rents in public regions by default. Use `--region` or a profile to select exact region IDs, including enterprise regions you can access. An empty list clears configured IDs and restores the public default.

A single search returns once. A watch continues through matches until its deadline (up to 24 hours). Search and watch never order. The example pool prefers the first eligible model and then the lowest whole-instance hourly quote within that tier. Unknown hardware cannot satisfy a minimum.

If every attempted price lookup fails, Loaf reports the provider error. A failed quote cannot hide a valid quote for another eligible machine. A confirmed stock race while waiting lets polling continue.

## Rent one instance

Use `loaf cloud acquire -i` to choose a new machine or a clone, GPU count, region, budget and wait time. For a new machine, choose the image and alias. Before you confirm the order, Loaf shows the equivalent command and can save your choices as a personal profile. You can supply some choices as flags and let Loaf ask for the rest.

For automation, choose a target alias and image, then preview the plan offline.

```bash
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --image IMAGE --wait 30m --dry-run --json
```

`--dry-run` performs no provider calls. For an approved purchase, remove it and add `-y`. Confirm the hourly compute cap in CNY for the whole instance and any separate daily disk cap.

`PRICE_LIMIT_EXCEEDED` means the quote exceeds the cap. `PRICE_UNVERIFIABLE` means Loaf cannot verify the price. Check the current quote and billing unit. Keep the approved limits in place unless the user authorizes a change.

`--wait 0s` tries once, a duration sets a limit, and `--wait forever` requires a price cap. Interrupting the wait leaves any instance already created in place. If you missed the response, [check the request](#recover-the-same-request) before trying again.

AutoDL polling defaults to 2 seconds, minimum 1 second, with backoff. For one specific offer, use `--offer OFFER_ID` with a compute price cap and omit `--wait`. Loaf tries that offer once. With `--offer` or `--wait forever`, specifying disk capacity or expansion also requires `--max-storage-daily-price`.

Acquisition reports `cloud.acquire.ready` or `cloud.acquire.failed` from the foreground process using your [notification settings](async.md#optional-http-notifications). Use `--webhook URL` to select a destination or `--webhook ''` to skip notification for this call. A different URL never receives the saved endpoint's bearer token.

### Reuse a plan

Put a named profile in `loaf.toml` or the personal `config.toml`. Supply a real image ID.

```toml
[resources.train]
pool = ["RTX 4090<=2.6", "RTX 4090D<=2.2"]
gpu_count = 1
min_gpu_memory_gib = 24
wait_timeout = "30m"

[resources.train.autodl]
image = "IMAGE"
```

Inspect `loaf cloud profile show train` and use `--profile train`. Flags override project settings, then personal settings and defaults. Lists replace earlier lists. Choose either `pool` or `gpu_model` at a given level. The personal `[cloud.safety]` limit `max_compute_hourly_price = "3.00"` with `currency = "CNY"` remains an upper bound.

### Connect or clone

A ready acquisition normally binds the alias. To bind an existing instance, use its ID.

```bash
loaf cloud bind gpu --instance INSTANCE
loaf machine use gpu
loaf check
loaf ssh
```

AutoDL prefers a writable `/root/autodl-tmp/loaf/projects` on first binding and attempts to install your default public key. See [Connect your editor](guide.md#connect-your-editor) for native SSH and IDE access. Keep `cloud credentials` output redacted.

`loaf cloud acquire gpu-copy --clone-from gpu -i` requests a copy of a stopped source. Source account, region, image and disk constraints apply. The clone inherits the GPU model and count unless overridden. Default stock waiting for cloning is 30 minutes. `--replace` switches an existing alias only after copying and SSH readiness. Saved runs keep the original binding. `--release-source` permanently destroys the source after success and needs separate approval.

`--wait` covers stock. After creation, `--ready-timeout` covers readiness (default 5 minutes for a new instance, 30 minutes for a clone, up to 2 hours for cloning). If a large copy outlasts the wait, continue with `loaf cloud bind --request REQUEST --ready-timeout 1h`. The instance can already be billing.

## Storage, power and deadlines

```bash
loaf cloud resize gpu --data-disk 200GB --quote --json
loaf cloud resize gpu --data-disk 200GB -i
```

`--data-disk` specifies the total, including free capacity. Creation and cloning also accept `--expand-data-disk` for paid expansion. For example, with 100 GB included, `--data-disk 300GB` and `--expand-data-disk 200` each request 200 GB of paid space. Choose one. Existing disks can grow only. Unattended changes require `--max-storage-daily-price` for the resulting paid disk. Check the quote and exact instance before committing. Stopped disks may still incur daily fees.

A running Standard pay-as-you-go instance may need a restart to apply growth. Request `--restart` separately or use `cloud restart gpu --wait 3m -i`. Check other users and external jobs first. `accepted` means the provider acknowledged a request. Verify the new total and restart outcome separately. If the restart failed after successful growth, investigate the restart alone.

| Intent | Command or option |
| --- | --- |
| Power off the whole machine | `loaf cloud stop gpu -i` |
| Check the original host after a finished run | `loaf cloud stop --run RUN_ID -i` checks Loaf activity before shutdown |
| Set a Standard pay-as-you-go deadline | `--shutdown-after 6h` or `--shutdown-at` with a zoned RFC 3339 minute on acquire, start or direct Run |
| Edit an existing schedule | `loaf cloud stop gpu --after 3h -i`. You can replace `--after 3h` with `--at TIMESTAMP`, `--extend 1h` or `--cancel-schedule`. |
| Permanently destroy the instance | Back up results and confirm the exact instance before `loaf cloud release INSTANCE -i` |

**Without a timer option, `cloud stop` powers off now.** When editing a timer omit `--run` and `--wait`. `--after` counts from now (at least two whole minutes), `--at` replaces the deadline, `--extend` adds to the existing deadline and `--cancel-schedule` removes only the provider timer. Acquisition, start and run refuse to postpone an earlier deadline implicitly.

A confirmed timer survives disconnection and may interrupt everything, including downloads. Even if launch fails, check `cloud info` by instance ID. Use the timer's own request ID to reconcile it. Binding again does not set a new timer. See also [conditional shutdown](async.md).

## Recover the same request

Keep the request, account, product and instance IDs. A lost response may mean billing has started. For `CLOUD_UNCONFIRMED` or exit 3, inspect the receipt (use `error.blocking_request_id` when supplied), verify the provider state and reconcile that request.

```bash
loaf cloud requests REQUEST --json
loaf cloud list --account ACCOUNT --product PRODUCT --limit 1000 --json
loaf cloud reconcile REQUEST --instance INSTANCE --json
```

- AutoDL can return a business error with HTTP 200. Check `error.provider_code` and `error.provider_message` or read the same fields under `data` in the saved receipt. If Loaf reports `CLOUD_UNCONFIRMED`, billing may still have started. Use the original account and product, check `data.complete` and compare instance IDs. A missing instance in one listing cannot prove the order failed.
- An unresolved order can block another purchase on that account. An uncertain power or release request can block changes to that instance.
- If the first local save fails, `cloud acquire` returns `not_created`, zero attempts and an empty request ID. No order was sent. Resolve the local storage error before trying again.
- If `error.stage=save_acquisition`, the provider created an instance but the local receipt may still show `intent`. Keep both IDs. After restoring local writes, run the suggested `cloud reconcile REQUEST --instance INSTANCE`. Once saved, continue with the returned bind command. Check any requested shutdown timer separately.
- A saved `created` receipt reserves the alias until binding or release. Continue with `loaf cloud bind --request REQUEST --json`. For an authorized release use the receipt's instance ID, account and product. The old alias may point elsewhere. If someone already released it outside Loaf, `loaf cloud reconcile REQUEST --json` checks whether it still exists.
- For a pending disk, power, timer or release operation, use its own `cloud reconcile REQUEST`. Verify the outcome before any further mutation.
- Use `--no-instance -y` only with authorization after verifying that no instance was created. Never place a replacement order to resolve an ambiguous receipt.

## Google Colab

Choose one account path. The `api` backend uses a quota project and can use application default credentials. The `tun` backend supports an existing Colab CLI login or OAuth with `--oauth-client-file FILE`.

```bash
loaf cloud account add ultra-api --provider colab --auth adc --quota-project PROJECT
loaf cloud login ultra --provider colab --from-colab-cli
```

For the `ultra` account, inspect `loaf cloud catalog gpu --account ultra`. Preview `loaf cloud acquire notebook --account ultra --pool 'H100,G4,A100,L4' --colab-high-mem --min-ccu-balance 50 --wait 30m --dry-run --json`. Obtain approval before using compute units. Polling defaults to 60 seconds with a 30-second minimum. Resolve quota, account and precondition errors before trying again.

Colab binds a short-lived HTTPS proxy. SSH execution and export are unavailable. Keep proxy tokens private. Use `cloud info notebook` to inspect kernels, `cloud keepalive notebook --for 30m` for bounded foreground keepalive and `cloud release notebook -i` for authorized destruction. `--release-on-exit` authorizes destruction when keepalive ends. Save results first. There is no powered-off disk retention mode.
