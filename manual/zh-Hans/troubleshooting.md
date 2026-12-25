# 任务出错后如何继续

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/troubleshooting.md)

## 到底跑没跑

保留第一次返回的结果和 ID。`loaf status ID --json` 查询一个任务。`loaf status ID --local --json` 离线查看原绑定。只有任务键时，在提交项目中执行 `loaf status --job-key KEY --json`。

| 看到什么 | 下一步 |
| --- | --- |
| `reason=NOT_SUBMITTED` | 同步或复制失败，启动或入队请求尚未发出。修复原因后可主动重提。本地保存成功时原键可复用，可用 `status ID --local` 查看旧 ID 的失败结论。未提交的记录不进历史列表 |
| 只有 `submission=preparing` | 准备可能仍在进行。查看原提交进程，单凭此字段无法认定重试安全 |
| `JOB_KEY_EXISTS` | 跟进 `error.existing_run_id`。换键会创建另一项任务 |
| `submission=uncertain`、`SUBMISSION_UNKNOWN` 或 `QUEUE_ENQUEUE_UNCONFIRMED` | 查原 ID。断线或没有查到记录都不能证明远端拒绝接收，切勿自动重提 |
| `WAIT_TIMEOUT`、断线或中断观察 | 带原下载参数重试 `wait ID`。`next_actions` 里可能已有完整命令 |
| `succeeded` 但下载失败 | 检查 `pull.missing_paths` 和目标目录。用原父目录重试 `loaf pull ID --into ./results` |
| `state_error` | 保存这次返回的事实和 ID，检查本地磁盘空间和权限后再依赖本地记录 |
| `failed` | 看 `exit_code`、`reason` 和 `log_tail`，需要更多信息时用 `loaf logs ID`。派发阶段就失败的任务可能没有进程或日志 |

## 定位原因

- **输入。** 查 `loaf help run --json` 和 `error.issues`，参数以本机安装版本为准。找不到程序时检查非交互 SSH 的 PATH，或使用绝对路径。`run` 还会使用已有的项目虚拟环境。
- **连接。** 执行 `loaf check --target lab --trace --json`。用原生 SSH 核对主机、密钥、端口和主机信任，确认两端都有 rsync。Windows 检查[配套的 MSYS2 工具](installation.md)。未确认的 `exec` 可能已经执行。
- **源码。** `SYNC_TOO_LARGE` 时检查 `loaf sync --dry-run`，将大文件移到[共享目录](configuration.md)。`PROJECT_BUSY` 时等其他传输结束。`PROJECT_MISMATCH` 或 `PROJECT_UNOWNED` 时保留原目录。可用 `loaf machine add fresh --ssh lab-gpu --remote-dir '~/loaf-new'` 换存储根，再指定 `--target fresh`。
- **队列。** 用 `loaf queue` 查看，用 `loaf queue resume` 恢复派发。`QUEUE_INVALID_SLOTS` 时核对槽位数乘以每槽卡数是否超过卡池容量。遇到 `QUEUE_IDENTITY_MISMATCH`，先确认主机身份再[处理克隆队列](async.md)。
- **主机丢失。** `HOST_REBOOTED` 表明旧进程已经消失。`SUPERVISOR_LOST_CHILD_ALIVE` 表明仍有工作进程，获授权后按原 ID 停止。即使强制清理也会拒绝删除已确认仍在运行的进程组。
- **删除。** 遇到 `CLEAN_UNCONFIRMED`，先核对原 ID，再按授权重试同一 ID。`clean ID --force --dry-run` 可预览丢失记录的清理范围。主机不可达时，本地清理无法证明远端已删除。先保存仍需要的文件。

付费操作要保留请求 ID，按[云资源](cloud.md)说明核对。状态格式不兼容时看[升级](upgrading.md)。
