# 运行并取回实验

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [队列与 Webhook](async.md) · [English](../en/guide.md)

## 使用同一套命令

直接运行实验，人与 Coding Agent 共用同一套命令：

```bash
loaf run --wait 30m --pull -- python3 train.py
loaf status
loaf logs -f
loaf pull
```

加 `--json` 获取结构化结果，用 `loaf help <命令> --json` 查看参数元数据。`-i`／`--interactive` 仅为适合交互的命令开启轻量化行内提示（`loaf cloud acquire -i`、`loaf machine add -i`、登录与删除确认）；普通查询即使带 `-i` 也保持有限查询，裸 `loaf` 与 `loaf cloud` 显示离线帮助。`--json` 永不交互且不可与 `-i` 合用。

## 配置科研机器

在项目目录中执行：

```bash
# 注册 SSH Host 别名或直接粘贴平台 SSH 命令
loaf machine add lab --ssh lab-gpu
loaf machine add autodl --ssh "ssh -p 12345 root@example.com"
loaf machine use lab

# 检查连通性和可用算力资源
loaf check
```

支持跳板机（`-J`）、密钥、端口与 `-F` 配置文件（更新已有别名加 `--replace`，或用 `loaf machine add -i` 补齐输入）。通过 `loaf machine list`、`loaf machine show lab`、`loaf machine set lab --run-mode direct|queue` 和 `loaf machine remove lab` 管理本地配置。移除别名时会从已有的 `~/.ssh/config.d/loaf` 移除对应 `Host` 块，已保存任务与远端文件不变。

### 导出原生 OpenSSH 配置（`ssh-config`）

一键打通原生 `ssh`、`scp`、VS Code Remote 与 Cursor：

```bash
loaf machine ssh-config           # 预览生成的 OpenSSH 配置块
loaf machine ssh-config --write   # 写入 ~/.ssh/config.d/loaf 并在 ~/.ssh/config 加入 Include
```

静态目标生成标准 `Host`/`HostName`/`User`/`Port`/`IdentityFile` 配置；云目标生成 `ProxyCommand "<loaf>" __ssh-proxy <alias>`，让终端和 IDE 动态解析实例地址和端口。[绑定 AutoDL 实例](cloud.md)时还会尝试授权本机默认公钥，供原生客户端登录。

### 健康检查、Runner 部署与多目标诊断

```bash
loaf check --json
loaf check --runner
loaf check --targets lab-a,lab-b --timeout 20s --trace --report /tmp/loaf-diagnostic.json --json
```

- `loaf check` 对每台机器执行一次 SSH 探测，检查平台和工具，并报告 CPU、内存、磁盘和逐卡 GPU 数据。AutoDL 数据盘可写时显示其状态，能读取 GPU 计算进程数时一并显示。所有读数位于 [JSON](json.md) 的 `report` 中。
- `--runner` 校验内置 Linux Runner，必要时才部署。不加此选项的 `check` 不安装 Runner。
- `--targets` 并发检查 1–32 个别名（批量模式最多 4 并发）。
- `--report` 原子写入脱敏 `0600` 白名单诊断报告（不含别名、地址、路径、命令与凭据）。

需要新租或克隆 AutoDL GPU？见[显式使用 AutoDL 资源](cloud.md)。

## 运行实验

```bash
loaf run --tag sweep --job-key lr-1e-4 -e MODE=pilot --wait 30m --pull --json -- python3 train.py --lr 1e-4
```

`loaf run` 自动完成前置检查、校验缓存的 Linux helper、按护栏同步工作代码、在项目锁下使用 CoW（`FICLONE`）创建独立工作副本、挂载 `shared_dirs`，并启动事件驱动的后台 Supervisor，无需事先 `init`、`check` 或 `sync`。

`loaf run` 核心参数：
- `--name` / `--tag`（可重复）：不可变本地标签，用于筛选和批量等待（`loaf wait --tag sweep`）。
- `--job-key <key>`：项目级幂等键；重复提交返回 `JOB_KEY_EXISTS` 和 `error.existing_run_id`，不会再次启动。用 `loaf status --job-key KEY --json` 直接查询原任务。
- `-e KEY=VALUE`／`--env KEY=VALUE`：在 `--` 之前重复传入，为本次任务设置环境变量。同名键以最后一次为准，覆盖 `[run.env]`；`-e KEY=` 可设为空值。Loaf 预览只显示变量名，不会把值写进结果或日志；请避免任务自己打印这些值。
- `--queue` / `--direct`：单次强制走队列或直连（覆盖 `loaf machine set <alias> --run-mode`）。
- `run --pull` 在任务成功后自动下载产物并返回 `data.pull`。通过 `--wait` 或 `[run] wait` 设置大于 0s、最多 24h 的等待时长，`--dry-run` 也会检查这一条件。在 `run` 和 `wait` 中使用 `--into DIR` 时须同时指定 `--pull`。
- `--max-runtime <时长>`：限制直连或排队任务的远端执行时长（默认 `0s`，不限；上限 `168h`）。与 `--wait` 不同，运行超限时 Supervisor 会停止任务，返回 `status: "stopped"`、`reason: "MAX_RUNTIME_EXCEEDED"`。可用 `[run] max_runtime` 设置默认值。
- `--allow-large`：本次放行默认 50 MiB／单文件与 200 MiB 总量同步护栏。
- `--shutdown-after 6h` 或 `--shutdown-at 2030-01-02T23:00:00+08:00` 在直连任务启动前设置 AutoDL 普通按量实例的整机关机时间。到点即关机，可能中断任务与下载。详见[关机方式](async.md)。
- `--auto-stop`：授权在直连任务成功、失败或达到 `--max-runtime` 后停机。队列任务拒绝此参数，请改用 `queue enable --idle-shutdown` 或 `wait --auto-stop`，详见[关机规则](async.md)。
- `--webhook <url>`：单次覆盖 `[notify] webhook` 接收终态通知。
- `--dry-run`：完全离线预览生效计划、选中文件、环境变量**名称**及逐字段来源。

### 提交失败后的处理

保留任务 ID。若 `loaf run` 在同步阶段返回 `NOT_SUBMITTED`，本次没有发送启动或入队请求。修正问题后可以提交新任务。已占用的 `--job-key` 仍绑定原 ID，重新提交时请使用新键。

遇到 `PROJECT_MISMATCH` 时，保留另一项目的远端目录。移除当前项目 `loaf.toml` 顶层的 `remote_dir` 可自动分配独立目录。如果原本就没设置，请显式指定一个独立的空目录。队列模式下，如需放弃已登记的准备记录，获得授权后在原项目执行 `loaf stop ID`。

若 `submission` 为 `uncertain`，用 `loaf status ID --json` 查询原任务，不要重提。仅凭超时、查询失败或本地的 `preparing` 记录，无法判断任务是否启动。

### 持久环境、`setup` 串联与自动 PATH

在项目 `loaf.toml` 中按需配置：

```toml
shared_dirs = [".venv", "data"]

[run]
command = "python3 train.py"
setup = "conda activate ml"
wait = "30s"
max_runtime = "2h"

[run.env]
EXPERIMENT_NAME = "baseline"
```

- **持久 `shared_dirs`：** 只填写顶层目录名，不得与 `outputs.paths` 重叠。每个共享目录在远端 `<remote-project>/shared/<dir>` 创建，并以相对软链挂载到任务的 `runs/<run-id>/work/<dir>`，让 `.venv`、`data/` 等不必重复上传或拷贝。并发任务访问的是同一个实时目录，运行期间应只读。
- **统一 `setup` 串联：** 配置 `[run] setup` 时，Loaf 使用 `bash`（无则回退 `/bin/sh`）自动加载已存在的 `conda.sh`，以 `set -e` 执行 `setup`，再通过 `exec "$@"` 衔接主命令。`conda activate`、`export`、`cd` 延续到训练进程，但 `setup` 及其加载的脚本不会收到任务的位置参数；`loaf run --` 后的字面 argv 仅传给主命令。
- **默认 PATH 与共享缓存：** 除非用 `[run.env]` 或 `-e` 显式覆盖，Loaf 自动将已存在的 `<project>/shared/.venv/bin`、`~/.local/bin`、Conda（`/root/miniconda3/bin`、`/opt/conda/bin`、`~/miniconda3/bin`、`~/anaconda3/bin`）与 `/usr/local/cuda/bin` 前置到 `PATH`，默认注入 `PYTHONUNBUFFERED=1`。`UV_CACHE_DIR`、`PIP_CACHE_DIR`、`HF_HOME`、`TORCH_HOME` 默认位于远端项目父目录的 `.cache/`（须由当前用户拥有且可写）；父目录不适合共享时改用 `<remote-project>/shared/.cache/`。

### 上传一次，供多次运行使用

在 `loaf.toml` 声明 `shared_dirs = ["data"]` 后，先把数据集上传到目标机器，再启动使用它的任务：

```bash
loaf upload ./prepared-dataset data --dry-run
loaf upload ./prepared-dataset data
loaf run -- python3 train.py --input data/train.csv
```

`upload <本地路径> <共享目录>` 按文件名复制单个文件，或将目录的**内容**合并到已声明的共享目录。匹配的文件按需更新，其他文件不会被删除。沿用同步大小限制（可用 `--allow-large` 放行），支持 `--checksum`；`--dry-run` 仅读取并校验本地选择，不连 SSH、不写入。请在读取这些共享文件的任务启动前完成上传。

可试用 [CPU 示例](../../examples/cpu/)、[准备命令示例](../../examples/setup/) 或 [PyTorch GPU 示例](../../examples/torch/)。Coding Agent 用 [loaf](../../skills/loaf/SKILL.md) 提交和取回任务；需要管理 AutoDL 实例时再使用 [loaf-cloud](../../skills/loaf-cloud/SKILL.md)。

## 观察状态、日志与批量等待

```bash
loaf status                                 # 最近任务（已终态走本地缓存）
loaf status <run-id> --json                 # 查询一次
loaf wait <run-id> --timeout 5m --json      # 最多等待五分钟
loaf status --refresh --json                # 强制远端复查已终态任务
loaf status --local --tag sweep --json      # 离线查看本地保存事实
loaf status --job-key lr-1e-4 --json        # 一次查询获得原 ID 和任务状态
loaf status <run-id> --local --json         # 离线查看绑定与版本信息
loaf logs <run-id> -n 100                   # 读取有界日志尾部（默认 100 行，≤ 256 KiB）
loaf logs <run-id> -f                       # 实时追踪日志（--json 输出 NDJSON）
loaf wait --tag sweep --pull --json         # 等待整批标签任务并自动拉回产物
loaf wait r_A r_B --fail-fast --json        # 首次确认失败时结束等待
```

使用同一本地状态库时，在任何目录都能用完整 ID 执行 `status ID`、`status ID --local`、`logs ID`（含 `-f`）和 `wait ID`。用 `status ID --local` 可离线找回原项目根目录。跨目录下载需要显式指定父目录，用 `pull ID --into DIR` 或 `wait ID --pull --into DIR`。这两种命令和单纯的 `wait` 都能一次接收多个项目的 ID。

列表、任务键、标签、最近任务、默认下载位置、`stop`、`clean` 和关机（含 `wait --auto-stop`）仍限定在原项目。只有任务键时，在原项目执行 `status --job-key KEY`，加 `--local` 可离线查询。

- **终态本地缓存与批量 RPC：** `loaf status` 对已确认终态任务（`succeeded`、`failed`、`stopped`、`lost`、`cleaned`）直接返回本地缓存，不再连已销毁的旧云机；同机活跃任务合并为单次 `status-batch` RPC 查询。需要远端复查时加 `--refresh`。
- **失败日志：** `failed` 或 `lost` 的任务结果最多附带末尾 60 行（32 KiB）。有 `log.text` 时读取该字段（例如有限的 `run --wait --json`），否则读取 `log_tail`。更多日志用 `loaf logs`。
- **主机重启自愈（`lost`）：** 远端宿主机重启（`boot_id` 变化）时，活跃记录自动收敛为终态 `status: "lost"`、`reason: "HOST_REBOOTED"` 并自动释放队列槽位。
- **日志体积保护：** 远端 Supervisor 将 `output.log` 上限控制在 256 MiB（单次轮转为 `output.log.prev`），防止 `tqdm` 写爆系统盘。
- **筛选历史：** `loaf status` 支持 `--status`、`--name`、`--tag`（可重复，全匹配）、`--target`、`--since`、`--until`（RFC3339）与 `--limit`（默认 20，范围 1–1000）。
- **批量 `wait`：** 冻结显式 ID 或标签匹配集（1–1000 条），贯穿排队与执行等待至 `--timeout`（默认 `30m`，上限 `24h`）。`--fail-fast` 在首次确认 `failed` 或 `lost` 时返回当前批次（`data.failed_fast`），其他任务继续运行。可用 `--pull [--into dir]` 拉回成功产物。单任务直接读 `data.status` 和 `data.timed_out`，多个任务读 `data.runs[]`。取消 `wait` 或 `logs -f` 不会停止远端任务。

## 前台机器操作、交互 SSH 与端口转发

```bash
loaf exec -- nvidia-smi
loaf exec --cwd /root/autodl-tmp -- ls -la
loaf ssh
loaf forward 6006 --local-port 16006
```

- `loaf exec` 复用与 `run` 一致的增强 `PATH`（直接命中 `python`、`uv`、Conda 和 `nvidia-smi`），不同步代码也不创建任务 ID。`exec --json` 流式输出 32 KiB NDJSON 分块；SSH 255 或取消返回 `EXEC_UNCONFIRMED`（退出码 3）。
- `loaf ssh` 打开原生交互终端；云目标自动通过内存 askpass 免密直连。
- `loaf forward <远端端口> [--local-port <本地端口>]` 建立独立前台回环隧道，退出即关闭隧道且不影响后台任务。`ssh` 和 `forward` 拒绝 `--json`。

## 停止任务或取消排队

```bash
loaf stop                    # 当前项目最近一次提交／排队的任务
loaf stop <run-id> --grace 30s --json
loaf stop r_A r_B --json
loaf stop --tag sweep --json
```

可指定多个任务 ID，或重复传 `--tag` 匹配当前项目中带有全部给定标签的任务。批量停止会先固定任务集合，再逐个报告结果：
- 若任务仍在排队尚未派发，原子取消排队请求（`status: "stopped"`、`reason: "QUEUE_CANCELED"`）。
- 若任务已在运行，通过 `SIGUSR1` 立即唤醒事件驱动 Supervisor，向子进程组发 `SIGTERM`，等待 `--grace`（默认 `10s`，0s–5m）后必要时升级 `SIGKILL`。
- 若 Supervisor 已退出，但同一次开机的子进程组仍存活，状态是 `unknown / SUPERVISOR_LOST_CHILD_ALIVE`，队列槽位仍保留。用 `stop <run-id>` 校验进程组归属并终止它；确认退出后记为 `stopped / USER_STOPPED` 并释放槽位。
- 丢失确认返回 `STOP_UNCONFIRMED`（退出码 3）；请查询原 `run_id`。

## 浏览与取回实验输出

```bash
loaf outputs <run-id> --depth 2 --limit 200 --json
loaf pull <run-id> --json
loaf pull <run-id> --path outputs --path checkpoints --into ./export
loaf pull r_A r_B --json
loaf pull r_A r_B --into ./comparison --concurrency 2 --json
```

- 默认拉取 `outputs/` 或提交时冻结的 `[outputs] paths`。一个或多个任务都下载到项目下的 `loaf-results/<run-id>`。`[pull] base_dir` 的相对路径以项目根目录为准，`--into DIR` 的相对路径以当前目录为准。`pull`、`run --pull` 和 `wait --pull` 都将每个任务写入各自的 `DIR/<run-id>`。
- `pull --into DIR` 下载当前项目最近一次任务。单任务读 `data.destination`，多个 ID 读 `data.runs[].result.destination`。只有多个 ID 才可指定 `--concurrency`。
- 每条命令只读一次下载偏好。等待期间修改 `loaf.toml`，下次调用才生效。下载前仍会检查目标路径安全性。
- **输出中的软链：** `outputs` 与 `pull` 均允许软链（包括 PyTorch Lightning／Hydra／WandB 常见的绝对路径 `latest` 软链），只要 `filepath.EvalSymlinks` 规范目标严格位于 `runs/<run-id>/work` 内部；越界软链和特殊文件仍被拒绝。
- 默认按大小与修改时间增量同步（`--checksum` 按需开启）。缺失路径时，单任务返回 `OUTPUT_MISSING`，批量下载返回 `PULL_PARTIAL` 并在对应行说明错误。两者都以 1 退出，保留已下载成功的路径。

## 回收任务数据（`clean`）

```bash
loaf clean <run-id> --dry-run --json
loaf clean <run-id> -i
loaf clean <run-id> -y --json
loaf clean <run-id> --force -y --json
```

`loaf clean` 要求显式提供 Run ID 并明确授权（`-y` 或 `-i` 确认），统一处理所有任务清理场景：
- **已终态任务**（`succeeded`、`failed`、`stopped`、`lost`）：核验无存活 Supervisor（`owner.lock`、`boot_id`、`uid`），记录清理收据，仅删除 `runs/<run-id>/`。
- **未启动准备任务与已取消排队任务：** 原子写入持久 `no_start_at` 围栏防止迟到请求启动，再删除 `runs/<run-id>/` 准备数据。
- **机器已销毁或失联（`--force`）：** 无法访问远端时可在本地记录强制清理，保留此前已核实的终态、退出码和原因。

清理绝不触碰 `cache/`、`shared/`、其他任务或本地 `loaf-results/` 下载目录。同一次开机的任务进程组仍存活时，`clean --force` 也返回 `CLEAN_BUSY`；先停止任务。

## 同步工作代码

```bash
loaf sync --dry-run
loaf sync --allow-large
```

`sync` 通过原生 rsync 将工作区同步到 `<remote_dir>/cache/`，默认使用快速大小／时间戳比对（`-rlpt`，传 `--checksum` 显式开启内容校验）。首次同步要求目录新建或为空，后续核验项目 ID。在 Unix／macOS／WSL2 上，静态与云目标均共享命令级私有 OpenSSH ControlMaster。

### 大文件护栏与排除规则

- **大文件护栏（`SYNC_TOO_LARGE`）：** 默认拦截超过 **50 MiB** 的单文件或总计超过 **200 MiB** 的选中源码，并在错误详情中列出前 5 个最大文件。可在 `[sync]` 调整 `max_file_size`／`max_total_size`、添加排除规则、将大资产移入 `shared_dirs`，或单次传 `--allow-large`。
- **Git 与子模块：** Git 项目沿用原生 Git 跟踪与 `.gitignore` 规则；Git submodule 自动跳过并记录在 `excluded` 中。
- **始终排除的敏感与控制文件：** `.git`、`loaf.toml`、`.env`、`.env.*`、`.ssh/`、`id_rsa`、`id_dsa`、`id_ecdsa`、`id_ed25519`、`*.pem`、`*.key` 始终排除，不可反选。
- **可反选的默认规则（`!pattern`）：** `.venv/`、`venv/`、`__pycache__/`、缓存目录、`node_modules/`、`*.pt`、`*.pth`、`*.ckpt`、`*.safetensors`、`loaf-results/`、输出目录与 `shared_dirs` 默认排除。可在 `sync.exclude` 中用 `!pattern` 重新包含非敏感文件（如 `exclude = ["!weights/small.pt"]`）。

## 准确构造参数

```bash
loaf run -- python3 train.py --label 'seed 1' --rate -1 --json
loaf pull ID --path 'outputs/a,b.csv' --path 'outputs/seed 1.pt'
loaf status --tag ablation --tag seed1
loaf sync --dry-run --respect-gitignore=false
loaf run --wait 0s -- python3 train.py
```

`run --` 或 `exec --` 之后的 `--json` 属于远端程序，不属于 Loaf。带引号的空字符串保留为空 argv 元素。`--path`、`--tag`、`--status`、`--exclude` 接收字面值并可重复传入（`--path` 不做通配符展开）。`check --targets`、`queue enable --gpus` 以及云命令的 `--gpu-model`、`--pool`、`--region` 支持 CSV 与重复选项；`--region=` 显式清空已配置地区。

布尔显式覆盖使用 `--checksum=false` 或 `--respect-gitignore=false`。省略会继承低优先级配置，而显式 `false`、`0`、`0s` 和允许的空字符串会覆盖它们。时长必须带单位（`10s`、`30m`），内存下限使用 `GiB`，算力价格上限使用人民币十进制字符串。

需要在 `exec` 中使用 Shell 语法时，显式调用 Shell：

```bash
loaf exec -- /bin/sh -c 'printf "%s\n" "$HOME"'
```

执行 `next_actions[].command` 时请直接将其作为 argv 数组调用，不要按空格切分，并把 `--json` 等 Loaf 选项放在 `--` 之前。
