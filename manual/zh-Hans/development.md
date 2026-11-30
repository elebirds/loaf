# 构建与开发 Loaf

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/development.md)

## 架构

Loaf 是单模块（`go.mod`）的模块化单体，由两个可执行文件组成，无需常驻守护进程或 API 服务：

```text
loaf: Kong 命令声明 → 命令适配器 / 行内 huh 提示 / 渲染
                   → client.Projects / Machines / Queues / Resources
                   → run / cloud / queue / webhook / sync
                   → OpenSSH / rsync / AutoDL / SQLite 状态 / 凭据
                                 │
loaf-runner: 短生命周期控制请求 ← SSH / rsync（ControlMaster + Runner 缓存）
          → cache/ + shared/ + runs/<id>/work（FICLONE CoW）
          → 事件驱动 Supervisor（进程组 + SIGUSR1 + 运行时限）
          → 按需 Coordinator（SIGUSR1 + coordinator.pid + GPU 槽位）
          → 项目 SQLite（.loaf-control-v3）+ 机器队列 SQLite（按发行系列）
```

人与 Agent 共用同一套 CLI 工作流。仅 GPU 租用（`loaf cloud acquire -i`）提供聚焦的 4 步 `huh` 行内交互；登录、添加机器与破坏性操作使用单步行内提示。没有全屏向导、仪表盘或跨命令菜单。配置是命令级快照；云资源工作流仅在显式保存配置后刷新自身视图。

### 模块职责与依赖方向

- `cmd/loaf` 装配具体依赖和进程取消（含 `machine ssh-config` 使用的隐藏 `__ssh-proxy` 入口）。`internal/cli` 将声明参数转为强类型请求，负责有限结果、NDJSON、stderr 进度和原生流；`internal/cli/prompt` 提供行内 `huh` 与纯文本输入，JSON 不交互。`command_display.go` 仅将可公开的 argv 按 POSIX Shell 规则引用以供展示，遇到控制字符则报错，不在运行时解析命令语法或展开 Shell 语法。程序应直接使用 JSON 中的 argv 数组。
- `internal/client` 负责完整本地业务用例：**Projects** 负责任务规划、提交、观察、停止、拉取、清理及共享目录上传；**Machines** 管理别名、运行模式、`ssh-config`、健康检查与前台操作；**Queues** 协调可选单机队列；**Resources** 处理 AutoDL 目录查询、抢卡、克隆、绑定、电源、释放与认证。
- `internal/run` 拥有执行语义、`ResolveExecution`（命令、`setup`、`env`、`shared_dirs`、输出）、本地终态缓存历史以及统一停止／清理。`internal/cloud` 拥有资源条件、`--pool` 优先级池、生命周期意图和 Provider 能力。`internal/queue` 定义准入和派发契约；`internal/webhook` 发送无状态终态 JSON HTTP POST；`internal/sync` 负责文件选择、`!pattern` 反选与大文件护栏（`SYNC_TOO_LARGE`）。通过消费方拥有的接口隔离真实副作用。
- `internal/ssh`、`internal/autodl` 与 `internal/credentials` 实现外部边界。Unix／macOS／WSL2 为静态与云目标均启用命令级私有 OpenSSH ControlMaster、进程内 Runner 校验缓存，以及云目标 `loaf ssh` 内存 askpass。
- `internal/task` 维护冻结任务定位、标签与 `--job-key` 校验。`internal/config` 负责 TOML 读取、项目发现与偏好合并。`internal/state/db`、`internal/state/local`、`internal/state/receipts`、`internal/state/remote` 和 `internal/state/queue` 直接使用 `database/sql` 与 `modernc.org/sqlite`，不引入 ORM。
- `internal/remote` 管理 Linux 目录、`FICLONE` CoW 快照、`shared_dirs` 挂载、统一 `bash` + `exec "$@"` 执行、事件驱动 Supervisor、按需 GPU Coordinator、`status-batch`、`machine-health`、输出校验（含 `work` 内部绝对软链）以及统一停止／清理，不依赖 CLI、本地配置或云账号。`cmd/loaf-runner` 分发控制请求、Supervisor 和 Coordinator。

### 部署或复用 Linux Runner

`scripts/build.sh` 构建 Linux amd64 和 arm64 Runner，将其压缩成 `internal/bundle/assets/loaf-runner-linux-*.gz` 并嵌入 CLI。首次部署经 SSH 传输 gzip 流，校验解压后的大小，再原子发布到远端按版本命名的路径并校验身份。只有远端明确返回缺少 `gzip` 时，才改传未压缩的二进制。

目标已部署匹配版本时，`run`、队列准备、`sync` 与 `upload` 通过 `loaf-probe-3` 在一次 SSH 往返内完成前置检查和 Runner 精确版本校验，直接复用已校验的路径，无需单独探测部署。rsync、启动和健康查询各自独立。

### 提交、状态 Schema 与清理

客户端在同步前先以 `preparing` 保存 Run ID 与冻结绑定；源码写入 `cache/` 并在项目锁内生成独立 CoW 工作副本（`runs/<id>/work`），在 `copyWork` 前提交 `sync_state` 完成状态。发出启动或入队请求前保存 `uncertain`，确认后分别记为 `submitted` 或 `queued`。未启动的准备记录不进入历史和标签等待；丢失响应时查询原 ID，不重放请求。

v1.0 SQLite 布局：
- **本地数据库**（`stable-v1/state.db` 或 `state-v4/state.db`）：**schema 5**，5 张表（`meta`、`projects`、`runs`、`job_keys`、`cloud_requests`），单次 CLI 生命周期复用连接池。
- **远端项目数据库**（`.loaf-control-v3/state.sqlite3`）：**schema 5**，3 张表（`ownership`、`sync_state`、`runs`）。
- **远端机器队列库**（`~/.local/share/loaf` 下）：正式 `1.x` 用 `queue-stable-v1/state.sqlite3`，开发版与 RC 用 `queue-v2/state.sqlite3`。**schema 3**，2 张表（`queue_owner`、`queue_requests`），启用 `FileControlPersistWAL`。

SQL 事务只覆盖短元信息更新，绝不跨越 SSH、HTTP、文件拷贝或进程生命周期。`internal/state/queue.Store.Reserve` 在一次 SQLite 事务内计算空位、按 FIFO 取出待派发请求（`ORDER BY sequence, id LIMIT ?`）、分配 GPU 槽位并保存占位；Coordinator 在提交后才启动任务。

同步、Supervisor 生命周期与数据删除由 OS 锁保护。`Clean` 核验归属，并确认不存在活着的 Supervisor 或同一次开机的任务进程组；随后记录清理墓碑或 `no_start_at` 围栏并擦除私密请求体，最后通过 `os.OpenRoot` 仅删除 `runs/<id>`。

### 正式版兼容边界

从正式 `v1.0.0` 起，更新的正式 `1.x` 客户端通过受支持的 wire、记录和数据库格式管理较早正式 `1.x` 工作。先校验格式再判定版本兼容，保留原始版本与冻结绑定，不热替换运行中的 Supervisor。开发版、`0.x` 与 RC 状态不导入、不迁移，详见[升级说明](upgrading.md)。

## 产品边界

保持直接执行的简洁：`loaf run` 一步完成检查、Runner 部署、同步、快照与提交。行内提示与命令行参数调用同一套强类型工作流。可选 FIFO 队列、`--auto-stop`、`--idle-shutdown` 与无状态 Webhook 不代表引入实验重试、抢占、DAG、多节点调度或中心化控制服务。

## 开发

```bash
go run ./scripts/format.go    # 四空格 Go 格式化（禁止单独使用 gofmt）
go tool depguard ./...        # 包依赖边界检查（depguard.toml）
bash scripts/check.sh         # 格式、依赖、单测、vet、race、govulncheck 与 diff 检查
bash scripts/build.sh         # 唯一完整构建入口（内嵌 gzip 压缩的 Linux Runner）
bash scripts/integration.sh   # 隔离 Docker SSH / Linux / 凭据集成测试
bash scripts/integration.sh -run TestProjectRunWaitSetupAndRecovery
LOAF_V1_COMPAT=1 bash scripts/integration.sh  # 包含正式 v1 升级兼容验收
```

修改 `internal/cli/schema.go` 命令声明或帮助文案后，重新生成并校验双语命令参考：

```bash
LOAF_UPDATE_MANUAL=1 go test ./internal/cli -run TestCommandReferenceAndExamples
go test ./internal/cli -run 'TestCommandReferenceAndExamples|TestPublicDocumentationLinks|TestPublicJSONContractExamples'
```

集成测试在隔离 Docker SSH 容器中使用临时密钥与 CPU 脚本，覆盖真实 OpenSSH、rsync、`shared_dirs`、`setup` 参数隔离、`FICLONE`、大文件护栏、跨项目 FIFO 与 GPU 槽位分配、孤儿进程组停止、运行超限、`boot_id` 恢复、共享上传与 `run -e`、`wait --pull` 与 `--fail-fast`、`stop --tag`、原生 SSH 配置、健康摘要，以及 gzip 部署和 Runner 复用。AutoDL 流程使用模拟 Provider。

维护者通过显式推送 `vX.Y.Z` 或预发布标签触发发布流程：CI 运行全部检查与 SSH 集成测试、执行 `scripts/build.sh`、签署来源证明并创建 GitHub Release。
