# 多个项目共享机器与接收通知

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/async.md)

## 多个项目共用一张显卡

针对这台机器和远端 SSH 用户启用一次队列。默认一个槽位，一次只运行一个任务。

```bash
loaf queue enable --target gpu
```

每个项目在自己的目录里提交。指向同一远端用户的不同机器别名共用容量。

```bash
loaf run --target gpu --job-key baseline --json -- python3 train.py
```

任务被接收后，宿主保存原会话和 `data.run_id`。使用同一本地状态库，从统一目录为每个 ID 启动一个后台进程。

```bash
loaf wait ID --pull --into ./results --json
```

模型可以暂停，宿主负责接收结果并恢复对应会话。宿主断线后远端仍会继续派发，重新上线后用原 ID 续等。恢复会话前先检查[执行结果](json.md)。任务结束即释放槽位，下载和分析不占用下一项任务的时间。

## 查看与调整队列

| 命令 | 作用 |
| --- | --- |
| `loaf queue --target gpu` | 查看占用槽位和等待中的任务。本机认识的任务显示项目名和可选任务键，其他任务保留远端 ID |
| `loaf queue pause` | 暂停派发，继续接收新任务，已运行的任务不受影响 |
| `loaf queue resume` | 恢复派发，机器重启后也用这条命令 |
| `loaf stop ID` | 未启动时尽量取消，已经启动则停止核验过的任务 |
| `loaf queue disable` | 空闲时关闭队列与空闲关机计时，后续任务直接运行 |

队列管理默认操作已选机器，也可用 `--target` 指定。暂停期间普通任务仍会入队。`run --priority 10` 会排在优先级较低的等待任务之前。默认优先级为 0，同级按远端入队顺序派发。已经占位的任务不会被抢占。

`run --direct` 只为本次运行绕过队列。`exec`、原生 SSH 和其他远端用户的进程也可能使用同一张卡。Loaf 无法限制队列以外的程序。

仅在队列卡住时考虑 `queue reset`。原机上它会拒绝仍有活进程或启动情况不明的重置，保留等待任务。在克隆机上它会关闭继承的未完成请求。重置会清除队列通知配置。先看[故障恢复](troubleshooting.md)。

## 使用多张显卡

```bash
loaf queue enable --target gpu --slots 2 --gpus 0,1,2,3 --gpus-per-slot 2
loaf queue enable --target gpu --idle-shutdown 0s
```

第一条让两个槽位分别使用 0、1 号卡和 2、3 号卡。第二条仅关闭空闲关机。**更新已启用的队列时，省略的容量设置保持原值。** 要重新分卡，把受影响的参数一起指定。

- 首次启用或关闭后重新启用，默认一个槽位，通过 `nvidia-smi` 探测显卡，按槽位均分并向下取整。没有显卡时只限制并发数。
- 槽位数为 1–64。GPU 编号不可重复，所有槽位需要的卡数不能超过卡池容量。排队任务由队列设置 `CUDA_VISIBLE_DEVICES`，请从 `run.env` 和 `-e` 移除该变量。更换卡池或每槽卡数前，先等已占用的槽位释放。
- `queue list --limit N` 默认最多列出 100 条，上限 1000。`position` 只计算等待中的任务。`status` 仍用于查看本地历史。

## 关机需要单独授权

| 目的 | 参数 |
| --- | --- |
| 限制任务时长，保留机器 | `run --max-runtime 2h` |
| 整个队列空闲一段时间后关机 | `queue enable --idle-shutdown 15m` |
| 专用机器上的直跑任务结束后关机 | `run --direct --auto-stop` |
| 下载后尝试关闭支持的云实例 | `wait ID --pull --auto-stop` |
| 到点强制关闭 AutoDL 实例，可能中断其他工作 | [平台定时](cloud.md) |

单任务自动关机适用于成功、失败或达到运行时限。前台直跑可为下载延迟关机，断线后远端兜底关机仍可能生效。若跳过关机，先检查 `auto_stop` 和其他工作。空闲关机会检查其他 Loaf 活动，无法覆盖外部程序，也不能保证离线客户端已取回结果。

## 可选 HTTP 通知

在个人 `config.toml` 中填写地址，通过环境变量名引用密钥。在提交命令的终端设置该变量。无需认证时省略 `bearer_env`。

```toml
[notify]
webhook = "https://hooks.example/loaf"
bearer_env = "LOAF_HOOK_TOKEN"
```

每次运行读取当前通知配置。队列在首次启用时保存空闲关机通知配置。要修改它，等队列空闲后关闭，更新配置文件，再按所需容量和计时重新启用。`wait` 不发送通知。

远端保存结果后通过 JSON POST 发送 `run.completed`，包含 `run_id`、`status`、`occurred_at` 和可用的 `exit_code`。队列在最后一次空闲检查前发送 `queue.idle_shutdown`，是否已关机需另行核实。

投递超时为 10 秒，不跟随重定向，失败不影响任务结果。派发前失败可能没有通知。载荷可能包含任务键和失败日志，程序应避免打印秘密信息。Bearer 认证要求 HTTPS。回环地址以外的明文 HTTP 需要显式设置 `allow_insecure_http = true`。
