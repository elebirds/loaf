# Commands and minimal calls

[Home](../../README.md) · [Guide](guide.md) · [简体中文](../zh-Hans/commands.md)

Use `loaf help run --json` for flags, defaults and examples. Replace `run` with the command you need. Substitute your own names and IDs. `-i` enables terminal prompts, grants no approval and conflicts with `--json`. Check authorization before [cloud operations](cloud.md) or deletion. See [configuration](configuration.md) and [JSON results](json.md).

## Global options

| Option | Type | Purpose |
| --- | --- | --- |
| `--lang` | `string` | Interface language: auto, en, or zh-Hans. |
| `--json` | `bool` | Print JSON; exec, logs -f, and cloud search --watch stream NDJSON. |
| `--interactive` | `bool` | Allow command-local input and confirmation when needed; prompts require a terminal. Cannot combine with --json. |
| `--trace` | `bool` | Report safe SSH-stage timings and connection/retry counts for a finite command. |
| `--target` | `string` | Override the project's target alias. |
| `--help` | `bool` | Show help. |
| `--version` | `bool` | Show the build version. |

## Experiments and project files

| Example | Purpose |
| --- | --- |
| `loaf run -- python3 train.py` | Run a private copy of local sources. Loaf returns the ID by default and uses an enabled queue automatically. |
| `loaf status` | List local project history or check one run by ID or project job key. |
| `loaf logs r_0123456789abcdef01234567` | Read or follow logs by full run ID. |
| `loaf stop r_0123456789abcdef01234567` | Stop or cancel one run by ID. |
| `loaf wait r_0123456789abcdef01234567` | Wait for one run by ID. |
| `loaf path r_0123456789abcdef01234567 outputs/best.pt` | Check one file and print its absolute path on the original machine. |
| `loaf pull r_0123456789abcdef01234567` | Download files from a run’s private working copy by ID. |
| `loaf clean r_0123456789abcdef01234567 --dry-run` | Remove completed tasks' remote data. |
| `loaf push --dry-run` | Refresh editable sources or upload unfiltered data to a declared shared directory. Overwrites matching files and keeps remote-only files. |
| `loaf queue` | Show active and waiting jobs on the selected machine. |
| `loaf queue list` | List the selected machine’s queue and shared capacity. |
| `loaf queue enable --target gpu` | Enable a shared queue for this machine and SSH user. New queues run one job at a time by default. |
| `loaf queue disable --target gpu` | Disable queuing and idle shutdown when the machine is idle. |
| `loaf queue pause` | Pause new dispatch; running tasks continue. |
| `loaf queue resume` | Resume dispatch from the saved queue. |
| `loaf queue reset` | Reset an orphaned or migrated target queue. |

## Machines and foreground operations

| Example | Purpose |
| --- | --- |
| `loaf machine` | Manage saved machines and the current project selection. |
| `loaf machine list` | List saved machines. |
| `loaf machine show lab` | Show a saved machine's configuration. |
| `loaf machine add lab --ssh lab-gpu` | Save an SSH machine alias. |
| `loaf machine use lab` | Select the default machine for this project. |
| `loaf machine remove lab` | Remove a local machine alias, preserving runs and remote files. |
| `loaf machine ssh-config` | Generate OpenSSH config entries for configured machines. |
| `loaf exec -- nvidia-smi` | Run a foreground command in the pushed project or the remote home. |
| `loaf ssh` | Open an SSH shell in the pushed project or the remote home. |
| `loaf forward 6006` | Forward a local loopback port over a foreground SSH connection. |

## Cloud resources

| Example | Purpose |
| --- | --- |
| `loaf cloud` | Inspect and manage cloud resources. |

### Common cloud commands

| Example | Purpose |
| --- | --- |
| `loaf cloud login --prompt main --default` | Sign in to an AutoDL main account, subaccount or Google Colab |
| `loaf cloud list` | List this account’s instances with bounded pagination |
| `loaf cloud info instance-id` | Inspect an instance without exposing secrets |
| `loaf cloud start instance-id -i` | Start an instance by alias, ID or original run, optionally waiting for GPUs |
| `loaf cloud restart gpu --wait 3m -i` | Restart a running Standard instance after checking Loaf activity |
| `loaf cloud stop instance-id -i` | Stop now, edit a shutdown schedule, or stop a finished run's original instance |
| `loaf cloud resize gpu --data-disk 200GB --quote` | Quote or expand a Standard instance's data disk to a total capacity |
| `loaf cloud release instance-id -i` | Permanently release (destroy) a cloud instance. |
| `loaf cloud keepalive gpu --for 30m` | Run an explicit, time-bounded foreground keep-alive loop for a Colab runtime |
| `loaf cloud search` | Check GPU offers once or monitor them with --watch, without renting |
| `loaf cloud acquire -i` | Rent up to one AutoDL instance or Colab runtime and bind its alias |
| `loaf cloud bind gpu --instance instance-id` | Bind an existing instance and check AutoDL SSH or the Colab proxy |

### Advanced cloud commands

| Example | Purpose |
| --- | --- |
| `loaf cloud catalog gpu` | List canonical GPU models. |
| `loaf cloud catalog region` | List regions by name and identifier. |
| `loaf cloud catalog image` | Search actual environment images. |
| `loaf cloud profile` | List, inspect, save or remove resource profiles offline. |
| `loaf cloud profile list` | List personal and project templates. |
| `loaf cloud profile show train` | Show effective template requirements. |
| `loaf cloud profile save train` | Save effective resource preferences without renting |
| `loaf cloud profile remove train -i` | Remove a personal resource profile |
| `loaf cloud logout main` | Clear the selected saved session and login digest |
| `loaf cloud credentials instance-id` | Show SSH or Colab proxy details with passwords and tokens hidden by default |
| `loaf cloud requests` | Inspect local allocation and power-operation receipts |
| `loaf cloud reconcile request-id --instance instance-id` | Resolve an uncertain request without replaying its mutation |
| `loaf cloud account` | Manage user-owned account credential references |
| `loaf cloud account use main` | Select the default account and optional product. |
| `loaf cloud account list` | List account references without reading tokens |
| `loaf cloud account add main --token-env AUTODL_TOKEN` | Save a platform product and token environment-variable reference |
| `loaf cloud account remove main` | Remove an account alias, keeping frozen instance bindings |

## Diagnostics and help

| Example | Purpose |
| --- | --- |
| `loaf check` | Inspect connectivity and the remote environment. |
| `loaf version` | Show build and protocol versions, source revision, and platform. |
| `loaf help run` | Show help for a command. |
