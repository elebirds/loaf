# 恢复同一次操作

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/troubleshooting.md)

## 连接前先修正本地输入

```bash
loaf help machine add --json
loaf help run --json
```

通过 `error.argument` 与 `error.reason` 定位输入问题；存在 `error.issues` 时可一次修正全部列出的本地缺漏。`error.help_command` 是对应帮助页的 argv 数组，不会重放失败的变更操作。无关配置错误不影响 `help`／`version`，查看语法无需登录、读取凭据或联网。

不加 `-i` 时即使在 PTY 中也不会弹出交互提示；请在命令行或配置中补齐参数，或显式加 `-i`。有效空值、零和 `false` 不同于省略：`--wait 0s` 表示不等待，而 `status --limit 0` 属于越界错误。输入错误不包含参数值或配置片段。

## 常见 v1.0 错误与恢复路径

| 错误码 / 状态 | 含义与下一步 |
| --- | --- |
| `SYNC_TOO_LARGE` | 选中源码超出同步体积护栏（默认单文件 50 MiB 或总计 200 MiB）。查看错误信息列出的前 5 个最大文件，在 `loaf.toml` 的 `[sync] exclude` 中排除大文件、将数据集／虚拟环境移至 `shared_dirs`，或单次传 `--allow-large` 放行。 |
| `status: "lost"`, `reason: "HOST_REBOOTED"` | 任务运行期间远端主机重启（`boot_id` 变化）。Loaf 已自动将其收敛为终态 `lost`、释放队列槽位并附带最多 60 行 `log_tail`。可用 `loaf logs` 排查或用 `loaf clean <id> -y` 清理。 |
| `JOB_KEY_EXISTS` | 该 `--job-key` 已在当前项目中被占用。用 `error.existing_run_id` 执行 `loaf status ID --json`。只知道任务键时，执行 `loaf status --job-key KEY --json`。 |
| `SUBMISSION_UNKNOWN` / `STOP_UNCONFIRMED` / `CLEAN_UNCONFIRMED`（退出码 3） | SSH 确认丢失。切勿重开替代任务；查询同一个 `run_id`（`loaf status <id> --json`），或使用同一个显式 ID 重试 `clean`。 |
| 历史中的旧云机已停机或销毁 | `loaf status` 对已确认终态任务直接读取本地缓存、不连旧机（需远端复查时加 `--refresh`）。若需清理机器已永久消失的僵死记录，执行 `loaf clean <id> --force -y`。 |
| 克隆容器后出现 `QUEUE_IDENTITY_MISMATCH` | 执行 `loaf queue reset --target <alias>`（或重新 `loaf queue enable`）重绑新容器指纹并释放旧占位。 |
| `loaf cloud start <alias>` 返回 `NO_STOCK` | 按返回的 `next_actions` 选择：`loaf cloud start <alias> --no-gpu -y` 低价无卡开机救数据，或 `loaf cloud acquire <alias> --clone-from <alias> --replace --release-source -y` 原位克隆换卡。 |
| `CLOUD_UNCONFIRMED`（退出码 3） | 付费或开关机／释放请求确认丢失。先在平台控制台核实，再查看 `loaf cloud requests <request-id>` 并用 `loaf cloud reconcile` 对账后才能再次租用。 |

## 诊断连接，避免重放操作

```bash
loaf check --trace --json
loaf pull <任务ID> --trace --json
```

`--trace` 为有限 JSON 结果增加有界 `trace` 对象，提供阶段耗时、连接解析、私有 ControlMaster 建立数、重连和只读重试计数；普通模式下输出到 stderr。该收集需显式开启，不记录命令、端点、请求体、密码、Token 或环境变量值。

耗时可能嵌套，不应直接相加。在 Unix、macOS 和 WSL2 上，Loaf 为**静态与云目标**均使用命令级私有 ControlMaster 复用连接，并在单次 CLI 进程内按目标缓存 Runner 校验结果；明细最多记录 512 条（超出标记 `truncated: true`，计数仍完整）。`check --trace` 保持远端只读，除非额外指定 `--runner`。持续流（`logs -f`）、前台 `exec`、`ssh`、`forward` 与 `cloud search --watch` 不支持 `--trace`。

### 原生 Windows 与 WSL

原生 Windows 上 `masters_established` 恒为 0，这是独立连接策略的正常表现。工具缺失或混用时，请在同一 MSYS2 安装中安装 `openssh` 和 `rsync`，并将 `LOAF_MSYS2_ROOT` 指向根目录（如 `C:\msys64`）而非 `usr\bin`。SSH 配置路径使用正斜杠，含空格路径加引号，并保持主机密钥校验。

下载返回 `UNSAFE_PATH` 时，通常由 Windows 保留名称、末尾空格／句点、大小写冲突、重解析点或不支持的软链引起；请调整产物命名或在 WSL Linux 文件系统中使用。状态和凭据请放在本地 NTFS 并保持私有 ACL；修正权限时保留被拒绝的状态库。WSL 独立使用 Linux 主目录下的状态与凭据。

## 判读连接失败证据

连接失败会提供稳定的 `error.stage`（`cloud_connection`、`ssh_connect`、`runner_verify`、`sync`、`launch`、`observe`、`pull`）及脱敏分类：

- **未知主机密钥：** Provider 连接在原调用中默认使用 `accept-new` 接受新密钥；静态目标沿用原有 OpenSSH 策略，需首次确认时运行 `loaf ssh --target lab`。
- **主机密钥变化：** 先核实变更原因，Loaf 不会自动删除 `known_hosts` 中的旧记录。
- **认证或配置问题：** 用 `loaf machine show lab` 核对目标，检查 SSH 用户、密钥／agent 或配置，切勿公开原始 SSH 诊断。
- **超时或断线：** 可重新运行 `loaf check` 收集新证据；若前台 `exec` 返回 `EXEC_UNCONFIRMED`（退出码 3），需先核实远端效果再决定是否重试。

需要对外分享诊断信息时，导出白名单化的 `loaf check --report <path>` 文件；普通 `check --json` 包含工具路径与实时健康信息。

有限只读探测、状态／日志查询、输出检查与下载在识别到临时传输故障后最多追加一次重试；认证、主机密钥、配置和路径错误不重试。实时 `logs -f` 在断线后不自动重启，请用 `loaf status <id>` 确认状态或用 `loaf logs <id>` 重新读取日志尾部。源码同步、Runner 上传、提交、停止、清理与前台命令绝不自动重放。

若发现源码文件缺失，执行 `loaf sync --dry-run` 检查 Git、默认规则和 `sync.exclude`（注意 `!pattern` 可反选非敏感默认规则，而 `loaf.toml` 与凭据类文件始终排除）。命令执行失败时直接查看 `data.log_tail` 或 `loaf logs <id>`。
