# 读取 Loaf 的结构化结果

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/json.md)

用 `loaf help run --json` 查看已安装版本的参数、类型和示例。`--json` 关闭交互提示，与 `-i` 冲突。有限命令向 stdout 输出一个对象。

```json
{"schema_version":1,"ok":true,"data":{}}
```

**即使失败也要读 `data`。** 退出码 0 和 `ok=true` 描述 CLI 操作。查询成功时实验可能失败，下载失败时实验也可能已经成功。

| 退出码 | 含义 |
| --- | --- |
| 0 | 操作成功，任务结果看 `data.status` |
| 1 | 操作失败或只取得部分结果 |
| 2 | 输入或配置有误，检查 `error` 下的 `argument`、`reason`、`location`、`issues`、`help_command` |
| 3 | 变更结果未确认。保留原 ID，按[故障恢复](troubleshooting.md)核实后再操作 |

按 `error.code` 和 `error.stage` 判断分支。消息、提示和详情可能随语言变化。允许出现新字段或省略可选值。`next_actions[].command` 是以 `loaf` 开头的参数数组，直接按数组传参，保留每个参数的边界。执行前检查 `requires_confirmation` 和现有授权，建议命令本身不代表已获许可。

本地数据库被占用、确认空间不足和访问超时分别返回 `STATE_BUSY`、`STATE_FULL` 和 `STATE_TIMEOUT`。遇到 `STATE_IO` 时，请检查剩余磁盘空间以及数据库和所在目录的写入权限。即使只执行查询，SQLite 也可能需要创建或更新 WAL 和 SHM 文件。

云收据写入失败时，云操作可能保留自己的错误码。查看 `error.reason` 中的 `local_state_busy`、`local_state_full`、`local_state_timeout`、`local_state_io` 或 `local_state_readonly`。保留已确认的结果，[按原 ID 恢复](cloud.md#核对原请求)。

若 `error.reason=local_schema_mismatch`，`error.location.file` 指向本地数据库，`actual_version` 和 `expected_version` 分别用字符串表示实际和要求的数据库结构版本。清空本地历史前先读[升级说明](upgrading.md)。

遇到 [`PROJECT_MISMATCH`](troubleshooting.md#project_mismatch) 时还要看 `data.reason` 和 `data.submission`。只有提交进程可以确认 `NOT_SUBMITTED`，查询报错不能证明可以安全重提。

## 根据帮助组装命令

在 `loaf help run --json` 中查看 `data.arguments` 和 `data.flags`。逐项检查 `type`、`repeatable`，以及可能出现的 `list_format`、`requires` 和 `conflicts_with`。`default` 是内置默认值，`config_key` 指出可修改它的配置项。`data.examples` 是参数数组的列表，使用时保留参数边界。用 `loaf run --dry-run --json -- python3 train.py` 预览当前项目的实际设置。

## 任务身份和执行结果

`run`、`wait ID`、`status ID`、`status --job-key KEY`、有限的 `logs ID` 和 `stop ID` 在 `data` 返回一个任务。宿主要尽早拿到 ID 时先单独提交。`run --wait` 和 `run --pull` 只返回一次最终响应。

| 字段 | 读法 |
| --- | --- |
| `run_id`、`target`、`remote_dir`、`version`、可选 `job_key` | 保存完整 ID，后续操作沿用任务原有的机器和目录 |
| `work_dir` | 任务独立副本的预定绝对路径，位于调试目录 `remote_dir` 之外。请直接读该字段。历史列表、清理中、已清理或目录布局未知时省略。此字段不能证明任务已运行或文件存在。 |
| `submission` | `preparing` 表示尚在准备，`not_submitted` 表示提交前同步失败，`uncertain` 需要核实，`queued` 确认已入队，`submitted` 确认启动已被接受 |
| `status` | `queued`、`starting`、`running` 等中间状态可能变化。终态包括 `succeeded`、`failed`、`stopped`、`lost`。仅有 `unknown` 无法判断是否启动 |
| `queue` | 存在时用 `queue.state` 查看入队和派发进度。仅有槽位分配还不能确认程序已启动 |
| `reason`、`phase`、`exit_code`、`signal` | 查看失败或停止原因。退出码可为空。`NOT_SUBMITTED` 且本地保存成功时可以主动复用任务键 |
| `created_at`、`observed_at`、`completed_at`、`duration_millis` | 区分历史观测与当前状态 |
| `query_error`、`last_query_failure`、`state_error` | 分别表示当前观测错误、上次查询失败和本地写入失败。仍要保留已确认的事实 |
| `timed_out` | 本地等待到期，用原 ID 续等 |
| `log`、`log_tail` | 有限日志块或失败摘要，后者最多 60 行、32 KiB。`logs ID -n 0` 不返回日志正文。只读几行不会截短已缓存的摘要。历史列表省略日志 |
| `pull`、`auto_stop`、`shutdown` | 分别查看下载、条件关机和平台定时的结果 |
| `cleaned_at`、`cleanup_pending` | 即使任务结果不变，远端文件也可能已被清理 |

需要记录命令时请自行保存。运行回执没有 `command`、`metadata` 或 `run_mode`。预览提供 `args`，环境变量只列名称。使用 `--on-run ID` 时，离线预览包含 `on_run` 和原机器别名，实际提交时再验证绑定。

`run --pull` 和 `wait ID --pull` 的下载目录看 `data.pull.destination`，单独 `pull ID` 看 `data.destination`。遇到 `OUTPUT_MISSING`，对照同层的 `downloaded_paths` 和 `missing_paths`。缺少 `changed_files` 代表没有已确认的变更数量，明确返回 0 才代表没有变化。

建议的续等命令会按需携带 `--timeout`、`--pull`、`--into`、`--json`。相对目录要从原调用处使用。执行成功但下载失败时仅建议 `pull`。关机需要另行核对授权。

[成功](../examples/succeeded.json) · [实验退出码 7](../examples/training-failed.json) · [接收后断线](../examples/accepted-unreachable.json) · [本地写入失败](../examples/state-error.json) · [历史](../examples/local-history.json)

## 其他有限响应

| 命令 | `data` 中的常用字段 |
| --- | --- |
| `status` | `source=local`、`runs[]`、`total`、`limit`、`truncated`。只有入队回执时可同时出现 `submission=queued` 和 `status=unknown` |
| `status ID --local` | 任务字段加上 `project_root`、`project_id`、`outputs`、`client_version`、`compatible` 和原连接目标或实例 |
| `queue` | 本机别名 `target`、`status` 对象中的 `slots`、`reserved`、`queued`、`paused`、`coordinator_running`，可选的 `gpus`、`gpus_per_slot` 和 `idle_shutdown_millis`、可选 `has_more` 与 `requests[]`。每行含 `run_id`、`project_id`、`state`、`priority`、`sequence`。本地匹配后可有 `project_name` 和 `job_key`。排位看 `position`，分卡看 `slot_index` 和 `gpu_ids` |
| `run --dry-run` | `target`、`args`、文件数 `source.files`、`source.bytes`、`outputs`、`wait`，以及 `environment_keys` 等可选设置。仅显式启用 `--push` 时有 `push=true` |
| `push` | `selected_files`、`selected_bytes`，传输成功后还有 `remote_dir` 和 `changed_files`。计数只统计传到缓存或共享目录的文件，为零时刷新仍可能覆盖远端修改。源码预览附 `selection_source`、`policy`、`excluded[]` 和 `files[]`，推送源码时 `remote_dir` 指调试目录，上传数据时指目标共享目录，并附 `local_path` 和 `shared_dir` |
| `path ID RELATIVE_PATH` | 成功时返回 `run_id` 和已检查的远端绝对路径 `path`。文件不存在时返回 `OUTPUT_MISSING`。 |
| `pull ID` | `destination`、`paths`、`downloaded_paths`、`missing_paths` 和可选 `changed_files`。自动下载时放在 `pull` 下 |
| `clean` | `dry_run` 和 `runs[]`，每项含 `run`、`path`、`eligible`、`cleaned` 及可选的 `error_code`。只有远端确认清理后才有 `cleaned=true`。 |
| `machine` | 已保存的 `targets` 和项目选择 `project`。`machine ssh-config` 返回 `content` 和 `written` |
| `check` | `report.remote_tools`、`report.disk_available_bytes` 与 `report.resources`。后者的 `gpus[].process_count` 缺失表示未知，明确为 0 才表示未检测到进程 |

## 读取流式结果

逐行读取带版本的对象，检查 `data.type`，直到 `end` 或 `error`。失败时可能只收到一行错误。只有 EOF 无法确认执行完成。原生 `ssh` 和 `forward` 不接受 JSON。

- `exec --json` 的 `chunk` 包含 `stream`、字节偏移 `offset`、`encoding`（`utf-8` 或 `base64`）和 `data`。每块最多 32 KiB 原始数据。按解码后的字节数分别累计 stdout 和 stderr。
- 无法核验或进入已推送的项目目录时，`exec --json` 以 `status=not_started` 结束，省略 `exit_code`。
- `exec --workdir-of ID --json -- 命令` 使用相同的输出流。运行器拒绝进入目录时，末条错误报告 `status=not_started`。遇到 `OUTPUT_UNCONFIRMED` 时先用 `loaf status ID` 检查任务。SSH 退出码为 255 时无法确认命令执行情况，重试前先核实实际影响。
- `logs ID -f --json` 在 `data.run.log` 提供最多 256 KiB 的日志块、字节偏移和截断标记。
- `cloud search --watch 10m --json` 输出带 `observation` 的 `change` 或 `heartbeat`。单次搜索返回 `matches` 和可选的 `rejected_summary`、`rejected`。

## 云操作结果

云操作可在顶层 `context` 提供账号、产品、阶段、请求和实例 ID。为 acquire、bind、start、stop 添加 `--progress=json --json` 时，进度写入 **stderr**，以 stdout 的最终响应做决定。

按 `error.code` 和 `next_actions` 决定如何恢复。AutoDL 返回的原始错误码、消息和 HTTP 状态分别见 `error.provider_code`、`error.provider_message` 和 `error.http_status`。数字错误码按原值以字符串返回。平台未提供错误码时，`error.provider_code` 可能是 Loaf 的分类，例如 `TRANSPORT`。

`cloud requests ID --json` 的 `data` 保留最后一次尝试收到的平台错误字段。首次尝试下单前若查库存或询价失败，收据会保存该错误，状态为 `not_created`，`attempts=0`。后续轮询不会覆盖已有的下单回执。消息原样保存，可能含敏感信息，分享前请先检查。Loaf 不保存完整响应体或响应头，也不会把这些诊断信息发到 Webhook。

| 命令 | 在 `data` 中查看 |
| --- | --- |
| `cloud search` | `matches[]`、`examined` 和 `complete` 反映匹配结果和扫描范围。一个报价可在 `rejected_summary` 中计入多种原因。加 `--show-rejected` 后用 `rejected` 按报价 ID 查原因 |
| `cloud list`、`cloud info` | 列表返回 `instances[]` 和 `complete`。详情直接返回含 `instance.id`、`status`、`observed_at` 的对象。库存与价格看可选的 `idle_gpus`、`hourly_price`、`storage_daily_price` |
| `cloud acquire --dry-run` | `plan`、`sources`、`pending_checks`。预览无法确认库存或价格 |
| `cloud acquire`、`cloud bind` | 绑定时看 `target`、`instance.id`、`status` 和可选的 `request`、`ssh_key_authorized`、`source_release`。更早失败时可能直接返回收据 |
| `cloud requests [ID]` | `requests[]` 或单张收据。保存 `request_id`、`operation`、`status` 和已知的 `instance.id`、`operation_id`，用于[核对原请求](cloud.md#核对原请求) |
| `cloud resize` | `disk.current_gb`、`disk.target_gb`、`disk.storage_daily_price` 和 `disk.restart_required`。扩容的 `status` 与 `restart.status` 分开判断 |
| `cloud keepalive` | `pings`、`elapsed_ms`、`reason` 和可选的 `last`、`release_receipt` |

库存或价格缺失表示未知。AutoDL 算力报价按整机每小时计，存储按日计，金额使用人民币十进制字符串。`cloud info` 中 `shutdown_known=true` 且没有 `shutdown_at` 表示没有定时。缺少 `shutdown_known` 则无法确定。定时的 `shutdown.request_id` 与创建或开机收据分别保存。
