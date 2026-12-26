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

For unattended access, `cloud account add NAME --product pro --auth developer --token-env NAME_OF_VARIABLE` references an environment variable. Session and developer APIs have different capabilities. Inspect `loaf help cloud acquire --json` before choosing product-specific flags.

## Wait for GPUs on the original Standard host

```bash
loaf cloud info gpu
loaf cloud start gpu --wait-gpu 2h --max-compute-hourly-price 3.00 --wait 2m -i
```

For a stopped Standard pay-as-you-go instance, `--wait-gpu` controls foreground stock waiting, while `--wait` observes startup after acceptance. Replace the example budget with your own. Use `--run RUN_ID` in place of the alias for a saved run's machine. If stock is absent, decide whether to keep waiting, start with `--no-gpu` to recover data or pay for a clone.

## Search without buying

```bash
loaf cloud catalog gpu --query 4090
loaf cloud catalog region
loaf cloud catalog image --query PyTorch
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --show-rejected
loaf cloud search --gpu-model 'RTX 4090' --watch 10m --json
```

A single search returns once. A watch continues through matches until its deadline (up to 24 hours). Search and watch never order. The example pool prefers the first eligible model and then the lowest whole-instance hourly quote within that tier. Unknown hardware cannot satisfy a minimum.

## Rent one instance

Use `loaf cloud acquire -i` to choose a new machine or a clone, GPU count, region, budget and wait time. For a new machine, choose the image and alias. Before you confirm the order, Loaf shows the equivalent command and can save your choices as a personal profile. You can supply some choices as flags and let Loaf ask for the rest.

For automation, choose a target alias and image, then preview the plan offline.

```bash
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --image IMAGE --wait 30m --dry-run --json
```

`--dry-run` performs no provider calls. For an approved purchase, remove it and add `-y`. Confirm the hourly compute cap in CNY for the whole instance and any separate daily disk cap.

`--wait 0s` tries once, a duration sets a limit, and `--wait forever` requires a price cap. Interrupting the wait leaves any instance already created in place. If you missed the response, [check the request](#recover-the-same-request) before trying again.

AutoDL polling defaults to 2 seconds, minimum 1 second, with backoff. Use `--offer OFFER_ID` to pin a single candidate. An optional `--webhook URL` reports acquisition success or failure from the foreground process.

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

`loaf cloud acquire gpu-copy --clone-from gpu -i` requests a copy of a stopped source. Source account, region, image and disk constraints apply. Default stock waiting for cloning is 30 minutes. `--replace` switches an existing alias only after copying and SSH readiness. Saved runs keep the original binding. `--release-source` permanently destroys the source after success and needs separate approval.

## Storage, power and deadlines

```bash
loaf cloud resize gpu --data-disk 200GB --quote --json
loaf cloud resize gpu --data-disk 200GB -i
```

`--data-disk` specifies the total, including free capacity. Creation and cloning also accept `--expand-data-disk` for paid expansion. Existing disks can grow only. Unattended changes require `--max-storage-daily-price` for the resulting paid disk. Check the quote and exact instance before committing. Stopped disks may still incur daily fees.

A running Standard pay-as-you-go instance may need a restart to apply growth. Request `--restart` separately or use `cloud restart gpu --wait 3m -i`. Check other users and external jobs first. If the restart failed after successful growth, investigate the restart alone.

| Intent | Command or option |
| --- | --- |
| Power off the whole machine | `loaf cloud stop gpu -i` |
| Check the original host after a finished run | `loaf cloud stop --run RUN_ID -i` checks Loaf activity before shutdown |
| Set a Standard pay-as-you-go deadline | `--shutdown-after 6h` or `--shutdown-at` with a zoned RFC 3339 minute on acquire, start or direct Run |
| Edit an existing schedule | `cloud stop gpu` plus exactly one of `--after 3h`, `--at TIMESTAMP`, `--extend 1h` or `--cancel-schedule` |
| Permanently destroy the instance | Back up results and confirm the exact instance before `loaf cloud release INSTANCE -i` |

A provider timer may interrupt everything, including downloads. Check `cloud info` and the timer receipt even if workload launch failed. Without a timer edit, `cloud stop` powers off now. For conditional shutdown see [queue and run policies](async.md).

## Recover the same request

Keep the request, account, product and instance IDs. A lost response may mean billing has started. For `CLOUD_UNCONFIRMED` or exit 3, inspect the receipt (use `error.blocking_request_id` when supplied), verify the provider state and reconcile that request.

```bash
loaf cloud requests REQUEST --json
loaf cloud reconcile REQUEST --instance INSTANCE --json
```

- `created` means the instance exists. Continue with `loaf cloud bind --request REQUEST --json`. The old alias may point elsewhere.
- For a pending disk, power, timer or release operation, use its own `cloud reconcile REQUEST`. Verify the outcome before any further mutation.
- Use `--no-instance -y` only with authorization after verifying that no instance was created. Never place a replacement order to resolve an ambiguous receipt.

## Google Colab

Choose one account path. The `api` backend uses a quota project and can use application default credentials. The `tun` backend supports an existing Colab CLI login or OAuth with `--oauth-client-file FILE`.

```bash
loaf cloud account add ultra-api --provider colab --auth adc --quota-project PROJECT
loaf cloud login ultra --provider colab --from-colab-cli
```

For the `ultra` account, inspect `loaf cloud catalog gpu --account ultra`. Preview `loaf cloud acquire notebook --account ultra --pool 'H100,G4,A100,L4' --colab-high-mem --min-ccu-balance 50 --wait 30m --dry-run --json`. Obtain approval before using compute units. Polling defaults to 60 seconds with a 30-second minimum. Resolve quota, account and precondition errors before trying again.

Colab binds a short-lived HTTPS proxy. SSH execution and export are unavailable. Keep proxy tokens private. Use `cloud info notebook` to inspect kernels, `cloud keepalive notebook --for 30m` for bounded foreground keepalive and `cloud release notebook` for authorized destruction. There is no powered-off disk retention mode.
