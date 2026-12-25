# 读取 Loaf 的结构化结果

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/json.md)

## 先判断操作，再判断实验

带 `--json` 的有限命令向 stdout 输出单个 JSON 对象：

```json
{"schema_version":1,"ok":true,"data":{}}
```

`data` 随命令而定。失败时 `error` 包含稳定的 `code`、本地化 `message` 及可选 `hint` 与 `detail`。失败响应仍可能包含有用的 `data`，不应仅依赖退出码判断。缺失字段会省略；消费方应容忍新增字段。

`--json` 永不交互提示，且不能与 `-i`／`--interactive` 合用。自动化调用请显式使用 `loaf machine list --json`、`loaf status --json`、`loaf queue list --json`；裸 `loaf --json` 返回离线帮助。

| 操作退出码 | 含义 |
| --- | --- |
| 0 | CLI 操作本身成功（即使被观察的实验失败） |
| 1 | 其他操作失败（含部分查询／部分下载失败或 `SYNC_TOO_LARGE`） |
| 2 | 参数或配置无效（`BAD_CONFIG`） |
| 3 | 未确认的变更操作（`SUBMISSION_UNKNOWN`、`STOP_UNCONFIRMED`、`EXEC_UNCONFIRMED`、`CLEAN_UNCONFIRMED`、`CLOUD_UNCONFIRMED`、`QUEUE_*_UNCONFIRMED`） |

### 任务结果字段（`View`）

共用同一本地状态库时，可从任意目录将完整的 `data.run_id` 传给 `status`、`logs` 或 `wait`。`status ID --local` 返回原项目的 `data.project_root`。在原项目之外执行 `pull` 或 `wait --pull` 时需加 `--into DIR`。使用 `wait --auto-stop` 时须回到原项目。

任务结果包含 `run_id`、`version`、`target`、`remote_dir`、`status`、`created_at` 及可为空的 `exit_code`。可选字段包括 `job_key`、`name`、`tags`、`submission`、`queue_request_id`、`queue`、`phase`、`completed_at`、`duration_millis`、`signal`、`reason`、`query_error`、`state_error`、`log`、`log_tail`、`pull`、`auto_stop`、`stop_grace_millis`、`cleaned_at`、`cleanup_pending`、`last_observation`、`last_query_failure`、`observed_at` 与 `query_interrupted`。

- `status`：`preparing`、`queued`、`starting`、`running`、`succeeded`、`failed`、`stopped`、`lost`、`cleaned` 或 `unknown`。
  - `queued` 表示仍在等候派发；即使尚无任务日志，有限的 `logs` 查询也能返回此状态。
  - `stopped` 配合 `reason: "MAX_RUNTIME_EXCEEDED"` 表示 Supervisor 因远端执行超限停止了任务，而非本地等待超时。
  - `lost`（配合 `reason: "HOST_REBOOTED"`）是在远端宿主机 `boot_id` 变化后自动收敛的确认终态。
  - `unknown` 配合 `reason: "SUPERVISOR_LOST_CHILD_ALIVE"` 表示同一次开机的任务进程组仍存活。先停止任务，再尝试清理。
- `submission`：`preparing`、`queued`、`uncertain` 或 `submitted`。已确认提交不会因后续观察失败而回退。
- `run` 首次返回的 `error.stage = "sync"` 和 `data.reason = "NOT_SUBMITTED"` 表示本次未发送启动或入队请求。准备记录仍为 `data.submission = "preparing"`，未观察到远端执行状态，所以 `data.status` 仍为 `unknown`。按 `error.hint` 修正问题。此原因只出现在本次回执中，之后查到的 `PROJECT_MISMATCH` 或准备记录都不足以证明未启动。接收端返回 `PROJECT_MISMATCH` 时，即使 rsync 同时报管道中断，`error.failure_kind` 仍为 `configuration`。
- `exit_code`：`null` 表示尚无确认退出码；`0` 表示真实的零退出码。
- `duration_millis`：从 `created_at` 到 `completed_at`（已终态）或 `observed_at`（其他状态）的毫秒数。缺少所需时间戳时省略，时钟偏差导致负数时记为 0。它不等同于 `--max-runtime` 的计时。
- `log` 与 `log_tail`：`log` 包含 `text`、字节偏移 `offset` 和 `truncated`。`status` 与 `wait` 可在 `log_tail` 附带最多 60 行、32 KiB 的失败日志。有限的 `run --wait --json` 观察到 `failed` 或 `lost` 时，把可用的失败日志按相同上限保存在 `log.text`，不重复返回 `log_tail`。需要更多时调用 `logs`。
- `pull`：`run --wait ... --pull` 或 `wait ... --pull` 自动拉回 `succeeded` 任务产物时内联的 `PullResult`。
- `auto_stop`：`run --auto-stop` 或单任务 `wait --auto-stop` 返回的关机结果（`target`、`method`——`"cloud_api"` 或 `"remote_shutdown"`、`status`，以及可选 `instance_id`、`request_id`、`error`）。
- `queue`：队列任务的排队元数据（`request_id`、`target_id`、`state`、`sequence`、`slot_index`、`gpu_ids`、`reason_code`）。`state` 为 `queued` 时，机器账本计算 `position`（从 1 开始）和 `ahead`（前方排队请求数，首条为 0）。`queue list` 与 Runner 的单任务 `show`（实时查询结果的 `data.queue`）均可读取两者。
- `query_error`：远端查询失败，不代表训练失败。
- `state_error`：本地持久化失败，已核实的远端状态／退出码仍然有效。
- `last_observation`：本地保存的带时间戳事实（在 `--local` 下不代表实时状态）；`last_query_failure` 单独记录最近一次查询失败。

已保存任务的 `version` 保留来源软件版本。从正式 `v1.0.0` 起，更新的正式 `1.x` 客户端兼容较早正式 `1.x` 格式，详见[升级说明](upgrading.md)。

时间戳为带显式时区的 RFC3339。`wait_millis`、`max_runtime_millis`、`stop_grace_millis`、`idle_shutdown_millis`、`elapsed_millis` 单位为毫秒；日志偏移和文件大小为字节。资源价格为人民币十进制字符串（算力按整机／小时，扩容存储按天）；GPU 显存为单卡容量，命令行内存下限使用 GiB，平台扩容盘参数使用 GB。

## 各命令的数据位置

| 命令 | 有限响应 `data` 结构 |
| --- | --- |
| `run`、`status ID`、`status --job-key KEY`、`stop [ID]`、`logs` | 任务 `View`（有限 `logs` 使用 `data.log`；`run --wait --pull` 内联 `data.pull`；`run --auto-stop` 可返回 `data.auto_stop`） |
| `stop ID1 ID2 …`、`stop --tag TAG` | `runs[]` 各行含任务 `run`（`View`）、`outcome`（`stopped`、`already_terminal` 或 `failed`）和可选 `error`；计数为 `selected`、`stopped`、`already_terminal`、`failed` |
| `status`、`status --local` | `runs`、`total`、`eligible`、`examined`、`matched`、`unresolved`、`state_errors`、`limit`、`truncated`、`filters`（已终态默认走本地缓存，加 `--refresh` 强制远端复查；`--local` 增加 `source: "local"`） |
| `status ID --local`、`status --job-key KEY --local` | 任务 `View` 加 `source: "local"`、`project_id`、`project_root`、`attempted_at`、`outputs`、`client_version`、`compatible`、`instance` 或 `destination`，别名已改绑其他云实例时另有 `current_instance` |
| `run --dry-run` | `run_mode`、规范化 `args`、`setup_present`、`environment_keys`（仅变量名）、`shared_dirs`、`source` 计划、`outputs`、`pull`、`job_key`、`max_runtime_millis`（0 表示不限）、`auto_stop`、`webhook` 及逐字段 `provenance` |
| `machine`、`machine list/show` | `targets` 数组和 `project` 选择 |
| `machine add/use/remove` | 保存的别名、项目选择或删除结果 |
| `machine set` | `target` 与 `run_mode`（`direct` 或 `queue`） |
| `machine ssh-config` | `content`、`written`、`targets`，可选 `path` 与 `include_added` |
| `sync` | 扁平字段：`dry_run`、`root`、生效 `policy`（含 `max_file_size_bytes`、`max_total_size_bytes`、`allow_large`）、`selection_source`、`selected_files`、`selected_bytes`、`excluded`，`--dry-run` 附带 `files`，实际同步附带 `target`／`project_id`／`remote_dir`／`changed_files` |
| `upload` | `dry_run`、绝对路径 `local_path`、`shared_dir`、`selected_files`、`selected_bytes`、`checksum`；可选传输字段 `target`、`project_id`、`remote_dir`（共享目录位置）、`changed_files` |
| `outputs` | 冻结输出根、条目列表、缺失根与有界覆盖计数 |
| `pull [ID] [--into DIR]` | `run_id`、`target`、`destination`、`paths`、`downloaded_paths`、`missing_paths`、`policy` 及可选 `changed_files` |
| `pull ID1 ID2 … [--into DIR]` | `runs[].result`、可选 `runs[].error` 及 `selected`／`completed`／`failed`／`unexamined` 计数。每个任务写入默认下载根目录或 `--into DIR` 下的 ID 子目录 |
| `check` | `report` 包含 `disk_available_bytes`、可选的 `disk_total_bytes` 和 `has_autodl_tmp`，以及含 CPU、内存和 `gpus[]` 的 `resources`。能读取 GPU 进程数时返回 `process_count`，包括零。多目标使用 `checks[]` 和计数。 |
| `wait`（单任务，含标签只匹配一个任务） | 任务 `View` 加布尔值 `timed_out`、`examined`，可选 `failed_fast`、`pull` 和 `auto_stop` |
| `wait`（多个任务） | `runs[]`（可含失败日志 `log_tail` 或确认拉取的 `pull`）、`selected`／`examined`／`unexamined`／`completed`／`pending`／`interrupted`／`query_errors`／`state_errors`／`timed_out`；因确认失败而提前返回时有 `failed_fast: true`；可选 `auto_stops[]`（字段同 `View.auto_stop`） |
| `clean` | `dry_run`、`runs[]`（`run`、`path`、`eligible`、`cleaned`、`forced`、`error_code`）；覆盖终态、已取消／未启动准备（含 `no_start_at` 围栏）及 `--force` |
| `queue list/enable/pause/resume/reset` | `status`（`target_id`、`slots`、`gpus`、`gpus_per_slot`、`idle_shutdown_millis`、`reserved`、`queued`、`paused`、`coordinator_running`）及可选 `requests[]`（排队中含 `position`、`ahead`；已分配时含 `slot_index`、`gpu_ids`） |
| `cloud search` | `plan`、`matches[]`、`offers: null`、`examined`、`complete`、`observed_at`，可选 `scan_offset`／`next_offset`／`has_more`、`rejected_summary`（原因 → 数量），加 `--show-rejected` 后另有 `rejected`（报价 ID → 原因数组） |
| `cloud catalog gpu/region/image` | 账号／产品、规范 `items`、`examined`／`complete` 覆盖与 `observed_at` |
| `cloud profile list/show/save/remove` | 模板列表／作用域及合并后的 `plan` 与字段来源 |
| `cloud acquire --dry-run` | 本地账号／目标／`plan`、字段来源、待在线核验项及可选克隆继承提示 |
| `cloud acquire/bind` | 按阶段返回计划、收据或 `CloudBinding`；失败时保留已知请求与实例 ID |
| `cloud list` | `account`、`product`、`instances[]`（实例对象）、`examined`、`complete` |
| `cloud info` | 单个实例对象 |
| `cloud requests [ID]` | `requests[]` 或单条收据 |
| `cloud start/stop/release/reconcile` | 实例标识或回执字段，按任务开关机时含 `run_id`，Colab `v1beta` 异步创建含可选 `operation_id` |
| `cloud keepalive` | `instance`、`pings`、`elapsed_ms`、`reason`，可选 `last`（含 `kernels`）及可选 `release_receipt` |
| `cloud restart` | `instance`、`restart`、`status`，提交时含 `request_id` |
| `cloud resize` | `instance`、`disk`、`status`，提交时含 `request_id` |
| `cloud account/login/logout/credentials` | 账号／登录结果或连接信息（`credentials` 默认隐藏 SSH 密码或 Colab `proxy_token`，除非 `--show-password`／`--show-token`） |
| `version`、`--version` | 构建、格式、平台、Go 版本、源码提交与可为空的 `modified` 状态 |

列表类命令保留部分成功结果。`status` 中的 `limit` 限制的是检查条目数，未解析行仍会保留；`OUTPUT_MISSING` 时请检查 `downloaded_paths` 与 `missing_paths`；传输未确认完成时省略 `changed_files`，上传预览省略所有传输字段。`wait --fail-fast` 保留完整选择集（含待定任务）；`failed_fast: true` 描述任务结果，命令本身可以退出 0。

### 云查询与绑定字段

- 搜索结果省略空的拒绝映射。同一报价可在 `rejected_summary` 的多种原因下计数。用 `matches` 读取符合条件的报价。
- 实例对象包含 `instance`（`provider`、`product`、`account`、`id`）、`status`、`native_status`、`observed_at`；可选 `aliases`、`name`、`region`、`clone_data_status`、`gpu_model`（字符串）、`gpu_count`（整数）、`hourly_price`（如 `{"amount":"2.50","currency":"CNY"}`）、`pay_mode`（字符串）、无卡模式下的 `no_gpu: true`，以及 Colab 专属字段（`accelerator_variant`、`machine_shape`、`proxy_url`、`proxy_expires_at` 与 `kernels`）。GPU 和价格字段缺失并不表示零。
- `CloudBinding` 包含 `target`、`instance`（同样的实例标识对象）与 `status`；可选 `remote_base`、`clone_data_status`、`request`（收据）、`observation`（搜索结果）、`source_release`（收据）。本机默认公钥就位时返回 `ssh_key_authorized: true`。

普通实例可选 `start_mode`、`idle_gpus`、`total_gpus`、`data_disk_gb`、`paid_data_disk_gb`、`expandable_data_disk_gb` 和 `storage_daily_price`。空闲卡数为 0 与未知不同，缺价格不能视为免费。`release_at`、`rent_deadline` 使用 RFC 3339 时间戳。`release_estimated` 表示释放时间由保留规则估算，`release_soon` 和 `retiring_soon` 分别提示 3 天内释放和 7 天内下架。

普通实例的 `shutdown_known: true` 表示已读取平台定时，若没有 `shutdown_at` 则未设置。可选的 `shutdown_remaining_seconds` 按秒计，`estimated_compute_cost` 只估算剩余算力费。缺失的 `shutdown_known` 表示状态未知。

`cloud stop` 的定时编辑返回 `operation: "schedule"` 和 `shutdown`，可含 `previous_at`、`at` 或 `cancel`。`run`、`start` 和 `acquire` 的预览或计划用 `shutdown.after` 或 `shutdown.at` 表示意图。提交结果的 `shutdown` 另含定时操作的 `status`，已提交时带独立 `request_id`。它与 `auto_stop` 独立。`EARLIER_SHUTDOWN` 表示已保留更早的关机时间。无法核实定时时，直连任务可停留在 `submission: "preparing"`，未发送启动请求。

`cloud acquire` 用 `plan.wait_timeout` 表示等卡时长。`"0s"` 只尝试一次，正时长表示限时等待，`"forever"` 表示不设等卡截止时间。平台报错仍可能结束命令。

`acquire` 的 `plan.data_disk_gb` 为目标总量。`resize --restart` 分别报告扩容和重启，先看扩容的 `status`，再看 `restart.status` 与 `restart.request_id`。`restart.restart_hourly_price` 为重启时价。定时和重启各有独立收据。对未确认操作使用对应请求 ID 执行 `cloud reconcile`，不要重复执行父命令。

`resize` 的 `disk` 包含 `current_gb`、`target_gb`、`free_gb`、`max_increase_gb`、`storage_daily_price`、可选 `current_storage_daily_price` 和 `restart_required`。`quoted` 仅查价，`completed` 确认平台配置已达目标（含无需变更），`accepted` 或 `uncertain` 需核对原请求再操作。注意 `PRICE_LIMIT_EXCEEDED`、`DISK_SIZE_UNAVAILABLE` 和 `INSTANCE_CHANGED`。按任务关机遇到 `RUN_NOT_ELIGIBLE`、`RUN_BOOT_CHANGED`、`MACHINE_NOT_IDLE` 或 `SHUTDOWN_UNVERIFIED` 时不得自动改用别名关机。

## 常见错误码

- **输入／配置（退出码 2）：** `BAD_CONFIG`（附带 `reason`、`argument`、`help_command`，可选 `location` 与 `issues[]`）。
- **同步／Job Key（退出码 1）：** `SYNC_TOO_LARGE`（`detail` 列出超出 50 MiB／文件或 200 MiB 总量限制的前 5 个最大文件）、`JOB_KEY_EXISTS`（`error.existing_run_id` 是原任务 ID，`data` 返回原任务视图）、`JOB_KEY_NOT_FOUND`、`OUTPUT_MISSING`、`RUN_CLEANED`、`RUN_NOT_FOUND`、`QUERY_PARTIAL`、`WAIT_TIMEOUT`、`CHECK_PARTIAL`、`EXEC_FAILED`。
- **跳过云端自动关机（退出码 1）。** 原因可为 `QUEUE_NOT_IDLE`、`QUEUE_STATUS_UNAVAILABLE`、`MACHINE_NOT_IDLE` 或 `SHUTDOWN_UNVERIFIED`。`run` 和单任务 `wait` 查看 `data.auto_stop`，多任务 `wait` 查看 `data.auto_stops[]`。`status` 为 `skipped` 时，`error` 说明原因，任务和拉取结果仍可使用。
- **云资源（退出码 1）：** `NO_STOCK`、`NO_MATCH`、`PRICE_UNVERIFIABLE`、`CLOUD_AUTH_REQUIRED`、`AUTH_CHALLENGE_REQUIRED`、`CLOUD_ACCOUNT_RESTRICTED`、`CLOUD_QUOTA_EXCEEDED`、`CLOUD_TOO_MANY_INSTANCES`、`CLOUD_PRECONDITION_FAILED`、`CLOUD_QUOTA_PROJECT_DENIED`、`CLONE_FAILED`、`CLONE_SOURCE_NOT_STOPPED`、`UNSUPPORTED_CAPABILITY`。
- **未确认变更（退出码 3）：** `SUBMISSION_UNKNOWN`、`STOP_UNCONFIRMED`、`EXEC_UNCONFIRMED`、`CLEAN_UNCONFIRMED`、`CLOUD_UNCONFIRMED`、`QUEUE_*_UNCONFIRMED`。请先查询或对账原 ID，不要自动重放。被待处理云收据阻塞时，可用 `error.blocking_request_id` 查找该收据。

## 读取参数元数据与错误位置

```bash
loaf help run --json
```

`data.help` 与终端帮助文本一致，包含分组展示的 cloud 子命令。结构化字段包括 `command`、`arguments`、`flags`（`name`、`type`、`description`、`required`、`repeatable`、`variadic`、`list_format`、`default`、`configurable`、`config_key`、`group`、`enum`、`requires`、`conflicts_with`、`exactly_one_of`、`applicable_when`）、`commands` 与 `examples`（以 `loaf` 开头的 argv 数组）。

输入错误包含可选 `error.reason`、`error.argument`、`error.help_command`（argv）、`error.location`（`file`、`field`、1-based `line`／`column`）及 `error.issues[]`（汇总多处本地缺漏的 `argument`／`reason`）。`VERSION_MISMATCH` 附带 `expected_version` 与 `actual_version`。

## 保持建议 `next_actions` argv 的含义

可选 `next_actions[]` 条目包含 `kind`、`command`（以 `loaf` 开头的 argv 数组）和 `requires_confirmation`。请直接把 `command` 当作 argv 执行，不要按空格拆分展示文本；附加 `--json` 等 Loaf 选项时放在 `--` 之前。建议永不包含凭据、私有环境变量或 `--yes`，且 `requires_confirmation: false` 不代表自动授予付费或破坏性操作权限。

常见示例：
- 若本地别名默认直跑，成功的 `queue enable` 会建议 `set_queue_default`，并标记 `requires_confirmation: true`。执行建议会影响本地所有使用该别名的项目。
- `run`／单任务 `status`：排队中建议 `wait`，运行中建议 `status` + `logs -f`，成功建议 `pull`，失败／停止／`lost` 建议 `logs`，直跑的准备记录建议 `status ID --local`（动作类型为 `status`）。任务键重复或提交结果未确认时建议查询原任务 `status ID`。已清理任务不建议数据操作。
- 若本次返回 `NOT_SUBMITTED`，直跑不附加后续命令。队列模式提供 `cancel_preparation`（`loaf stop ID`，`requires_confirmation: true`），可在原项目放弃这条准备记录。
- 已结束且符合条件的云任务可建议需要明确确认的 `stop_instance`。
- 普通实例 `cloud start` 遇到 `NO_STOCK` 优先建议 `wait_gpu`。按别名开机时还会建议 `start_no_gpu`（`["loaf","cloud","start","<id>","--no-gpu"]`）与（对已绑定云别名）`clone_replace`（`["loaf","cloud","acquire","<alias>","--clone-from","<alias>","--replace"]`）。
- `cloud acquire` 就绪超时：返回 `resume_binding`（`["loaf","cloud","bind","--request","<request-id>"]`），不会建议重新购买。

## 不解析提示文字也能跟进云操作

云响应可选增加 `context`（`operation`、`account`、`product`、`target`、`mode`、`stage`、`request_id`、`instance_id`）。

默认 `--json` 不输出进度。在 `cloud acquire|start|stop|bind` 上加 `--progress=json --json` 可向 **stderr** 输出带版本的 NDJSON 进度事件（`schema_version: 1`、`type: "progress"`、`operation`、`stage` 以及 `request_id`、`instance`、`observation`、`plan`、`poll_count`、`allocation_attempts`、`probe_attempts`、`elapsed_ms`、`next_check_at`、`failure_kind`、`failure_reason`、`code`）。最终结果始终以 **stdout** 的单个封包为准。

`cloud start` 等卡阶段的进度包含 `stage: "waiting_gpu"`、`required_gpus` 和可选 `idle_gpus`。`--wait` 从开机受理后开始计时。

## 逐行消费 NDJSON

| 命令 | NDJSON `data` |
| --- | --- |
| `logs ID -f --json` | `type: "chunk"`／`"end"`／`"error"`，任务 `View` 在 `run`，有界日志块在 `run.log`（`text`、`offset`、`truncated`） |
| `exec --json -- PROGRAM` | 分块含 `type`、`stream`（`stdout`／`stderr`）、`offset`、`encoding`（`utf-8`／`base64`）、`data`；终结 `end`／`error` 含 `target` 与退出结果（执行前报错仅返回 `type: "error"`） |
| `cloud search --watch 10m --json` | `change` 携带 `observation`，无变化时输出 `heartbeat`，最后以含末次观察的 `end` 或 `error` 结束 |

每一行使用相同的带版本封包。早期错误可能成为唯一输出行；未收到 `end` 即 EOF 不能证明任务结束，请调用 `loaf status ID` 核实。`ssh` 与 `forward` 拒绝 `--json`。

日志块上限 256 KiB，`offset` 按源字节计数。`exec` 分块上限 32 KiB，独立追踪 stdout／stderr 字节偏移；标明 `base64` 时按原字节解码。

## 完整结果示例

以下虚构 ID、路径与构建版本用于说明公开任务结果，并由契约测试直接校验：

- [实验成功](../examples/succeeded.json)：操作退出码 0。
- [实验失败但查询成功](../examples/training-failed.json)：操作退出码 0，训练退出码 7。
- [已接管但查询失败](../examples/accepted-unreachable.json)：操作退出码 1，保留原 ID。
- [部分历史查询失败](../examples/partial-history.json)：操作退出码 1，保留全部行。
- [结果已确认但本地保存失败](../examples/state-error.json)：操作退出码 2，保留已确认结果。
