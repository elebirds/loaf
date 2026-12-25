# 配置项目与个人默认值

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/configuration.md)

## 项目配置（`loaf.toml`）

项目按最近的 `loaf.toml`、Git 工作树根目录、当前目录的顺序自动识别，无须 `init`。`loaf.toml` 本身始终从源码上传中排除。

```toml
target = "gpu"
remote_dir = "/root/autodl-tmp/loaf/projects/my-research"
shared_dirs = [".venv", "data"]

[run]
command = "python3 train.py"
setup = "conda activate ml"
wait = "30s"
max_runtime = "2h"

[run.env]
EXPERIMENT_NAME = "baseline"

[sync]
mode = "mirror"                # 改为 update 可保留远端已删除或被排除的旧文件
respect_gitignore = true
checksum = false
max_file_size = "50MiB"        # 单文件大文件护栏（默认 50MiB）
max_total_size = "200MiB"      # 总上传体积护栏（默认 200MiB）
exclude = ["scratch/", "!weights/small.pt"]

[outputs]
paths = ["outputs", "checkpoints"]

[pull]
base_dir = "loaf-results"
checksum = false

[notify]
webhook = "https://hooks.example/loaf"
# bearer_env 仅允许写在用户 config.toml 中，禁止写在共享的 loaf.toml 中
```

### 目标选择与远端目录

目标解析顺序为 `--target`、当前项目的 `loaf machine use` 设置、`loaf.toml` 中的 `target`。个人选择不会改写 `loaf.toml`。未设置 `remote_dir` 时，每个项目自动获得稳定 ID，并存放在目标的 `remote_base` 下（默认为 `~/.local/share/loaf/projects`；在 `/root/autodl-tmp` 可写的 AutoDL 实例上首次绑定时自动探测设为 `/root/autodl-tmp/loaf/projects`）。可通过 `loaf machine add ... --remote-dir '~/projects'` 自定义基目录。

`--target` 仅对本次调用生效；`loaf machine use NAME` 保存当前项目的个人默认机器，两者都不修改 `loaf.toml`。

### 持久 `shared_dirs` 与 `[run]`

- 在 `loaf.toml` 顶层设置 `shared_dirs`，只填写顶层目录名称（如 `[".venv", "data"]`）。产物路径不能等于或位于共享目录内，默认的 `outputs` 也适用。每次任务的 `runs/<run-id>/work/<dir>` 都链接到同一个实时目录 `<project>/shared/<dir>`，它不属于工作快照。并发运行时应只读；源码上传默认排除这些目录。
- 顶层 `shared_dirs` 与 `[run]` 下的 `command`、`setup`、`env` **仅属于项目配置**，不从用户全局配置继承。
- `[run] setup` 在 `bash` 中运行（若存在 `conda.sh` 会自动加载）并通过 `exec "$@"` 衔接主命令，因此 `conda activate`、`export` 和 `cd` 均可延续生效。`setup` 及加载的脚本不接收任务的位置参数，`loaf run --` 后的字面参数只传给主命令。

## 用户配置（`config.toml`）与状态库

用户配置位于 `~/.config/loaf/config.toml`（`format_version = 1`），保存机器别名（`[targets.<alias>]`）、目标运行模式（`[run_modes]`，由 `loaf machine set` 管理）、个人默认偏好（`[sync]`、`[run]` 的 `wait` 和 `max_runtime`、`[status]`、`[logs]`、`[stop]`、`[pull]`、`[exec]`、`[notify]`）以及云资源配置（`[cloud]`、`[resources.<profile>]`）。

```toml
format_version = 1
language = "zh-Hans"

[sync]
mode = "mirror"
respect_gitignore = true
exclude = ["scratch/"]

[run]
wait = "10s"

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
- **远端机器队列库：** 正式 `1.x` 使用 `~/.local/share/loaf/queue-stable-v1/state.sqlite3`，开发版与 RC 使用 `~/.local/share/loaf/queue-v2/state.sqlite3`。两者均为 **schema 3**，共 **2 张表**（`queue_owner`、`queue_requests`），保存 GPU 槽位分配（`slot_index`、`gpu_ids`）与 `--idle-shutdown` 策略。

所有 SQLite 数据库均记录正式／开发兼容系列，遇到其他系列或未知 schema 时直接拒绝而不转换；统一采用私有权限、WAL 模式（含 `SQLITE_FCNTL_PERSIST_WAL`）、`synchronous=FULL` 与有界锁超时。兼容承诺自 `v1.0.0` 正式版开始，详见[升级说明](upgrading.md)。

## 优先级、显式覆盖与离线预览

按完整 ID 查看状态或单纯等待时，Loaf 直接使用提交时的绑定。按 ID 读取日志或用 `--into` 下载时，`logs.tail` 和 `pull.checksum` 取自各自原项目根目录。原项目的 `loaf.toml` 已不存在时，沿用用户设置和内置默认值。`--into` 的相对路径以调用目录为准。

所有偏好统一遵循 **显式命令行参数 → 项目 `loaf.toml` → 用户 `config.toml` → 内置默认**，标量逐项独立继承：

- `[run] wait`：默认 `"0s"`（0s–24h），仅作用于 `loaf run`。等待已提交的任务用 `loaf wait ID --timeout 5m`。
- `[run] max_runtime`：限制远端执行时长，默认 `"0s"`（不限），上限 `"168h"`。`loaf run --max-runtime` 可覆盖；显式设为 `0s` 可取消继承的上限。排队和 `--wait` 不计入该时长。
- `[logs] tail`：默认 `100`（0–10000）；显式 `0` 表示不读取初始行。
- `[stop] grace`：默认 `"10s"`（0s–5m）；`0s` 允许立即升级为 `SIGKILL`。
- `[status] limit`：默认 `20`（1–1000）；显式 `0` 为越界错误。
- `[exec] cwd`：默认 `""`（远端用户主目录）；显式空字符串可覆盖较低优先级的目录设置。
- `[pull] base_dir` / `checksum`：默认 `"loaf-results"` 与 `false`。
- `[sync]`：默认 `mode = "mirror"`、`respect_gitignore = true`、`checksum = false`、`max_file_size = "50MiB"`、`max_total_size = "200MiB"`、`allow_large = false`。`exclude` 跨层追加，支持 `!pattern` 反选非敏感默认规则（如 `!weights/small.pt`）；敏感与控制文件（`.git`、`loaf.toml`、`.env*`、`.ssh/`、私钥、`*.pem`、`*.key`）始终排除，不可反选。`respect_gitignore = false` 仅关闭 Git 忽略规则，不关闭 Loaf 自身保护规则。
- `[notify]`：`webhook` 与 `allow_insecure_http = false` 可在用户 `config.toml` 或项目 `loaf.toml` 中设置；`bearer_env` **仅允许写在用户配置**（`~/.config/loaf/config.toml`）中，`loaf.toml` 中配置 `bearer_env` 会被拒绝，以防不可信仓库窃取本机环境变量。覆盖接收地址时不会沿用其他端点的 `bearer_env`。`wait` 不发送通知。
- `[run_modes]`：由 `loaf machine set <alias> --run-mode direct|queue` 配置，可用 `loaf run --queue` 或 `--direct` 单次覆盖。

提交前可用 `loaf run --dry-run --json` 离线查看逐字段生效值与来源：

```bash
loaf run --dry-run --json -- python3 train.py
loaf sync --dry-run --mode update
loaf sync --respect-gitignore=false --exclude 'scratch/' --exclude '!small.pt' --json
```

帮助输出中的 `default` 为内置默认值，而非已解析的项目配置。复制计划时请保留显式 `0s`、`0`、`false` 和有效空值；省略参数会重新继承配置。云资源 CSV 列表（`--gpu-model`、`--pool`、`--region`）替换低优先级列表，而 `sync.exclude` 追加。运行预览仅列出环境变量**名称**，不暴露私密值。
