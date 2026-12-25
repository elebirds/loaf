# Commands and minimal calls

[Home](../../README.md) · [Guide](guide.md) · [简体中文](../zh-Hans/commands.md)

Generated from the CLI grammar. NAME, IDs, hosts and environment references in examples are placeholders. Cloud calls require a configured, applicable account and resource conditions; mutation still requires explicit authority and confirmation. See [cloud prerequisites](cloud.md). Add `--json` for noninteractive structured results, except native `ssh` and `forward`. Use an explicit run ID for agent follow-ups.

## Global options

| Option | Type | Purpose |
| --- | --- | --- |
| `--lang` | `string` | Interface language: auto, en, or zh-Hans. |
| `--json` | `bool` | Print JSON; exec, logs -f, and cloud watch stream NDJSON. |
| `--interactive` | `bool` | Allow command-local input and confirmation when needed; prompts require a terminal. Cannot combine with --json. |
| `--trace` | `bool` | Report safe SSH-stage timings and connection/retry counts for a finite command. |
| `--target` | `string` | Override the project's target alias. |
| `--help` | `bool` | Show help. |
| `--version` | `bool` | Show the build version. |

## Experiments and project files

| Command | Minimal call | Purpose |
| --- | --- | --- |
| `loaf run` | `loaf run -- python3 train.py` | Sync and start a durable background task. |
| `loaf status` | `loaf status` | Check a full run ID from any directory. Job keys and lists use the current project. |
| `loaf logs` | `loaf logs` | Read or follow logs by full run ID from anywhere. Defaults to the latest run in this project. |
| `loaf stop` | `loaf stop` | Stop the latest run, specific run IDs, or runs matching all given tags. |
| `loaf outputs` | `loaf outputs` | List a task's output files. |
| `loaf wait` | `loaf wait r_0123456789abcdef01234567` | Wait by full run ID from anywhere or by tag in this project. |
| `loaf pull` | `loaf pull` | Download run outputs. For other projects, specify full IDs and --into DIR. |
| `loaf clean` | `loaf clean r_example --dry-run` | Remove completed tasks' remote data. |
| `loaf sync` | `loaf sync --dry-run` | Synchronize working sources to the managed remote cache. |
| `loaf upload` | `loaf upload ./weights checkpoints` | Upload a local file or directory contents to a declared shared directory. |
| `loaf queue` | `loaf queue` | Queue work on one machine with optional FIFO dispatch. |
| `loaf queue list` | `loaf queue list` | List the selected machine’s queue and shared capacity. |
| `loaf queue enable` | `loaf queue enable --slots 1` | Explicitly enable FIFO dispatch with fixed concurrency. |
| `loaf queue pause` | `loaf queue pause` | Pause new dispatch; running tasks continue. |
| `loaf queue resume` | `loaf queue resume` | Resume dispatch from the saved queue. |
| `loaf queue reset` | `loaf queue reset` | Reset an orphaned or migrated target queue. |

## Machines and foreground operations

| Command | Minimal call | Purpose |
| --- | --- | --- |
| `loaf machine` | `loaf machine` | Manage saved machines and the current project selection. |
| `loaf machine list` | `loaf machine list` | List saved machines. |
| `loaf machine show` | `loaf machine show lab` | Show a saved machine's configuration. |
| `loaf machine add` | `loaf machine add lab --ssh lab-gpu` | Save an SSH machine alias. |
| `loaf machine use` | `loaf machine use lab` | Select the default machine for this project. |
| `loaf machine set` | `loaf machine set lab --run-mode queue` | Set how run submits new tasks to this alias. |
| `loaf machine remove` | `loaf machine remove lab` | Remove a local machine alias, preserving runs and remote files. |
| `loaf machine ssh-config` | `loaf machine ssh-config` | Generate OpenSSH config entries for configured machines. |
| `loaf exec` | `loaf exec -- nvidia-smi` | Run a foreground command on the selected machine. |
| `loaf ssh` | `loaf ssh` | Open the selected machine's native interactive SSH shell. |
| `loaf forward` | `loaf forward 6006` | Forward a local loopback port over a foreground SSH connection. |

## Cloud resources

| Command | Minimal call | Purpose |
| --- | --- | --- |
| `loaf cloud` | `loaf cloud` | Inspect and manage cloud resources. |

### Common cloud commands

| Command | Minimal call | Purpose |
| --- | --- | --- |
| `loaf cloud login` | `loaf cloud login main` | Log in with an AutoDL main or subaccount password |
| `loaf cloud list` | `loaf cloud list` | List this account’s instances with bounded pagination |
| `loaf cloud info` | `loaf cloud info instance-id` | Inspect an instance without exposing secrets |
| `loaf cloud start` | `loaf cloud start instance-id` | Start an instance by alias, ID or original run, optionally waiting for GPUs |
| `loaf cloud restart` | `loaf cloud restart gpu --wait 3m -i` | Restart a running Standard instance after checking Loaf activity |
| `loaf cloud stop` | `loaf cloud stop instance-id` | Stop now, edit a shutdown schedule, or stop a finished run's original instance |
| `loaf cloud resize` | `loaf cloud resize gpu --data-disk 200GB --quote` | Quote or expand a Standard instance's data disk to a total capacity |
| `loaf cloud release` | `loaf cloud release instance-id` | Permanently release (destroy) a cloud instance. |
| `loaf cloud keepalive` | `loaf cloud keepalive gpu --for 30m` | Run an explicit, time-bounded foreground keep-alive loop for a Colab runtime |
| `loaf cloud search` | `loaf cloud search` | Read inventory once and filter/rank matching offers |
| `loaf cloud acquire` | `loaf cloud acquire` | Acquire at most one instance and bind its SSH target |
| `loaf cloud bind` | `loaf cloud bind gpu --instance instance-id` | Bind an existing instance and verify SSH authentication |

### Advanced cloud commands

| Command | Minimal call | Purpose |
| --- | --- | --- |
| `loaf cloud catalog` | `loaf cloud catalog gpu` | Discover GPU, region and image choices. |
| `loaf cloud catalog gpu` | `loaf cloud catalog gpu` | List canonical GPU models. |
| `loaf cloud catalog region` | `loaf cloud catalog region` | List regions by name and identifier. |
| `loaf cloud catalog image` | `loaf cloud catalog image` | Search actual environment images. |
| `loaf cloud profile` | `loaf cloud profile` | List, inspect, save or remove resource profiles offline. |
| `loaf cloud profile list` | `loaf cloud profile list` | List personal and project templates. |
| `loaf cloud profile show` | `loaf cloud profile show train` | Show effective template requirements. |
| `loaf cloud profile save` | `loaf cloud profile save train` | Save effective resource preferences without renting |
| `loaf cloud profile remove` | `loaf cloud profile remove train --yes` | Remove a personal resource profile |
| `loaf cloud logout` | `loaf cloud logout main` | Clear the selected saved session and login digest |
| `loaf cloud credentials` | `loaf cloud credentials instance-id` | Fetch current SSH connection details; redact passwords by default |
| `loaf cloud watch` | `loaf cloud watch --wait 10m` | Monitor inventory in the foreground without renting |
| `loaf cloud requests` | `loaf cloud requests` | Inspect local allocation and power-operation receipts |
| `loaf cloud reconcile` | `loaf cloud reconcile request-id --instance instance-id` | Resolve an uncertain request without replaying its mutation |
| `loaf cloud account` | `loaf cloud account` | Manage user-owned account credential references |
| `loaf cloud account use` | `loaf cloud account use main` | Select the default account and optional product. |
| `loaf cloud account list` | `loaf cloud account list` | List account references without reading tokens |
| `loaf cloud account add` | `loaf cloud account add main --token-env AUTODL_TOKEN` | Save a platform product and token environment-variable reference |
| `loaf cloud account remove` | `loaf cloud account remove main` | Remove an account alias, keeping frozen instance bindings |

## Diagnostics and help

| Command | Minimal call | Purpose |
| --- | --- | --- |
| `loaf check` | `loaf check` | Inspect connectivity and the remote environment. |
| `loaf version` | `loaf version` | Show build and protocol versions, source revision, and platform. |
| `loaf help` | `loaf help run` | Show help for a command. |

## Parameters and constraints

Use `loaf help COMMAND` for parameter descriptions, built-in defaults, ranges and examples; `loaf help COMMAND --json` adds machine-readable argument and flag metadata. The same declarations produce this list and the help interface. [Argument construction](guide.md#construct-arguments-without-guessing) covers literal argv, repeated flags, CSV, false/zero/empty values and Shell boundaries. [Configuration](configuration.md) explains effective precedence. [JSON](json.md) explains result types and errors.

Commands execute directly. `-i / --interactive` only enables input or confirmation for the current command. Bare `loaf` and `loaf cloud` show offline help, including with `-i`; `machine`, `status` and `queue` keep finite query semantics. Interactive input requires a terminal, conflicts with `--json`, and never grants approval.

`logs`, `outputs` and `pull` select the latest submitted or uncertain task when its ID is omitted. `stop` defaults to the same selection unless given run IDs or tags. `wait` needs explicit IDs or tags; `clean` always needs explicit IDs. Additional common calls:

```bash
loaf run
loaf run -e MODE=pilot -- python3 train.py
loaf status ID
loaf logs ID -f
loaf stop ID1 ID2
loaf wait ID1 ID2 --fail-fast
loaf pull ID1 ID2
loaf upload ./weights checkpoints --dry-run
loaf check --targets a,b
loaf cloud search --show-rejected --json
loaf cloud acquire gpu-copy --clone-from old-gpu -i
loaf cloud bind gpu --request REQUEST
loaf cloud requests REQUEST
```
