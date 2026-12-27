# 任务出错后如何继续

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/troubleshooting.md)

## 到底跑没跑

保留第一次返回的结果和 ID。`loaf status ID --json` 查询一个任务。`loaf status ID --local --json` 离线查看原绑定。只有任务键时，在提交项目中执行 `loaf status --job-key KEY --json`。

| 看到什么 | 下一步 |
| --- | --- |
| `reason=NOT_SUBMITTED` | 同步或复制失败，启动或入队请求尚未发出。修复原因后可主动重提。本地保存成功时原键可复用，可用 `status ID --local` 查看旧 ID 的失败结论。未提交的记录不进历史列表 |
| 只有 `submission=preparing` | 准备可能仍在进行。查看原提交进程，单凭此字段无法认定重试安全 |
| `JOB_KEY_EXISTS` | 跟进 `error.existing_run_id`。换键会创建另一项任务 |
| `JOB_KEY_NOT_FOUND` | 核对提交时的项目和本地状态库。有原 ID 时直接按 ID 查。本地找不到键，仍有可能已启动任务 |
| `submission=uncertain`、`SUBMISSION_UNKNOWN` 或 `QUEUE_ENQUEUE_UNCONFIRMED` | 查原 ID。断线或没有查到记录都不能证明远端拒绝接收，切勿自动重提 |
| `WAIT_TIMEOUT`、断线或中断观察 | 带原下载参数重试 `wait ID`。`next_actions` 里可能已有完整命令 |
| `succeeded` 但下载失败 | 检查 `pull.missing_paths` 和目标目录。只重试 `loaf pull ID`，若之前用了 `--into`，沿用原父目录 |
| `state_error` | 保存这次返回的事实和 ID，检查本地磁盘空间和权限后再依赖本地记录 |
| `failed` | 看 `exit_code`、`reason` 和 `log_tail`，需要更多信息时用 `loaf logs ID`。派发阶段就失败的任务可能没有进程或日志 |

### PROJECT_MISMATCH

保留远端目录，先看原提交回执，再判断能否重试。

- **`error.stage=sync` 且 `data.reason=NOT_SUBMITTED`**。启动或入队请求尚未发出。可按下方说明更换存储根，再主动提交。本地保存成功后才能复用任务键。
- **`error.stage=observe` 或 `data.submission=uncertain`**。任务可能已经启动。用 `loaf status ID --local --json` 核对原机器和路径，恢复对原绑定的访问后用 `loaf status ID --json` 复查。不要重提或换键。

## 操作中途断线

| 错误 | 先核对什么 |
| --- | --- |
| `STOP_UNCONFIRMED` 或 `QUEUE_CANCEL_UNCONFIRMED` | 用 `loaf status ID --refresh --json` 复查。派发前取消会返回 `stopped` 和 `QUEUE_CANCELED`。若任务已启动，先确认当前状态再决定是否再次停止 |
| `QUEUE_CONTROL_UNCONFIRMED` | 在同一台机器上用 `loaf queue --target lab --json` 核对容量、暂停状态和关机计时，再决定是否修改 |
| `EXEC_UNCONFIRMED` | 前台命令没有任务 ID。先看远端文件或进程，响应丢失时命令可能已经执行 |
| `CLOUD_UNCONFIRMED` | 保存请求 ID，[核对原操作](cloud.md#核对原请求) |

## 定位原因

- **输入。** 查 `loaf help run --json` 和 `error.issues`，参数以本机安装版本为准。找不到程序时检查非交互 SSH 的 PATH，或使用绝对路径。`run` 还会使用已有的项目虚拟环境。
- **连接。** 用 `loaf machine show lab` 核对主机、用户名和端口，确认两端都有 rsync。首次连接静态主机时，核对指纹后可通过 `loaf ssh --target lab` 确认。若主机密钥发生变化，查清原因后再修改 `known_hosts`。
- **源码体积。** 源码同步遇到 `SYNC_TOO_LARGE` 时先看 `error.detail` 列出的最大文件（最多五个）。用 `loaf push --dry-run --allow-large --json` 在本地查看完整清单，再[排除大文件或单独上传](configuration.md)。若上传数据时超限，给原上传命令加 `--dry-run --allow-large` 预览。
- **项目目录。** `PROJECT_BUSY` 时等其他传输结束。同步目录冲突或出现 `PROJECT_UNOWNED` 时保留原文件。静态 SSH 主机可用 `loaf machine add fresh --ssh lab-gpu --remote-dir '~/loaf-new'` 更换存储根，新任务再指定 `--target fresh`。
- **SSH 工作目录。** 若 `ssh` 或 `exec` 拒绝进入项目，用 `loaf exec --cwd '' -- pwd` 显式进入主目录。检查存储根目录、调试目录及私有目录 `.loaf/<项目名>/` 的访问权限。权限不足、路径含符号链接或调试目录仍在但私有状态丢失，都可能导致 `UNSAFE_PATH`。移动目录或重新挂载后若出现 `PROJECT_UNOWNED`，请恢复原目录和挂载，或改用新的存储根目录。保留旧任务文件。
- **`PUSH_FAILED`。** 调试目录可能已更新部分文件。再次推送前，检查写入权限、可用空间和文件与目录同名的冲突。`run --push` 刷新失败时不会启动任务或入队。
- **队列。** 用 `loaf queue` 查看，用 `loaf queue resume` 恢复派发。`QUEUE_CAPACITY_BUSY` 时核对排队和占位任务，等冲突的任务结束再调整容量或关闭队列。`QUEUE_INVALID_SLOTS` 时核对槽位数乘以每槽卡数是否超过卡池容量。遇到 `QUEUE_IDENTITY_MISMATCH`，先确认主机身份再[处理克隆队列](async.md)。
- **主机丢失。** `HOST_REBOOTED` 表明旧进程已经消失。`SUPERVISOR_LOST_CHILD_ALIVE` 表明仍有工作进程，获授权后按原 ID 停止。进程组仍存活时，Loaf 会拒绝清理。
- **删除。** 遇到 `CLEAN_UNCONFIRMED`，先核对原 ID，再按授权重试同一 ID。已确认 `lost` 的任务也可以用 `loaf clean ID --dry-run` 预览。主机不可达时先恢复连接。执行结果未知时，Loaf 会拒绝删除。

## SSH 时间花在哪里

```bash
loaf check --target lab --trace --json
```

普通 `check` 不会在远端安装程序。用 `error.stage` 定位失败环节，查看 `trace.stages` 中各阶段的耗时。阶段可能重叠，总耗时看 `trace.total_millis`。`read_retries` 和 `reconnects` 分别记录读重试与重连次数。跟踪信息省略命令和凭据，分享前仍需检查机器报告的其他字段。

读取或下载遇到临时连接故障时，Loaf 最多重试一次。源码同步、提交、前台执行、停止和删除均不会自动重放。`logs -f` 断开后，用 `loaf logs ID -n 30` 重新取日志尾部。流式命令和原生 SSH 命令不支持跟踪。

原生 Windows 每次独立连接，`masters_established=0` 属于正常情况。混用 SSH 工具时核对 [MSYS2 根目录](installation.md)。遇到 `UNSAFE_PATH`，检查保留名称、末尾的空格和点、大小写冲突和软链接。状态与凭据文件保存在本地 NTFS 盘并限制访问权限，修复权限时保留原文件。WSL 的状态和凭据独立保存。状态格式不兼容时看[升级](upgrading.md)。
