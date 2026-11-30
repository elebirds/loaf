# 多卡排队与 Webhook 通知

[首页](../../README.zh-Hans.md) · [使用指南](guide.md) · [命令参考](commands.md) · [English](../en/async.md)

当你想在单台机器上控制 FIFO 并发、为多张 GPU 自动分配 `CUDA_VISIBLE_DEVICES`，或在一批任务跑完后自动关机停计费时，启用可选的机器队列。
当你希望任务结束时给手机、群机器人或自动化接口发一条简洁的终态推送时，配置无状态 HTTP Webhook。

直接执行 `loaf run` 既不需要队列，也不需要 Webhook。

## 启用 GPU 感知的 FIFO 队列

在目标机器上启用一次队列：

```bash
loaf queue enable --target gpu --slots 4 --gpus 0,1,2,3 --gpus-per-slot 1
loaf queue enable --target gpu --slots 2 --gpus-per-slot 2 --idle-shutdown 15m --webhook https://hooks.example/loaf
```

- `--slots` 设置机器上允许同时执行的队列任务槽位数（1–64）。
- `--gpus` 指定队列管理的 GPU ID 列表；省略时远端 helper 会通过 `nvidia-smi` 自动探测 NVIDIA GPU。
- `--gpus-per-slot` 设置每个槽位分配的 GPU 数（默认 `1`）。当可用 GPU 满足 `slots * gpus_per_slot <= len(gpus)` 时，每次派发都会独占一个空闲 `slot_index`（`0..slots-1`），并自动向任务注入对应的 `CUDA_VISIBLE_DEVICES`（若 `[run.env]` 已显式指定 `CUDA_VISIBLE_DEVICES` 则不覆盖）。无 GPU 的机器自动退化为普通并发槽位。
- `--idle-shutdown <时长>` 可选开启空闲自动关机：队列为空且无活跃任务持续达到该时长后，Coordinator 先发送可选 Webhook，再执行远端关机（适合睡前云卡挂机）。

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

入队时会冻结已同步的项目工作副本、命令、`setup`、环境变量、`shared_dirs` 和输出路径选择。后续本地改代码或同步不影响已入队任务。

队列任务是一等公民：
- `loaf status`、`loaf status <run-id> --wait 5m`、`loaf inspect <run-id>`（或 `--job-key <key>`）均可直接看到排队中和已派发的任务。
- `loaf wait --tag sweep --pull --json` 贯穿排队到执行结束，成功自动拉回产物，失败自动内联 60 行 `log_tail`。
- `loaf run --queue --wait 30m --pull` 与直连 `run --wait` 行为完全一致。
- `loaf logs`、`loaf pull`、`loaf stop` 与 `loaf clean` 统一接受同一个 Run ID。

## 查看、暂停、恢复与重置队列

```bash
loaf queue list --target gpu --json
loaf queue pause --target gpu
loaf queue resume --target gpu
loaf queue reset --target gpu
```

- `queue list` 返回容量配置（`slots`、`gpus`、`gpus_per_slot`、`reserved`、`queued`、`paused`、`idle_shutdown_millis`、`coordinator_running`）以及活跃／最近请求的 `slot_index` 和 `gpu_ids`。
- `queue pause` 暂停新派发，不影响已在运行的任务；`queue resume` 唤醒 Coordinator 继续按 FIFO 派发。
- Coordinator 采用事件驱动（通过私有 `queue.sock` 在入队、恢复、停止或任务结束时即时唤醒）。队列空闲且未配置 `--idle-shutdown` 时，空置 5 分钟后自动优雅退出，下次入队自动拉起。
- `queue reset` 用于容器克隆或主机迁移后重新绑定主机指纹并清理陈旧占位；`queue enable` 在确认无旧进程存活时也会自动重绑克隆容器。

## 取消排队任务与清理数据

沿用与直连任务完全相同的两个生命周期命令：

```bash
loaf stop <run-id>
loaf clean <run-id> --dry-run
loaf clean <run-id> -y
```

- `loaf stop <run-id>`：若任务尚未派发，则原子取消排队（`status: "stopped"`、`reason: "QUEUE_CANCELED"`）；若已派发运行，则无缝转为向 Supervisor 发出停止请求终止进程组。
- `loaf clean <run-id> -y`：对已取消或未启动的准备任务写入持久 `no_start_at` 围栏并删除准备副本，对已终态任务删除 `runs/<run-id>/`。运行中任务会被拒绝；传 `--force` 可清理机器已销毁／失联的僵死记录。

## 单任务与等待自动关机（`--auto-stop`）

无论是单次任务还是一批等待中的实验，都可以用 `--auto-stop` 在结束后自动停机停计费：

```bash
# 前台等待：先拉回产物，再直接调用云 API（power_off）关机
loaf run --target gpu --wait 2h --pull --auto-stop -- python3 train.py
loaf wait --tag sweep1 --pull --auto-stop

# 后台离手过夜：无需本机在线，由远端 Supervisor 兜底执行 shutdown
loaf run --target gpu --auto-stop --webhook https://hooks.example/loaf -- python3 train.py
```

- **云目标前台等待（`run --wait --auto-stop` / `wait --auto-stop`）**：任务全部进入终态（`succeeded` 或 `failed`）并完成 `--pull` 后，本机 Loaf 直接使用本地凭证调用云厂商关机 API（如 AutoDL `power_off`）停机，记录云操作回执并在 JSON 返回 `auto_stop.method = "cloud_api"`；不再同时在远端挂载容器 `shutdown`，也不会把云账号密钥传到远端服务器。
- **后台离手或空闲队列（不带 `--wait` 的 `run --auto-stop` / `queue enable --idle-shutdown`）**：远端 Supervisor 或 Coordinator 在短暂拉取宽限期且活跃 `pull` 释放锁后，先发送可选 Webhook，再执行宿主机关机命令（自动兼容 AutoDL 无 shebang 的 `/usr/bin/shutdown` 脚本），确保合盖过夜依然能自动停计费。
- 取消等待、等待超时、`--pull` 失败或手动 `loaf stop` 均不会触发 `--auto-stop`。

## 无状态 HTTP Webhook

Loaf 提供极简无状态 JSON Webhook，无需本地常驻 Bridge 守护进程或投递数据库。

可在 `~/.config/loaf/config.toml` 中配置 `[notify]`（项目 `loaf.toml` 仅允许配置 `webhook` 与 `allow_insecure_http`，禁止 `bearer_env`），或在 `run`、`wait`、`queue enable` 上传入 `--webhook`：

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
- 每个终态事件发送一次有界 HTTP `POST`（10 秒超时，禁止重定向）；发送失败仅作诊断，不阻断任务完成或 `wait`。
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

正式 `1.x` 构建将本地状态保存在 `stable-v1/state.db`（开发版与 RC 使用 `state-v4/state.db`），采用本地 schema 5（5 张表）。

| 数据 | 保存位置 | 远端磁盘销毁后 |
| --- | --- | --- |
| 任务定位、本地终态缓存、`job_keys`、云操作收据 | 本地 SQLite（`stable-v1/state.db`／`state-v4/state.db`，schema 5） | 保留在本地；`loaf status` 直接读取终态缓存，无需连旧机。 |
| 远端权威任务控制状态 | 项目 `<remote-dir>/.loaf-control-v3/state.sqlite3`（schema 5，3 张表） | 随远端磁盘移除。 |
| 单机共享队列账本 | SSH 用户的 `~/.local/share/loaf/queue-v2/state.sqlite3`（schema 3，2 张表） | 随远端磁盘移除；克隆磁盘可通过 `queue enable` 或 `queue reset` 自动重绑。 |
| 工作副本、日志、产物、共享目录 | 项目 `runs/<run-id>/` 与 `shared/` | 仅保留已拉回本地（或已克隆到新实例）的文件。 |

在释放或销毁远端实例前，请先确认任务结束并拉回所需产物（`loaf pull <run-id>`）。
