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

按 `error.code` 和 `error.stage` 判断分支。消息、提示和详情可能随语言变化。允许出现新字段或省略可选值。`next_actions[].command` 是参数数组。执行前检查 `requires_confirmation` 和现有授权，建议命令本身不代表已获许可。

## 任务身份和执行结果

`run`、`wait ID`、`status ID`、`status --job-key KEY`、有限的 `logs ID` 和 `stop ID` 在 `data` 返回一个任务。宿主要尽早拿到 ID 时先单独提交。`run --wait` 和 `run --pull` 只返回一次最终响应。

| 字段 | 读法 |
| --- | --- |
| `run_id`、`target`、`remote_dir`、`version`、可选 `job_key` | 保存完整 ID，后续操作沿用任务原有的机器和目录 |
| `submission` | `preparing` 表示尚在准备，`not_submitted` 表示提交前同步失败，`uncertain` 需要核实，`queued` 确认已入队，`submitted` 确认启动已被接受 |
| `status` | `queued`、`starting`、`running` 等中间状态可能变化。终态包括 `succeeded`、`failed`、`stopped`、`lost`。仅有 `unknown` 无法判断是否启动 |
| `reason`、`phase`、`exit_code`、`signal` | 查看失败或停止原因。退出码可为空。`NOT_SUBMITTED` 且本地保存成功时可以主动复用任务键 |
| `created_at`、`observed_at`、`completed_at`、`duration_millis` | 区分历史观测与当前状态 |
| `query_error`、`last_query_failure`、`state_error` | 分别表示当前观测错误、上次查询失败和本地写入失败。仍要保留已确认的事实 |
| `timed_out` | 本地等待到期，用原 ID 续等 |
| `log`、`log_tail` | 有限日志块或可用的失败日志尾部，后者最多 60 行、32 KiB。历史列表省略日志 |
| `pull`、`auto_stop`、`shutdown` | 分别查看下载、条件关机和平台定时的结果 |
| `cleaned_at`、`cleanup_pending` | 即使任务结果不变，远端文件也可能已被清理 |

建议的续等命令会按需携带 `--timeout`、`--pull`、`--into`、`--json`。相对目录要从原调用处使用。执行成功但下载失败时仅建议 `pull`。关机需要另行核对授权。

[成功](../examples/succeeded.json) · [实验退出码 7](../examples/training-failed.json) · [接收后断线](../examples/accepted-unreachable.json) · [本地写入失败](../examples/state-error.json) · [历史](../examples/local-history.json)

## 其他有限响应

| 命令 | `data` 中的常用字段 |
| --- | --- |
| `status` | `source=local`、`runs[]`、`total`、`limit`、`truncated`。只有入队回执时可同时出现 `submission=queued` 和 `status=unknown` |
| `status ID --local` | 任务字段加上 `project_root`、`project_id`、`outputs`、`client_version`、`compatible` 和原连接目标或实例 |
| `queue` | 本机别名 `target`、容量和数量 `status`、可选 `has_more` 与 `requests[]`。每行含 `run_id`、`project_id`、`state`、`priority`、`sequence`。本地匹配后可有 `project_name` 和 `job_key`。排位看 `position`，分卡看 `slot_index` 和 `gpu_ids` |
| `run --dry-run` | `target`、`args`、文件数 `source.files`、`source.bytes`、`outputs`、`wait`，以及 `environment_keys` 等可选设置 |
| `sync`、`upload` | `selected_files`、`selected_bytes` 和可选 `changed_files`。同步预览附 `files`，上传含 `local_path` 和 `shared_dir` |
| `pull ID` | `destination`、`paths`、`downloaded_paths`、`missing_paths` 和可选 `changed_files`。自动下载时放在 `pull` 下 |
| `clean` | `dry_run` 和 `runs[]`，每项含 `run`、`path`、`eligible`、`cleaned` 及可选 `forced` 或 `error_code` |
| `machine`、`check` | 已保存的 `targets` 和项目选择，或包含工具、磁盘与资源读数的 `report` |

## 流式和云操作结果

逐行读取带版本的对象，直到 `end` 或 `error`。只有 EOF 无法确认执行完成。原生 `ssh` 和 `forward` 不接受 JSON。

- `exec --json` 的 `chunk` 包含 `stream`、字节偏移 `offset`、`encoding`（`utf-8` 或 `base64`）和 `data`。stdout、stderr 分别计数。
- `logs ID -f --json` 在 `data.run.log` 提供日志块、字节偏移和截断标记。
- `cloud search --watch 10m --json` 输出带 `observation` 的 `change` 或 `heartbeat`。单次搜索返回 `matches` 和可选的 `rejected_summary`、`rejected`。

云操作可在顶层 `context` 提供账号、产品、阶段、请求和实例 ID。为 acquire、bind、start、stop 添加 `--progress=json --json` 时，进度写入 **stderr**，以 stdout 的最终响应做决定。

`cloud list` 返回 `instances[]` 和 `complete`。`cloud info` 返回 `instance.id`、`status` 及可选的价格、容量和期限。价格、库存或 `shutdown_known` 缺失表示未知。绑定可返回 `target`、`instance`、`request` 和 `ssh_key_authorized`。扩容的 `disk`、`status` 与 `restart.status` 分开检查。保留每个请求 ID，包括定时的 `shutdown.request_id`。详见[云资源](cloud.md)。
