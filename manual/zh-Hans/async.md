# 多个项目共享机器与接收通知

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/async.md)

## 多个项目共用一张显卡

针对这台机器和远端 SSH 用户启用一次队列。新队列默认一个槽位，一次只运行一个任务。如果 `loaf version --json` 显示 v0.2.1，请按[该版队列指南](https://github.com/elebirds/loaf/blob/v0.2.1/manual/zh-Hans/async.md)使用 `run --queue`。

```bash
loaf queue enable --target gpu
```

每个项目在自己的目录里提交。指向同一远端用户的不同机器别名共用容量。队列启用后，普通 `run` 会自动入队。下面显式指定默认优先级，确保队列关闭时拒绝提交，避免多个任务直接抢占显卡。

```bash
loaf run --target gpu --priority 0 --job-key baseline --json -- python3 train.py
```

入队时，Loaf 已经复制选中的代码，保存了命令和环境变量设置。之后修改本地代码只影响新提交的任务。`data/`、`.venv/` 等共享目录仍指向实时内容，先完成上传或依赖更新，再提交需要它们的任务。

暂停会话前，宿主将会话 ID 与完整的 `data.run_id` 一起保存。两个项目可以使用同一个任务键，分发结果时按任务 ID 匹配会话。使用同一本地状态库，从任意目录为每个 ID 启动一个后台进程。结果分别下载到原项目的 `loaf-results/ID/`。

```bash
loaf wait ID --pull --json
```

模型可以暂停，宿主负责接收结果并恢复对应会话。宿主断线后远端仍会继续派发，宿主重启后用原 ID 和原下载参数续等。恢复会话前先核对返回的 `data.run_id` 和[执行结果](json.md)。等待超时或中断时保留对应关系。任务结束即释放槽位，下载和分析不占用下一项任务的时间。

## 查看与调整队列

| 命令 | 作用 |
| --- | --- |
| `loaf queue --target gpu` | 查看占用槽位和等待中的任务。本机认识的任务显示项目名和可选任务键，其他任务保留远端 ID |
| `loaf queue pause` | 暂停派发，继续接收新任务，已运行的任务不受影响 |
| `loaf queue resume` | 恢复派发，机器重启后也用这条命令 |
| `loaf stop ID` | 未启动时尽量取消，已经启动则停止核验过的任务 |
| `loaf queue disable` | 空闲时关闭队列与空闲关机计时，后续任务直接运行 |

队列管理默认操作已选机器，也可用 `--target` 指定。暂停期间普通任务仍会入队。`run --priority 10` 会排在优先级较低的等待任务之前。默认优先级为 0，同级按远端入队顺序派发。已经占位的任务不会被抢占。

`--priority` 不能与 `--direct` 合用。无法确认队列是否启用时，Loaf 会中止提交。`run --direct` 只为本次运行绕过队列。`exec`、原生 SSH 和其他远端用户的进程也可能使用同一张卡。Loaf 无法限制队列以外的程序。

任务在程序启动前就可能占用槽位。要确认是否已运行，用 `loaf status ID --refresh`。没有任务且未设置空闲关机时，调度进程空闲五分钟后正常退出。若重启后仍有任务等待，用 `loaf queue resume` 恢复派发。

在克隆机上，查询队列不会改变机器绑定。只有既无等待任务又无占位任务时，`queue enable` 才能接管复制来的队列。仅在需要恢复队列时考虑 `queue reset`。原机上它会拒绝仍有活进程或启动情况不明的重置，保留等待任务。在克隆机上它会关闭继承的未完成请求。重置会清除队列通知配置。先看[故障恢复](troubleshooting.md)。

## 使用多张显卡

```bash
loaf queue enable --target gpu --slots 2 --gpus 0,1,2,3 --gpus-per-slot 2
loaf queue enable --target gpu --idle-shutdown 0s
```

第一条让两个槽位分别使用 0、1 号卡和 2、3 号卡。第二条仅关闭空闲关机。**更新已启用的队列时，省略的容量设置保持原值。** 要重新分卡，把受影响的参数一起指定。

- 首次启用或关闭后重新启用，默认一个槽位，通过 `nvidia-smi` 探测显卡，按槽位均分并向下取整。没有显卡时只限制并发数。显式设置 `--gpus-per-slot` 需要已有卡池，探测失败时可用 `--gpus` 指定。
- 槽位数为 1–64。GPU 编号不可重复，所有槽位需要的卡数不能超过卡池容量。排队任务由队列设置 `CUDA_VISIBLE_DEVICES`，请从 `run.env` 和 `-e` 移除该变量。更换卡池或每槽卡数前，先等已占用的槽位释放。
- `queue list --limit N` 默认最多列出 100 条，上限 1000。`position` 是从 1 开始的等待顺序，`slot_index` 是从 0 开始的槽位编号。`status` 仍用于查看本地历史。

## 关机需要单独授权

| 目的 | 参数 |
| --- | --- |
| 限制任务时长，保留机器 | `run --max-runtime 2h` |
| 整个队列空闲一段时间后关机 | `queue enable --idle-shutdown 15m` |
| 专用机器上的直跑任务结束后关机 | `run --direct --auto-stop` |
| 下载后尝试关闭支持的云实例 | `wait ID --pull --auto-stop` |
| 到点强制关闭 AutoDL 实例，可能中断其他工作 | [平台定时](cloud.md) |

- `--max-runtime` 从程序启动计时，排队时间不计入。到期返回 `stopped` 和 `MAX_RUNTIME_EXCEEDED`。单独设置运行时限不会关机。
- `run --auto-stop` 只适用于直跑。成功、失败和达到运行时限都会触发，手动停止、取消排队和任务丢失不会触发。后台提交由远端执行关机。前台等待云任务或自动下载时，远端兜底关机会留出 60 秒，断线后仍可能生效。
- `wait ID --pull --auto-stop` 要求任务绑定支持关机的云实例。取消等待或等待超时，本次等待不会发起关机。任务成功时要先完成要求的下载。此前设置的定时仍需单独核对。
- 若 `auto_stop.status` 为 `skipped`，保留任务结果和已下载文件。查看 `auto_stop.error`，区分仍有其他工作（`QUEUE_NOT_IDLE`、`MACHINE_NOT_IDLE`）和无法核实（`QUEUE_STATUS_UNAVAILABLE`、`SHUTDOWN_UNVERIFIED`）。先检查原机再决定下一步。

队列空闲关机还会检查直跑任务和进行中的项目传输。它无法覆盖外部程序，也不会等离线客户端回来下载。

### 销毁磁盘前

先等任务结束或停止任务，再下载需要的文件。本地历史、已保存的结果状态、任务键、云请求收据和已下载文件会保留。磁盘上的任务控制记录、队列、共享数据、日志和产物会一起消失。即使本地仍显示 `succeeded`，也无法据此恢复文件。

## 可选 HTTP 通知

在个人 `config.toml` 中填写地址，通过环境变量名引用密钥。在提交命令的终端设置该变量。无需认证时省略 `bearer_env`。

```toml
[notify]
webhook = "https://hooks.example/loaf"
bearer_env = "LOAF_HOOK_TOKEN"
```

每次运行读取当前通知配置。队列在首次启用时保存空闲关机通知配置。要修改它，等队列空闲后关闭，更新配置文件，再按所需容量和计时重新启用。`wait` 不发送通知。

远端保存结果后通过 JSON POST 发送 `run.completed`，包含 `run_id`、`status`、`occurred_at` 和可用的 `exit_code`。队列在最后一次空闲检查前发送 `queue.idle_shutdown`，可选字段 `auto_stopped` 表示准备关机，是否已关机需另行核实。

一次成功任务发出的通知示例如下。

```json
{"event":"run.completed","run_id":"r_0123456789abcdef01234567","target":"lab","status":"succeeded","exit_code":0,"occurred_at":"2026-01-01T00:00:02Z"}
```

投递超时为 10 秒，不跟随重定向，失败不影响任务结果。派发前失败可能没有通知。载荷可能包含任务键和失败日志，程序应避免打印秘密信息。Bearer 认证要求 HTTPS。回环地址以外的明文 HTTP 需要显式设置 `allow_insecure_http = true`。
