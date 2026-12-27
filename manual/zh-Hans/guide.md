# 在 Linux 机器上运行项目

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/guide.md)

## 连接一次

先确认能在终端通过 SSH 登录。进入想运行的项目目录，给连接起个名字，再选中这台机器。

```bash
loaf machine add lab --ssh lab-gpu
loaf machine use lab
loaf check
```

`--ssh` 也可以接带引号的命令，如 `'ssh -p 2222 user@host'`。添加机器时用 `--remote-dir '~/projects'` 指定存储根目录。本地所有项目都能使用已保存的机器，各自记住默认选择。临时切换时加 `--target lab`。

`loaf check` 报告系统、工具、CPU、内存、可用磁盘空间和每张显卡的读数，能获取进程数时也会列出。它还会查找常见安装目录，检测到的工具在 `exec` 或 `run` 中可能需要用绝对路径调用。加 `--runner` 可校验并按需安装内置程序。普通提交会自动处理这些步骤。需要租卡时看[云资源](cloud.md)。

可用 `loaf machine add -i` 交互填写，也可粘贴带密钥文件路径、端口、跳板机或 `-F` 配置文件的 SSH 命令。用 `loaf machine show lab` 核对保存的地址。需要更新别名时，重新执行 `machine add` 并加 `--replace`。

## 在编辑器中连接远端机器

要在原生 `ssh`、`scp`、VS Code Remote SSH 或 Cursor 中使用已保存的机器，先预览配置，确认后再导出。

```bash
loaf machine ssh-config
loaf machine ssh-config --write
```

第二条命令写入 `~/.ssh/config.d/loaf`，并在 `~/.ssh/config` 中加入 Include。在编辑器中选择对应别名即可。以 AutoDL 别名 `gpu` 为例，可以先在终端试一下 `ssh gpu`。Loaf 通过 SSH 代理解析实例当前的地址和端口。原生客户端仍需使用与已授权公钥匹配的私钥。

`loaf machine remove lab` 移除别名和受管配置块，保留原有任务和远端文件。

## 在远端调试项目

平时在本地开发。需要在机器上直接查看或修改代码时，从本地项目目录执行以下命令。

```bash
loaf push
loaf exec -- ls
loaf ssh
```

在编辑器中打开 `push` 打印的目录。以存储根目录 `~/projects` 为例，[选中的本地文件](configuration.md)保留原有结构，放在 `~/projects/vision-17bc1a2d3e4f/`。数据库、缓存、日志和任务副本单独放在 `~/projects/.loaf/vision-17bc1a2d3e4f/`。

首次成功推送源码后，从这个本地项目执行 `loaf ssh` 和 `loaf exec` 会默认进入这台机器上的调试目录。只提交过任务或上传过数据时，仍从远端主目录开始。无法核验或进入已推送的目录时，Loaf 会[在执行前报错](troubleshooting.md)。用 `loaf exec --cwd '' -- pwd` 可显式指定主目录。原生 SSH 和编辑器的默认目录不变。

**无论是否加 `--push`，`run` 都会把选中的本地源码复制到独立目录里运行。** 只在远端编辑器里新建的辅助脚本不会进入副本。

| 命令 | 对调试目录的影响 |
| --- | --- |
| `loaf run -- python3 train.py` | 保留远端源码修改 |
| `loaf run --push -- python3 train.py` | 复用同一次上传，在启动或入队前额外刷新一次 |
| `loaf push` | 只刷新文件，不提交任务 |

`loaf push --dry-run` 只在本地列出选中的文件，看不到远端修改。首次推送源码后，可以在同一本地项目根目录对比改过的文件。

```bash
loaf exec -- diff -u train.py - < train.py
```

这会把本地文件送给远端的 `diff`，两边都不会写入。`diff` 返回 1 表示文件有差异。`-` 行来自远端，`+` 行来自本地。

刷新会覆盖同名文件。如果只在远端删掉 `train.py`，下次推送仍选中它时会恢复。如果只在本地删掉它，远端文件会保留。再次推送前，用 Git 或 `scp` 保存需要的远端改动。刷新失败会阻止提交，部分文件可能已经更新。刷新成功后若提交失败，已更新的文件会保留。

推送源码会跳过[共享目录](configuration.md)。用 `loaf push ./data data` 单独上传已声明的数据，按需在远端准备环境。任务启动时，Loaf 会创建缺失的已声明目录，并将它们链接到工作副本。

## 查机器还是跑本地代码

| 想做什么 | 命令 | 会发生什么 |
| --- | --- | --- |
| 查远端工具 | `loaf exec -- nvidia-smi` | 前台执行，跳过同步、任务记录与排队 |
| 打开终端 | `loaf ssh` | 进入原生 SSH 会话 |
| 访问远端服务 | `loaf forward 6006 --local-port 16006` | 前台保持本地回环端口转发 |
| 派发后离开 | `loaf run -- python3 train.py` | 同步本地项目，生成独立副本，确认接收后返回 ID |
| 当场看结果 | `loaf run --wait -- python3 test.py` | 等到排队和执行结束 |
| 顺便取回文件 | `loaf run --pull -- python3 train.py` | 自动等待，成功后下载 |

用 `exec --cwd DIR` 选择远端目录。`exec` 和 `run` 都从非交互 SSH 的 PATH 开始，`run` 再应用[项目环境](configuration.md)。把环境准备写在入口脚本里，用 `loaf run -- bash train.sh` 就能运行刚改过的本地脚本。

第一次提交需要传输内置程序和项目文件，后续只更新远端缓存。每次运行都有独立副本，再次提交不会改写旧任务的代码。同一项目并发提交会等待前一次同步和复制完成。要让多个项目轮流使用机器，启用[机器队列](async.md)。

### 在脚本中获取任务 ID

```bash
id=$(loaf run -q -- python3 train.py) && loaf wait "$id" --json
```

后台提交时，`-q`（`--quiet`）会在队列或运行器确认接收后，只向标准输出写一行任务 ID。进度写入标准错误。提交失败时标准输出为空，已知 ID 和恢复提示写入标准错误。重试前先查原 ID。需要结构化错误信息时用 `run --json`。`-q` 不能与 `--json`、`--wait`、`--pull` 或 `--dry-run` 同用。

### 试跑随包示例

进入源码或发行包的 [examples/script](../../examples/script) 目录。这里的 `loaf.toml` 默认用 `EXPERIMENT_NAME=baseline` 运行 `train.sh`。下面的命令只为这次运行改名，下载后可以在 `outputs/experiment.txt` 中看到 `trial`。

```bash
loaf run --target lab --pull -e EXPERIMENT_NAME=trial
```

远端有 PyTorch 和 CUDA 时，进入 [examples/torch](../../examples/torch) 目录，用自动生成的数据训练一个小模型。将第二条命令中的 `ID` 换成返回的任务 ID。本地验证脚本只用 Python 标准库，就能检查下载的模型能否复现远端预测。

```bash
loaf run --target lab --pull
python3 verify.py loaf-results/ID
```

## 跟进一个任务

记下 `run` 返回的完整 ID。共用同一本地状态库时，`status ID`、`logs`、`wait`、`path`、`pull`、`stop`、`clean` 都能在任意目录按 ID 跟进，机器别名改绑也不会改变原任务的位置。开关机另见[按任务 ID 开关原机](cloud.md#按任务-id-开关原机)。

```bash
loaf status
loaf status ID
loaf logs ID -f
loaf wait ID --timeout 30m --pull
```

- `status` 按时间倒序列出本项目的本地历史。可按 `--target` 筛选，`--limit` 默认 20，范围 1–1000。`status ID --local` 离线显示原目录、绑定和预定的远端工作目录，不检查文件是否存在。
- `status ID` 和普通的 `wait ID` 复用已确认的终态。要向机器复查，用 `status ID --refresh`。日志和文件仍需联网读取。
- `logs ID` 默认取末尾 100 行，可用 `-n 30` 缩短。中断跟踪或等待不会停掉任务。
- `wait` 默认一直等。设置 `--timeout` 后若超时，或中途断线，用原 ID 续等。要限制远端实际运行时间，用 `run --max-runtime 2h`。
- 可用 `run --job-key baseline` 防止在同一项目内重复提交，用 `status --job-key baseline` 找回 ID。提交失败时看[故障恢复](troubleshooting.md)。

远端日志文件达到 256 MiB 时轮转，只保留上一份。需要长期留存的训练指标请写进 `outputs/`。本地保存的失败结果缺少日志尾部时，趁机器仍可访问，执行 `loaf status ID --refresh` 重新获取。

## 进入任务工作目录

从任意本地项目出发，用任务 ID 查看配置文件的前几行，或打开交互终端。

```bash
loaf exec --workdir-of ID -- head -n 8 train.yaml
loaf ssh --workdir-of ID
```

两个命令都会在原机器上核验任务，进入**可写的原任务工作目录**。它们不同步源码、不排队，使用当前 SSH 环境。要确认训练时的解释器和环境设置，请查阅日志。写入可能改变排障现场、影响正在运行的程序或改动共享数据。请等排障结束再清理任务。

运行器接手任务后才能进入。仍在排队、核验失败或目录缺失时，命令会直接退出，不会切到其他机器或目录。`--workdir-of` 与 `--target`、`--cwd` 互斥。

`loaf pull ID --path train.py --checksum` 只读取该任务的工作副本。用 `--workdir-of ID` 进入后改过脚本，可以这样取回，在 `loaf-results/ID/` 下核对并手动合入本地。普通 `loaf ssh` 进入调试目录后的修改，请用 Git 或 `scp` 带回。

**`run --on-run ID` 会把当前本地项目上传到原机器的新目录**。它需要核验原任务记录，但不依赖旧工作目录。用 `loaf clean` 清理任务后，`--on-run` 和 `--workdir-of` 都会失效。

## 跨项目复用远端文件

`loaf path ID outputs/best.pt` 通过 SSH 在原机器上检查任务和文件，只输出绝对路径，不下载文件。传入相对于任务工作目录的文件路径，符号链接必须指向该目录内的普通文件。运行中的文件可能仍在写入。要使用训练完成的模型，先用 `wait ID` 核实结果，等所有读取任务结束后再清理原任务。

训练成功后，切换到评测项目，把下面的 `ID` 换成训练任务 ID。

```bash
model=$(loaf path ID outputs/best.pt) &&
    loaf run --on-run ID -- python3 evaluate.py --model "$model"
```

`--on-run ID` 仅本次选用原机器，别名改绑也不会跟着切换。Loaf 会在同步前核实原机器上的任务记录。评测任务使用新 ID，沿用当前项目的文件、环境配置、任务键作用域和输出规则，并按机器当前的队列设置运行。项目默认机器保持不变。`--target` 和 `--on-run` 只能选一个。原任务清理后无法再用它验证绑定。

## 下载、停止或删除

```bash
loaf pull ID
loaf pull ID --path outputs/metrics.csv --path checkpoints
loaf stop ID --grace 30s
loaf clean ID --dry-run
```

`pull` 按提交时保存的路径下载，默认将 `outputs/` 放到原项目的 `loaf-results/ID/`。原项目已移动时可用 `--into DIR` 更换父目录，相对路径从调用处计算，仍按 ID 分开存放。自定义目录请放在源码树外，或[从源码同步中排除](configuration.md)。

重复传 `--path` 选择工作副本内的具体路径。软链接的目标必须在副本内。框架生成的 `latest` 等绝对链接只要解析后仍在副本内就能下载，特殊文件会被拒绝。若内容可能变化而大小和修改时间不变，加 `--checksum`。

出现 `OUTPUT_MISSING` 时，已下载的文件会保留。先核对 `downloaded_paths` 和 `missing_paths`，再单独重试下载。文件名可以包含逗号或空格，例如 `loaf pull ID --path 'outputs/a,b.csv' --path 'outputs/seed 1.pt'`。Loaf 不展开通配符。

`stop` 取消等待中的任务，或终止核验过的进程组。宽限期默认 10 秒，可设为 0 秒至 5 分钟，到期后可能强制结束剩余进程。机器保持开机。

核对预览后再执行 `loaf clean ID -i`。它会永久删除该任务在远端的工作副本、日志和产物，保留调试目录、共享数据、缓存和本地下载。只有远端确认后才会标记为已清理。主机不可达时，参见[故障恢复](troubleshooting.md)。

用 `loaf clean ID_A ID_B --dry-run --json` 可以一次预览多个任务。逐项核对 `path` 和 `eligible`。清理未启动的准备记录或已取消的排队任务时，Loaf 还会阻止迟到的启动请求。自动化程序仅在这些具体 ID 的删除已获授权时使用 `-y`。

## 准确构造参数

```bash
loaf run -e MODE=trial --json -- python3 train.py --label 'seed 1' --json
loaf exec -- /bin/sh -c 'printf "%s\n" "$HOME"'
loaf help run --json
```

第一个 `--json` 属于 Loaf。`--` 后的参数全部原样交给远端程序，包括第二个 `--json` 和带引号的空字符串。需要变量展开或管道时显式调用 shell。`-e` 和 `--path` 可重复传入，GPU 列表和云资源筛选支持 CSV。时长带单位，如 `30m`。

直接运行 `loaf` 或 `loaf cloud` 会显示离线帮助。`-i` 仅允许当前命令在终端提问，不代表已授权。`loaf queue` 等查询仍会在返回结果后退出。编写脚本时查阅 [JSON 约定](json.md)。
