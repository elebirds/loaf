# 配置项目与个人默认值

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/configuration.md)

## 项目配置（`loaf.toml`）

项目按最近的 `loaf.toml`、Git 工作树根目录、当前目录的顺序自动识别，无须 `init`。`loaf.toml` 本身始终从源码上传中排除。

```toml
shared_dirs = [".venv", "data"]

[run]
command = "python3 train.py"
setup = "conda activate ml"
max_runtime = "2h"

[run.env]
EXPERIMENT_NAME = "baseline"

[sync]
mode = "mirror"                # 改为 update 可保留远端已删除或被排除的旧文件
respect_gitignore = true
max_file_size = "50MiB"        # 单文件大文件护栏（默认 50MiB）
max_total_size = "200MiB"      # 总上传体积护栏（默认 200MiB）
exclude = ["scratch/", "!weights/small.pt"]

[outputs]
paths = ["outputs", "checkpoints"]

```

### 目标选择与远端目录

每个项目执行一次 `loaf machine use NAME` 记住机器，或用 `--target NAME` 临时指定。Loaf 在机器的 `remote_base` 下自动为各项目分配目录。用 `loaf machine add NAME --ssh HOST --remote-dir '~/projects'` 指定机器的存储根目录。项目配置无需填写机器和路径。

### 持久 `shared_dirs` 与 `[run]`

- 在 `loaf.toml` 顶层设置 `shared_dirs`，只填写顶层目录名称（如 `[".venv", "data"]`）。产物路径不能等于或位于共享目录内，默认的 `outputs` 也适用。每次任务的 `runs/<run-id>/work/<dir>` 都链接到同一个实时目录 `<project>/shared/<dir>`，它不属于工作快照。并发运行时应只读；源码上传默认排除这些目录。
- 顶层 `shared_dirs` 与 `[run]` 下的 `command`、`setup`、`env` **仅属于项目配置**，不从用户全局配置继承。
- `[run] setup` 在 `bash` 中运行（若存在 `conda.sh` 会自动加载）并通过 `exec "$@"` 衔接主命令，因此 `conda activate`、`export` 和 `cd` 均可延续生效。`setup` 及加载的脚本不接收任务的位置参数，`loaf run --` 后的字面参数只传给主命令。

## 用户配置（`config.toml`）与状态库

`~/.config/loaf/config.toml` 保存机器别名、语言、个人排除规则、运行限时、通知设置、云账号和资源模板。

```toml
format_version = 1
language = "zh-Hans"

[sync]
exclude = ["scratch/"]

[run]
max_runtime = "12h"

[notify]`）以及云资源配置（`[cloud]`、`[resources.<profile>]`）。

```toml
format_version = 1
language = "zh-Hans"

[sync]
mode = "mirror"
respect_gitignore = true
exclude = ["scratch/"]

[run]

[logs]
tail = 100

[stop]
grace = "10s"

[status]
limit = 20

[exec]
cwd = ""

[notify]
webhook = "https://hooks.example/loaf"
bearer_env = "LOAF_HOOK_TOKEN"
```

### 本地与远端 SQLite 存储

- **本地状态库：** 正式 `1.x` 构建使用 `~/.local/state/loaf/stable-v1/state.db`，开发版与 RC 使用 `~/.local/state/loaf/state-v4/state.db`；`XDG_CONFIG_HOME` 与 `XDG_STATE_HOME` 可覆盖根目录。本地 SQLite 采用 **schema 6**，共 **5 张表**（`meta`、`projects`、`runs`、`job_keys`、`cloud_requests`），并在单次 CLI 进程内复用连接。凭据单独保存在所选 keyring 或私有 `credentials/` 目录中。
- **原生 Windows：** 默认使用 `%APPDATA%\loaf\config.toml` 与 `%LOCALAPPDATA%\loaf\<series>\state.db`（`stable-v1` 或 `state-v4`）；XDG 覆盖仍优先并在其下追加 `loaf`。配置、状态、凭据与锁使用私有 Windows ACL，权限不安全时明确拒绝。WSL 状态与凭据独立保存在 Linux 主目录中。`LOAF_MSYS2_ROOT` 指定配套传输工具目录，详见[安装说明](installation.md)。
- **远端项目状态库：** `<远端项目>/.loaf-control-v3/state.sqlite3` 采用 **schema 5**，共 **3 张表**（`ownership`、`sync_state`、`runs`）。源码缓存（`cache/`）、持久共享目录（`shared/`）、独立工作副本（`runs/<id>/work`）、日志和产物均为普通文件。
- **远端机器队列库：** 正式 `1.x` 使用 `~/.local/share/loaf/queue-stable-v1/state.sqlite3`，开发版与 RC 使用 `~/.local/share/loaf/queue-v2/state.sqlite3`。两者均为 **schema 4**，共 **2 张表**（`queue_owner`、`queue_requests`），保存 GPU 槽位分配（`slot_index`、`gpu_ids`）与 `--idle-shutdown` 策略。

所有 SQLite 数据库均记录正式／开发兼容系列，遇到其他系列或未知 schema 时直接拒绝而不转换；统一采用私有权限、WAL 模式（含 `SQLITE_FCNTL_PERSIST_WAL`）、`synchronous=FULL` 与有界锁超时。兼容承诺自 `v1.0.0` 正式版开始，详见[升级说明](upgrading.md)。

## 显式覆盖与离线预览

- 个人和项目的 `sync.exclude` 依次追加，最后追加 `--exclude`。敏感文件始终排除。`--checksum` 和 `--allow-large` 仅对本次传输生效。
- 项目可覆盖个人 `run.max_runtime`，本次可传 `--max-runtime`，最长 168 小时，`0s` 清除上限。
- 只有用户配置保存 `[notify]`。用 `--webhook` 指定其他地址时，不会转发原地址的凭据。
- 等待、日志行数、历史条数、停止宽限、下载和前台工作目录均由本次调用决定。按完整 ID 操作使用原任务绑定，项目文件丢失或损坏也能继续。

```bash
loaf run --dry-run --json -- python3 train.py
loaf sync --dry-run --mode update
loaf sync --respect-gitignore=false --exclude 'scratch/' --exclude '!small.pt' --json
```

帮助输出中的 `default` 为内置默认值，而非已解析的项目配置。复制计划时请保留显式 `0s`、`0`、`false` 和有效空值；省略参数会重新继承配置。云资源 CSV 列表（`--gpu-model`、`--pool`、`--region`）替换低优先级列表，而 `sync.exclude` 追加。运行预览仅列出环境变量**名称**，不暴露私密值。
