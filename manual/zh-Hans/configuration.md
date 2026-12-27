# 项目文件与个人设置

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/configuration.md)

直接指定命令就可以运行，无需配置文件。Loaf 从当前目录向上找最近的 `loaf.toml`，找不到就用 Git 工作树根目录，再找不到就用当前目录。这个根目录决定同步范围、历史、共享文件和任务键的作用域。另一份检出会分配独立的远端项目目录。

## 设置写在哪里

| 位置 | 适用内容 |
| --- | --- |
| 项目 `loaf.toml` | 启动命令、环境变量、共享目录、产物路径和源码选择规则。这个文件本身留在本机 |
| 个人 `config.toml` | 机器别名、语言、通知、云账号和消费上限。`machine use` 为项目选中的机器保存在本地状态库 |
| 两个文件都支持 | 运行时限、同步排除规则和命名[资源模板](cloud.md)。各项的合并规则不同 |
| 仅本次命令 | 等待、日志行数、停止宽限期、下载目录、`run --push`、`exec --cwd`、`--workdir-of` 以及 `--allow-large` 等传输选项 |

帮助显示内置默认值。要看当前项目实际采用的设置，在项目目录运行 `loaf run --dry-run --json`。项目没有默认命令时，在末尾加 `-- python3 train.py`。

## 项目配置

按需选用以下段落。这个例子让 `loaf run` 默认执行 `bash train.sh`，并在多次运行间复用环境和数据集。

```toml
shared_dirs = [".venv", "data"]

[run]
command = "bash train.sh"
max_runtime = "2h"

[run.env]
MODE = "baseline"

[outputs]
paths = ["outputs", "checkpoints"]

[sync]
respect_gitignore = true
exclude = ["scratch/", "!weights/small.pt"]
max_file_size = "50MiB"
max_total_size = "200MiB"
```

- `run.command` 由 `/bin/sh -c` 执行。`--` 后显式给出的程序会替代默认命令。`-e KEY=VALUE` 覆盖 `run.env`，同名键以最后一次为准，`-e KEY=` 设为空值。
- 未显式设置 PATH 时，`run` 会将已有的项目 `.venv/bin` 放在最前面。默认设置 `PYTHONUNBUFFERED=1`，并为未设置对应变量的 uv、pip、Hugging Face 和 Torch 提供可复用的缓存目录。
- `shared_dirs` 只填远端项目根目录下的目录名。`.loaf` 由 Loaf 保留。推送源码会跳过共享目录。任务启动时会创建缺失的目录，工作副本通过链接使用同一份实时数据。其他任务使用期间应保持只读。产物路径与共享目录分开，只声明本次运行会生成的路径。

如果在调试目录用共享虚拟环境执行过 `pip install -e .`，任务可能会导入调试目录里的代码。需要隔离时，检查模块的 `__file__`，或改为安装 wheel 包。

工具不在 PATH 中时，使用绝对路径或在项目脚本里准备环境。例如，远端能直接找到 `conda` 时，用 `loaf run -- conda run -n ml python train.py` 复用已有环境。

`UV_CACHE_DIR`、`PIP_CACHE_DIR`、`HF_HOME` 和 `TORCH_HOME` 默认使用远端各项目共同父目录下的 `.cache/`。该目录需归当前 SSH 用户所有且可安全写入，否则使用同一父目录下的 `.loaf/<项目名>/.cache/`。已有设置优先。

## 选择要传的文件

```bash
loaf push --dry-run
loaf run --dry-run --json
```

`run` 和[推送源码](guide.md#在远端调试项目)使用相同的选取规则。用 `push --dry-run` 看文件清单。运行预览汇总文件数量、命令、目标和环境变量名称，离线时无法核实远端队列设置。

### 文件为什么没传过去

运行 `loaf push --dry-run --json`，在 `data.excluded` 中查找文件或被排除的上级目录，查看 `reason` 和 `rule`。

- Git 项目默认选择已跟踪文件和未被 Git 忽略的未跟踪文件，跳过子模块。Loaf 的例外规则无法恢复被 Git 排除的文件。
- Loaf 默认跳过环境、缓存、`node_modules/` 和 `*.pt`、`*.pth`、`*.ckpt`、`*.safetensors` 等权重文件。示例中的 `!weights/small.pt` 让这一个文件不受权重排除规则限制。
- 源码同步会跳过声明的产物、共享目录、默认下载目录 `loaf-results/` 和私有状态。若在项目内自定义下载目录，例如从项目根目录使用 `--into ./results`，请在 `[sync].exclude` 中加入 `"results/"`。
- 即使 Git 已跟踪，`.git`、`.loaf`、`loaf.toml`、`.env`、`.env.*`、`.ssh/`、常见 SSH 私钥文件名、`*.pem` 和 `*.key` 也会排除。文件内容中的秘密信息仍需自行检查。

默认上限为单文件 50 MiB、总计 200 MiB。`--allow-large` 只对本次传输放宽体积限制。

`run` 和推送源码的 `push` 默认按内容比较，同一秒内的等长修改也会同步。加 `--checksum=false` 可在传输时改用较快的大小和修改时间比较。上传数据的 `push ./data data` 和 `pull` 默认用后者，可加 `--checksum` 按内容比较。

### 共享数据只传一次

按上例在 `shared_dirs` 中声明 `data`，把 `train.csv` 放在项目的 `data/` 下。源码同步会跳过这个目录。显式上传会发送目录内容，不套用源码排除规则，上传前先检查有没有私密文件。

```bash
loaf push ./data data --dry-run
loaf push ./data data
loaf run -- python3 train.py --input data/train.csv
```

数据集超出体积上限时，给两条 `push` 命令都加上 `--allow-large`。单独上传文件时保留文件名。上传可能覆盖同名文件，会保留其他文件。等上传完成后再提交读取它的任务，后续运行可直接复用这份远端数据。

## 个人配置

用 `loaf machine use lab` 为当前项目选机器。个人偏好放在 `~/.config/loaf/config.toml`。平台路径见[安装](installation.md)，账号和资源模板见[云资源](cloud.md)。

```toml
format_version = 1
language = "zh-Hans"

[sync]
exclude = ["scratch/"]

[run]
max_runtime = "12h"
```

排除规则先应用个人设置，再追加项目设置。运行时限依次优先采用命令行、项目、个人配置。`0s` 取消限制，最长 `168h`。显式的零、false 和允许的空值都算有效设置。`--lang` 优先于 `LOAF_LANG` 和配置文件。[通知](async.md)只在个人文件里配置。
