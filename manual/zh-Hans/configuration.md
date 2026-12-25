# 项目文件与个人设置

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/configuration.md)

直接指定命令就可以运行，无需配置文件。Loaf 从当前目录向上找最近的 `loaf.toml`，找不到就用 Git 工作树根目录，再找不到就用当前目录。这个根目录决定同步范围、历史、共享文件和任务键的作用域。另一份检出会分配独立的远端项目目录。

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
- 未显式设置 PATH 时，`run` 会将已有的项目 `shared/.venv/bin` 放在最前面。默认设置 `PYTHONUNBUFFERED=1`，并为未设置对应变量的 uv、pip、Hugging Face 和 Torch 提供可复用的缓存目录。
- `shared_dirs` 只填顶层目录名。每个工作副本都链接到同一份实时数据。其他任务使用期间应保持只读。产物路径与共享目录分开，只声明本次运行会生成的路径。

## 选择要传的文件

```bash
loaf sync --dry-run
loaf upload ./prepared-data data --dry-run
loaf upload ./prepared-data data
loaf run --dry-run --json
```

`sync` 将选中的文件镜像到项目缓存，`run` 会自动完成这一步。用 `sync --dry-run` 看文件清单。运行预览汇总文件数量、命令、目标和环境变量名称，离线时无法核实远端队列设置。

Git 项目默认遵循跟踪和忽略规则。通常跳过子模块、环境、下载结果和常见大文件。用 `!pattern` 重新纳入普通排除项。`.git`、`loaf.toml`、`.env`、`*.key` 等控制文件和敏感文件始终排除。仍需检查自己写入文件的秘密信息。

示例中的单文件 50 MiB、总计 200 MiB 是默认上限。`--allow-large` 只对本次传输放宽体积限制。需要按内容比较时加 `--checksum`，默认比较大小和修改时间。`upload` 把文件或目录内容合并到已声明的共享目录，保留其他文件。上传结束后再提交读取这些文件的任务。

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
