# 单机排队与 Webhook 通知

[首页](../../README.zh-Hans.md) · [使用指南](guide.md) · [命令参考](commands.md) · [English](../en/async.md)

当你想在单台机器上控制 FIFO 并发、为多张 GPU 自动分配 `CUDA_VISIBLE_DEVICES`，或在一批任务跑完后自动关机时，启用可选的机器队列。
当你希望任务结束时给手机、群机器人或自动化接口发一条简洁的终态推送时，配置无状态 HTTP Webhook。

直接执行 `loaf run` 既不需要队列，也不需要 Webhook。

## 多个项目共用一张显卡

使用同一个本地别名 `gpu` 和远端 SSH 用户。AutoDL 原机缺卡时用 [`cloud start` 等原机](cloud.md#等原机-gpu-开机)，需要新租时用 `cloud acquire`。两者都要遵守授权和预算。机器就绪后启用队列，并将所有使用 `gpu` 别名的本地项目设为默认排队。

```bash
loaf queue enable --target gpu --slots 1
loaf machine set gpu --run-mode queue
```

每个项目在自己的目录中提交一次。保留自动分配的独立远端目录，产物写入 `outputs/` 或配置 `outputs.paths`。显式传 `--wait 0s` 可以覆盖项目原有的等待偏好。

```bash
loaf run --target gpu --wait 0s --json -- python3 train.py
```

每次确认提交成功后，宿主记下**原会话和 `data.run_id`**。宿主和各项目使用同一本地状态库时，可以从同一个目录为每个任务分别启动一个后台等待进程。用完整 ID 替换 `RUN_ID`。Agent 此时可以暂停，产物会分别写入 `./results/<任务 ID>`。

```bash
loaf wait RUN_ID --pull --into ./results --json
```

每次 `wait` 默认最多等待 30 分钟。单任务直接读 `data.run_id` 和 `data.status`，多个任务读 `data.runs[]`。等待命令成功时，任务仍可能失败。命令返回非零退出码时也要查看已返回的任务信息。

| 观察结果 | 宿主操作 |
| --- | --- |
| `succeeded` | 检查 `pull.destination` 和 `pull.missing_paths`，带着结果恢复对应会话。若下载失败，只重试 `loaf pull RUN_ID --into ./results --json`。 |
| `failed`、`lost` 或 `stopped` | 把 `reason` 和可用的 `log_tail` 交给原会话。任务在启动前失败时，可能没有退出码和 Webhook。 |
| `data.timed_out` 为真或查询失败 | 保留原 ID，用 `loaf status RUN_ID --json` 补查或再次等待。不要重复提交。 |

A 跑完后，B 可以接着使用显卡，A 的 Agent 同时分析结果。会话由宿主恢复，宿主需保持运行和联网才能及时收到新结果。无需配置 Webhook。单独获得关机授权后，可在启用队列时加 `--idle-shutdown 15m`。空闲计时无法保证离线客户端已经取回产物。共享机器应避免各项目单独关机。

## 启用 GPU 感知的 FIFO 队列

在目标机器上启用一次队列。若本地别名仍默认直跑，Loaf 会提示 `loaf machine set ALIAS --run-mode queue`。执行这条命令才会改变本地所有使用该别名的项目的默认提交方式。仅本次排队可用 `run --queue`。

```bash
loaf queue enable --target gpu --slots 4 --gpus 0,1,2,3 --gpus-per-slot 1
loaf queue enable --target gpu --slots 2 --gpus-per-slot 2 --idle-shutdown 15m --webhook https://hooks.example/loaf
```

- `--slots` 设置机器上允许同时执行的队列任务槽位数（1–64）。
- `--gpus` 指定队列管理的 GPU ID 列表；省略时远端 helper 会通过 `nvidia-smi` 自动探测 NVIDIA GPU。
- `--gpus-per-slot` 默认取 `max(1, len(gpus)/slots)`（整数除法）。有 GPU 时，每槽卡数不能超过卡池大小。若 `slots * gpus_per_slot <= len(gpus)`，各槽位互不共享 GPU；超出时按 GPU 列表循环分配，让各卡均衡分担槽位。派发时选择空闲的 `slot_index`（`0..slots-1`）并设置该槽的 `CUDA_VISIBLE_DEVICES`，但不覆盖 `[run.env]` 或 `run -e` 的显式设置。无 GPU 时仅限制并发数。
- `--idle-shutdown <时长>` 启用空闲自动关机。即使队列看似为空，尚未完成的入队准备、同步、上传或直连 Supervisor 持有的 Loaf 活动锁也会阻止关机。达到空闲时长且可以关机时，Coordinator 发送已配置的 Webhook，再次检查队列后执行关机。`queue enable --idle-shutdown 0s` 关闭计时；`queue enable --webhook ""` 只清除 Webhook。

同一 SSH 用户／主机下的多个项目与别名共享这份容量账本。直接提交（`loaf run --direct`）和外部 SSH 进程不经过协作队列限流。

## 通过 `loaf run` 统一提交队列任务

队列提交直接使用同一个 `loaf run` 命令——单次传 `--queue`，或通过 `loaf machine set` 设为目标默认模式：

```bash
# 单次入队提交
loaf run --target gpu --queue --tag sweep --job-key lr-1e-4 -- python3 train.py --lr 1e-4

# 或将该机器别名设为默认入队模式（需要直连时用 --direct 单次覆盖）
loaf machine set gpu --run-mode queue
loaf run --target gpu --tag sweep --job-key lr-3e-4 -- python3 train.py --lr 3e-4
loaf run --target gpu --direct -- python3 quick_probe.py
```

入队时会冻结已同步的工作副本、命令、`setup`、环境变量、输出路径与共享目录名称。后续同步不改变任务副本，但每个 `shared_dirs` 挂载仍指向同一个实时目录 `<project>/shared/<dir>`，并发运行时应只读。共享项只能是顶层目录名，不能与 `outputs.paths` 重叠。

用 `--max-runtime`（或 `[run] max_runtime`）限制远端实际执行时长，默认 `0s` 表示不限制，上限 `168h`。排队与本地等待不计入执行时长。超限后由 Supervisor 停止进程组，返回 `status: "stopped"`、`reason: "MAX_RUNTIME_EXCEEDED"`。

队列会在文件同步前登记准备记录。若 `run` 首次返回 `NOT_SUBMITTED`，该请求未进入 FIFO。如需放弃这条记录，获得授权后在原项目执行 `loaf stop ID`。取消准备记录不会释放任务键。入队结果未确认时，先用 `loaf status ID --json` 查询原任务。

队列任务是一等公民：
- 用 `loaf status ID` 或 `loaf status --job-key KEY` 查询排队中和已派发的任务。加 `--local` 只读本地记录。
- `loaf wait --tag sweep --pull --json` 等待排队和运行结束，自动拉回成功产物，并附带可用的失败日志 `log_tail`。若队列已确认派发失败但尚无任务记录，`wait` 返回 `failed` 和队列原因（如 `START_FAILED`），没有退出码。查询失败或派发未确认时仍保持待定。
- `loaf run --queue --wait 30m --pull` 与直连 `run --wait` 行为完全一致。
- `loaf logs`、`loaf pull`、`loaf stop` 与 `loaf clean` 接受同一个 Run ID。派发前，有限的 `logs --json` 查询返回 `status: "queued"`，而不是启动未确认。

## 查看、暂停、恢复与重置队列

```bash
loaf queue list --target gpu --json
loaf queue pause --target gpu
loaf queue resume --target gpu
loaf queue reset --target gpu
```

- `queue list` 返回容量配置（`slots`、`gpus`、`gpus_per_slot`、`reserved`、`queued`、`paused`、`idle_shutdown_millis`、`coordinator_running`）与活跃／最近请求，已分配时包含 `slot_index` 和 `gpu_ids`。排队请求还包含实时计算的 FIFO `position`（从 1 开始）和 `ahead`（前面还有几条排队请求，首条为 0）。Runner 的单任务 `show` 查询也返回这些字段，可在实时 `status` 和 `logs` 的 `data.queue` 读取。
- `queue pause` 暂停新派发，不影响已在运行的任务；`queue resume` 唤醒 Coordinator 继续按 FIFO 派发。
- Coordinator 通过 `SIGUSR1` 唤醒，发信号前根据 `coordinator.pid` 与 `coordinator.lock` 验证进程。未启用空闲关机时，空闲 5 分钟后退出。重启后，若 `queued > 0` 且未暂停，`queue list`（及内部机器队列 `status` 探测）会尝试启动缺失的 Coordinator；单任务状态或日志查询不会唤醒它。
- 在**克隆机**上，机器级查询和 `queue enable` 仅在没有占位、排队或准备中的请求时自动重绑；否则返回 `QUEUE_IDENTITY_MISMATCH`。在克隆机执行 `queue reset` 可显式接管账本：以 `reason_code: "HOST_REBOUND"` 关闭源机遗留的占位，取消源机的排队与准备请求，保留历史且不重放这些请求。
- 在**原主机**上，`queue reset` 保留排队与准备中的工作。存在正在派发的请求、存活的 Supervisor 或任务进程组、以及未确认的启动时，返回 `QUEUE_CAPACITY_BUSY`，不会释放占位。

## 取消排队任务与清理数据

沿用与直连任务完全相同的两个生命周期命令：

```bash
loaf stop <run-id>
loaf clean <run-id> --dry-run
loaf clean <run-id> -y
```

- `loaf stop <run-id>`：若任务尚未派发，则原子取消排队（`status: "stopped"`、`reason: "QUEUE_CANCELED"`）；若已派发运行，则无缝转为向 Supervisor 发出停止请求终止进程组。
- `loaf clean <run-id> -y`：对已取消或未启动的准备任务写入持久 `no_start_at` 围栏并删除准备副本，对已终态任务删除 `runs/<run-id>/`。运行中任务会被拒绝；传 `--force` 可清理机器已销毁／失联的僵死记录。

## 如何选择关机方式

| 目的 | 命令或参数 | 触发条件 |
| --- | --- | --- |
| 只限制任务时长 | `run --max-runtime 5h45m` | 从任务启动计时，到时终止任务，机器可继续运行 |
| 任务结束就关机 | `run --direct --auto-stop` | 任务成功、失败或达到运行时限后，执行下文的关机检查 |
| 忘记加自动关机 | `cloud stop --run RUN_ID -i` | 现在核验已结束任务的原机和其他 Loaf 活动 |
| 等待并拉取结果 | `wait RUN_ID --pull --auto-stop` | 等待达到可关机终态、完成所需下载并检查整机的 Loaf 活动 |
| 多个任务排队 | `queue enable --target gpu --slots 2 --idle-shutdown 15m` | 队列和机器连续空闲后关机 |
| 限制整机开机时间 | `run --direct --shutdown-after 6h` | 平台到点强制关机，可能中断其他任务或下载 |

独占机器可以给任务收尾留出约 15 分钟。若任务提前结束，`--auto-stop` 可提前关机。`--wait` 只控制本地等待时间。

```bash
loaf run --target gpu --direct --max-runtime 5h45m --auto-stop --shutdown-after 6h -- python3 train.py
```

仅限 AutoDL 普通按量实例的直连任务。同步后、提交前，Loaf 会写入并核实平台定时。无法确认时不启动任务。定时确认后，即使提交失败、拉取失败或本地退出，它也可能生效。若已有更早的截止时间，省略任务的定时参数即可沿用，或[显式调整](cloud.md)。队列任务拒绝这两个定时参数。

## 单任务与等待自动关机（`--auto-stop`）

获得关机授权后，可对直连任务或云端批量等待使用 `--auto-stop`。队列模式的 `run` 拒绝 `--auto-stop`，即使队列模式来自机器默认设置。队列用 `queue enable --idle-shutdown` 在空闲后自动停机，或用 `wait --auto-stop` 等待一批云端任务结束后停机。

```bash
# 前台等待：先拉回产物，再直接调用云 API（power_off）关机
loaf run --target gpu --wait 2h --pull --auto-stop -- python3 train.py
loaf wait --tag sweep1 --pull --auto-stop

# 后台离手过夜：无需本机在线，由远端 Supervisor 兜底执行 shutdown
loaf run --target gpu --auto-stop --webhook https://hooks.example/loaf -- python3 train.py
```

- **可触发关机的结果：** 任务成功、失败，或因 `MAX_RUNTIME_EXCEEDED` 被停止。手动停止、取消排队和 `lost` 均不触发关机。
- **前台云关机。** `run --wait --auto-stop` 和 `wait --auto-stop` 都要求任务达到可关机终态且所需产物拉取成功。队列有占位或待运行请求（`QUEUE_NOT_IDLE`）、队列无法核实（`QUEUE_STATUS_UNAVAILABLE`）时跳过关机。即使没有启用队列，Loaf 也会在发出关机请求前复查原实例是否仍有入队准备、直连任务或传输。机器忙或无法确认空闲时跳过请求（`MACHINE_NOT_IDLE` 或 `SHUTDOWN_UNVERIFIED`）。这次检查无法保护独立 SSH 进程和检查后新开始的工作。共享机器建议统一使用经授权的队列空闲关机。
- **云目标直连任务。** Supervisor 保存终态、发送可选 Webhook 后保留 60 秒兜底，然后等待正在进行的拉取完成并检查机器活动。前台拉取失败或跳过云关机时，客户端会尝试取消远端兜底。断线时可能无法确认取消结果。
- **批量等待。** `wait` 分别检查每台原实例。因 `--fail-fast` 提前返回、取消或超时均不发起关机。
- **离手直连任务与空闲队列：** 不带 `--wait` 的直连任务在结束、发送可选 Webhook 并留出短暂拉取宽限期后执行远端 `shutdown`。空闲队列由 Coordinator 按配置的计时和队列 Webhook 关机。两者都不会把云凭据发送到远端。

## 无状态 HTTP Webhook

Loaf 提供极简无状态 JSON Webhook，无需本地常驻 Bridge 守护进程或投递数据库。

为 `run` 与 `queue enable` 设置默认通知时，可在 `~/.config/loaf/config.toml` 中配置 `[notify]`，项目 `loaf.toml` 则可设置 `webhook` 和 `allow_insecure_http`。单次使用其他端点可传 `--webhook`：

```toml
# ~/.config/loaf/config.toml
[notify]
webhook = "https://hooks.example/loaf"
bearer_env = "LOAF_HOOK_TOKEN"  # 仅允许用户 config.toml，loaf.toml 中会被拒绝
# allow_insecure_http = false   # 仅非回环 http:// 地址需要显式开启
```

```bash
export LOAF_HOOK_TOKEN="secret-token"
loaf run --target gpu --wait 30m --webhook https://hooks.example/loaf -- python3 train.py
```

安全与发送规则：
- 直连和队列任务的配置通知均由远端 Supervisor 发送。它先保存终态，再发送含 `job_key`、`name`、`target`（已设置时）的通知。Supervisor 保存终态前清除记录中的 `WebhookBearer`；队列请求完成或取消时，账本也会清除对应 Token。
- `wait` 不发送通知。宿主可根据等待结果恢复会话。
- HTTP `POST` 超时为 10 秒，不跟随重定向；投递失败不改变任务状态或 `wait` 结果。
- `bearer_env` 仅允许写在用户 `~/.config/loaf/config.toml` 中（禁止出现在仓库共享的 `loaf.toml`），且只保存环境变量名；Token 值不会写入 TOML 或公开输出，覆盖 Webhook URL 时也不会把原端点的 `bearer_env` 发往其他域名。
- 使用 Bearer 认证时强制要求 `https://`；纯 `http://` 默认仅允许回环地址（`localhost`、`127.0.0.1`、`::1`），非回环 `http://` 需显式配置 `allow_insecure_http = true`。URL 禁止内嵌 `user:pass@` 凭据。

发送的 JSON 载荷字段示例：

```json
{
  "event": "run.completed",
  "run_id": "r_0123456789abcdef01234567",
  "job_key": "sweep/lr-1e-4",
  "name": "lr-1e-4",
  "target": "gpu",
  "status": "succeeded",
  "exit_code": 0,
  "auto_stopped": false,
  "occurred_at": "2026-10-01T12:00:00Z"
}
```

失败或 `lost` 任务会附带 `reason` 和最多 60 行 `log_tail`；队列空闲关机通知中 `auto_stopped` 为 `true`。

## 远端磁盘销毁前的数据归属

正式 `1.x` 构建将本地状态保存在 `stable-v1/state.db`（开发版与 RC 使用 `state-v4/state.db`），采用本地 schema 6（5 张表）。

| 数据 | 保存位置 | 远端磁盘销毁后 |
| --- | --- | --- |
| 任务定位、本地终态缓存、`job_keys`、云操作收据 | 本地 SQLite（`stable-v1/state.db`／`state-v4/state.db`，schema 6） | 保留在本地；`loaf status` 直接读取终态缓存，无需连旧机。 |
| 远端权威任务控制状态 | 项目 `<remote-dir>/.loaf-control-v3/state.sqlite3`（schema 5，3 张表） | 随远端磁盘移除。 |
| 单机共享队列账本 | 正式 `1.x` 使用 SSH 用户的 `~/.local/share/loaf/queue-stable-v1/state.sqlite3`，开发版与 RC 使用 `~/.local/share/loaf/queue-v2/state.sqlite3`（schema 3，2 张表） | 随远端磁盘移除；克隆后按[上述条件](#查看暂停恢复与重置队列)重绑。 |
| 工作副本、日志、产物、共享目录 | 项目 `runs/<run-id>/` 与 `shared/` | 仅保留已拉回本地（或已克隆到新实例）的文件。 |

在释放或销毁远端实例前，请先确认任务结束并拉回所需产物（`loaf pull <run-id>`）。
