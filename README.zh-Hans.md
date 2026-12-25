# Loaf

**Code here. Run anywhere.**

[![CI](https://github.com/elebirds/loaf/actions/workflows/ci.yml/badge.svg)](https://github.com/elebirds/loaf/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/elebirds/loaf?include_prereleases)](https://github.com/elebirds/loaf/releases)
[![MIT License](https://img.shields.io/github/license/elebirds/loaf)](LICENSE)

[English](README.md) · [简体中文](README.zh-Hans.md)

Loaf 是面向开发者、科研人员与 Coding Agent 的轻量化、本地优先远程计算命令行工具。
在本地熟悉的编辑器里写代码，把算力交给实验室服务器或云 GPU。

Loaf 将云 GPU 租用、SSH 接入、快速代码同步、持久环境、多卡队列、后台执行与产物回收整合在一个 CLI 中。
提交当前工作区代码，随时断开本地连接，再凭同一个任务 ID 找回状态、日志与产物。

## 为什么是 Loaf

- **开箱即用，低配置摩擦。** 任务复用项目共享的 `.venv` 和远端 Python/HF/Torch 缓存。AutoDL 实例自动探测 `/root/autodl-tmp`。
- **快速且安全的同步。** 默认排除凭据文件与 `loaf.toml`，内置大文件护栏（单文件 50 MiB、总计 200 MiB），远端采用 CoW（`FICLONE`）独立快照，并通过 `shared_dirs` 共享 `.venv`／`data`。并发运行时应只读这些目录。
- **Agent 单轮闭环。** 稳定的 `--json` 输出、单命令 `--pull`、失败自动内联 60 行 `log_tail`、幂等 `--job-key`，以及精简的[任务执行 Skill](skills/loaf/SKILL.md)。
- **多卡队列与自动关机。** 按需启用单机队列，自动分配 `CUDA_VISIBLE_DEVICES`，并可查询任务排位。默认先到先跑，`--priority` 较大的等待任务先派发。用 `--max-runtime` 限制运行时长，或用 `--idle-shutdown` 在队列空闲后关机。
- **AutoDL 全流程闭环。** 多级 `--pool` 抢卡、原位 `--clone-from --replace --release-source` 克隆换卡、`--no-gpu` 救数据、显式 `cloud release`、免密 `loaf ssh`，以及 `loaf machine ssh-config --write` 打通原生 `ssh`／VS Code／Cursor。
- **零常驻基础设施。** 直接复用 OpenSSH、rsync 与内置 Linux helper，无需额外部署守护服务。

## 开始使用

在 macOS、Linux 或 WSL2 上[安装 Loaf](manual/zh-Hans/installation.md)；原生 Windows x64 目前为预览目标。
准备一台可通过 SSH 访问的 Linux 机器，或一个 AutoDL 账号。

当前开发目标为 `v0.2.1`。安装脚本默认选择最新已发布版本，可用 `LOAF_VERSION` 指定发布标签。

```sh
# macOS / Linux / WSL
curl -fsSL https://raw.githubusercontent.com/elebirds/loaf/main/install.sh | sh
```

```powershell
# 原生 Windows（预览）
irm https://raw.githubusercontent.com/elebirds/loaf/main/install.ps1 | iex
```

安装器校验下载后直接覆盖安装包并加入用户 PATH，不保留旧二进制。本地仍需准备 OpenSSH 和 rsync。

### 快速 CPU 示例

发行包和源码中都包含一个小型 CPU 示例。将 `lab-gpu` 换成你的 SSH Host 别名后运行：

```bash
cd examples/cpu
loaf machine add lab --ssh lab-gpu
loaf machine use lab
loaf run --pull
```

任务以 `succeeded` 结束，并自动下载 `loaf-results/<run-id>/outputs/result.txt`（内容为 `result=42`）。

### 人类 AutoDL 科研闭环

按价格优先级池租卡，接入原生 SSH 与 IDE，缺卡时取回数据或原位克隆换卡。只有确认需要时才释放源实例或启用自动关机：

```bash
loaf cloud login --prompt main --default
# 只查一次库存。加 --watch 10m 可持续看库存，不会下单。
loaf cloud search --gpu-model 'RTX 4090'
# 极简行内交互流程：
loaf cloud acquire -i
# 或直接按优先级池抢卡（可用 `loaf cloud catalog region` 查询区域 ID）：
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' \
  --region west-B,beijing-D --image IMAGE_ID --wait forever -y

# 导出 ~/.ssh/config.d/loaf，供 VS Code Remote、Cursor 与原生 `ssh gpu` 直连
loaf machine ssh-config --write
loaf ssh --target gpu

# 继续使用原普通实例。带 -i 的操作会单独询问确认
loaf cloud start gpu --wait-gpu 2h --wait 2m -i
loaf cloud resize gpu --data-disk 200GB --quote
loaf cloud resize gpu --data-disk 200GB --restart --wait 3m -i
loaf cloud stop --run RUN_ID -i  # 核验已结束任务的原实例后关机

# 缺卡时也可无卡救数据或克隆迁移。释放旧实例会永久删除它
loaf cloud start gpu --no-gpu -y
loaf cloud acquire gpu --clone-from gpu --replace --release-source --max-compute-hourly-price 3.00 -y

# 独占实例。前台拉回产物，确认 Loaf 空闲后再请求关机。
loaf run --target gpu --pull --auto-stop -- python3 train.py

# 同一远端用户启用一次，所有项目自动排队。单次直跑加 --direct。
loaf queue enable --target gpu --slots 4 --idle-shutdown 15m
loaf run --target gpu -- python3 train.py
loaf run --target gpu --priority 10 -- python3 check.py
```

独占的普通按量实例可同时设置任务时限、结束关机和平台定时关机。平台到点会中断整台机器的工作，包括下载。详见[如何选择关机方式](manual/zh-Hans/async.md)。

```bash
loaf run --target gpu --direct --max-runtime 5h45m --auto-stop --shutdown-after 6h -- python3 train.py
loaf cloud info gpu
loaf cloud stop gpu --extend 1h -i
```

### 两个项目共用一张显卡

[设置单槽队列](manual/zh-Hans/async.md#多个项目共用一张显卡)后，各 Agent 在自己的项目目录提交。宿主记下每个会话及其任务 ID。共用同一本地状态库时，宿主可在一个目录里为每个 ID 分别运行 `loaf wait RUN_ID --pull --into ./results --json`，谁先结束就恢复谁的会话，无需公网 Webhook 接收端。

### Coding Agent 单轮闭环

给 Coding Agent 使用 [loaf](skills/loaf/SKILL.md) 执行任务；需要管理 AutoDL 时再用 [loaf-cloud](skills/loaf-cloud/SKILL.md)。
机器就绪后，一条命令即可提交、等待并下载成功产物。

```bash
loaf run --target gpu --pull --json -- python3 train.py
```

`run --pull` 会等到任务结束。需要限制本地等待时间时，先用 `run` 提交，再用 `loaf wait RUN_ID --timeout 30m --pull`。超时后，共用同一本地状态库的任意目录都可用 `loaf wait RUN_ID --pull --json` 继续等待。稍后用 `loaf pull ID` 下载单个任务的结果。加 `--into DIR`，产物写入 `DIR/<任务 ID>`。
`loaf status` 离线列出本项目的历史。用 `loaf status ID` 查询单个任务，用 `loaf queue list` 查看机器队列。
若提交时指定了任务键，手边只剩这个键，用 `loaf status --job-key KEY --json` 就能同时找回原 ID 和任务状态。
若同步失败且 `data.reason` 为 `NOT_SUBMITTED`，先解决提示的问题，再提交新任务。提交结果未确认时，用 `loaf status ID --json` 查询原 ID。详见[提交失败后的处理](manual/zh-Hans/guide.md#提交失败后的处理)。

失败或 `lost` 时，单任务结果在 `data.log_tail` 中附带最多 60 行可用日志。列表和等待成功时省略日志，用 `loaf logs ID` 查看，加 `-f` 实时跟踪。
可用 `loaf help <cmd> --json` 发现参数；详见 [JSON 参考](manual/zh-Hans/json.md)与[命令参考](manual/zh-Hans/commands.md)。

## 兼容性

`0.x` 期间命令和 JSON 回包可直接变更，不保留旧接口。升级时请按[命令参考](manual/zh-Hans/commands.md)和 [JSON 说明](manual/zh-Hans/json.md)核对脚本。

从 `v1.0.0` 正式版开始，更新的正式 `1.x` 客户端继续管理受支持的旧正式 `1.x` 工作。
开发版、`0.x` 与 RC 状态不导入、不迁移。替换仍用于管理活跃工作的开发版前，请先阅读[升级说明](manual/zh-Hans/upgrading.md)。

## 文档

- [命令参考](manual/zh-Hans/commands.md) · [使用指南](manual/zh-Hans/guide.md)
- [队列与 Webhook](manual/zh-Hans/async.md) · [AutoDL 资源](manual/zh-Hans/cloud.md)
- [配置参考](manual/zh-Hans/configuration.md) · [JSON 参考](manual/zh-Hans/json.md)
- [安装说明](manual/zh-Hans/installation.md) · [故障恢复](manual/zh-Hans/troubleshooting.md)
- [升级说明](manual/zh-Hans/upgrading.md) · [开发说明](manual/zh-Hans/development.md)

## 许可证

[MIT](LICENSE)。
