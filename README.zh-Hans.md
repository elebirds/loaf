# Loaf

**Code here. Run anywhere.**

[![CI](https://github.com/elebirds/loaf/actions/workflows/ci.yml/badge.svg)](https://github.com/elebirds/loaf/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/elebirds/loaf?include_prereleases)](https://github.com/elebirds/loaf/releases)
[![MIT License](https://img.shields.io/github/license/elebirds/loaf)](LICENSE)

[English](README.md) · [安装](manual/zh-Hans/installation.md) · [命令参考](manual/zh-Hans/commands.md) · [发行版](https://github.com/elebirds/loaf/releases)

Loaf 是一款轻量、本地优先的远程计算命令行工具，面向开发者、科研人员和 Coding Agent。在熟悉的编辑器里写代码，把计算交给实验室服务器或云 GPU。提交成功后就能合上电脑，回来时凭同一个任务 ID 看日志、取结果。

## 为什么是 Loaf

- **AutoDL 没卡时，让 Loaf 替你等。** 可以等原实例有卡再开机，也可以按卡型和价格上限抢一台新机器。租到后可用原生 SSH、VS Code 或 Cursor 连接。
- **几个项目，一张显卡。** 启用队列后，多个 Agent 可以从各自的项目提交任务，轮流使用同一张卡。多卡机器也能按槽位分卡。
- **隔离代码，复用环境和数据。** 每次运行都有独立的代码副本。修改脚本再提交，不会影响正在跑的任务。用 `shared_dirs` 在同一项目的多次运行间复用 `.venv` 和数据集。
- **沿用已有的 SSH 环境。** Loaf 用 OpenSSH 和 rsync 增量同步，默认过滤常见敏感文件并限制大文件上传。客户端自带 Linux 运行程序，无需另行部署常驻服务。

## 安装

**macOS、Linux 或 WSL2**

```sh
curl -fsSL https://raw.githubusercontent.com/elebirds/loaf/main/install.sh | sh
```

**原生 Windows x64（预览版）· PowerShell**

```powershell
irm https://raw.githubusercontent.com/elebirds/loaf/main/install.ps1 | iex
```

安装脚本默认安装最新稳定版。用 `loaf version --json` 确认版本，按可执行文件同目录下的 README、示例和手册操作。要跟随当前分支的示例，请[从源码构建](manual/zh-Hans/development.md)。安装路径和 Windows 依赖见[安装说明](manual/zh-Hans/installation.md)。

> **使用 v0.2.1 时**，自己的项目可用 `run --wait 30m --pull` 等待最多 30 分钟并下载结果。共享显卡时，启用队列后每次提交还需加 `--queue`。[v0.2.1](https://github.com/elebirds/loaf/blob/v0.2.1/manual/zh-Hans/async.md) 的普通 `run` 默认直接运行。

## 用已有的 SSH 机器试跑

进入 Loaf 的安装目录（macOS 和 Linux 默认为 `~/.local/share/loaf/cli`）或源码根目录，把 `lab-gpu` 换成可以通过 SSH 登录的 Linux 主机，运行[无需 GPU 的示例](examples/cpu)。

```bash
cd examples/cpu
loaf machine add lab --ssh lab-gpu
loaf machine use lab
loaf run --pull
```

成功后，打开 `loaf-results/<任务 ID>/outputs/result.txt` 就能看到 `result=42`。还可以试试[带环境变量的脚本](examples/script)和 [PyTorch 训练与本地验证](manual/zh-Hans/guide.md#试跑随包示例)。

## 在 AutoDL 上抢卡

原实例缺卡时，可以[等原机有卡再开机](manual/zh-Hans/cloud.md#等原机-gpu-开机)，保留原来的环境和数据。需要新机器时，可以按优先级给不同卡型设整机时价上限。下面的例子优先选每小时不超过 2.6 元的 RTX 4090，其次选不超过 2.2 元的 RTX 4090D。

```bash
loaf cloud login --prompt main --default
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2'
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --wait 30m -i
```

`search` 只查库存。`acquire` 会提示你选镜像并确认费用，确认后最多等卡 30 分钟。机器就绪后用 `loaf ssh --target gpu` 登录，或[接入编辑器](manual/zh-Hans/guide.md#在编辑器中连接远端机器)。

## 运行自己的项目

进入项目目录，选中已保存的机器。使用上面的 AutoDL 实例时把 `lab` 换成 `gpu`。让程序把结果写到 `outputs/`。

```bash
loaf machine use lab
loaf exec -- nvidia-smi
loaf run -- python3 train.py
```

记下返回的完整 ID。写脚本时，可以把最后一行换成 `id=$(loaf run -q -- python3 train.py)`。只要使用同一本地状态库，从任何目录都能继续。

```bash
loaf logs ID -f
loaf wait ID --pull
```

偶尔需要[远端调试](manual/zh-Hans/guide.md#在远端调试项目)时，执行 `loaf push`，在编辑器里打开它打印的目录，或直接用 `loaf ssh` 进入。`run` 和 `run --push` 都运行本地源码的独立副本。只有显式加上 `--push`，才会在提交前额外刷新调试目录，覆盖同名文件。

用 `loaf exec --workdir-of ID -- ls` 查看[原任务工作目录](manual/zh-Hans/guide.md#进入任务工作目录)，或用 `loaf ssh --workdir-of ID` 打开终端。修改会直接影响原文件。

## 交给 Coding Agent

短任务用一条命令提交并等待，成功后自动下载结果。读 `data.status` 判断任务结果，失败时 `data.log_tail` 最多附带 60 行可用日志。

```bash
loaf run --target lab --pull --json -- python3 train.py
```

### 两个项目共用一张显卡

对同一台机器的同一远端用户执行一次 `loaf queue enable --target lab`。每个 Agent 在自己的项目中提交长任务。显式传入 `--priority 0` 保持默认优先级，未启用队列时会拒绝提交。`--job-key` 在项目内防止重复提交，两个项目可以各用一次 `baseline`。

```bash
loaf run --target lab --priority 0 --job-key baseline --json -- python3 train.py
```

任务被接收后，宿主保存每个会话和 `data.run_id` 的对应关系，Agent 就可以休眠。宿主用同一本地状态库为每个 ID 在后台运行 `loaf wait ID --pull --json`。每份结果回到原项目，谁先结束就恢复谁的会话。模型无需轮询，也无需公网 Webhook。分卡、优先级和空闲关机见[队列指南](manual/zh-Hans/async.md)。

在另一个项目里评测模型时，用训练任务 ID 配合 [`loaf path` 和 `run --on-run`](manual/zh-Hans/guide.md#跨项目复用远端文件) 在原机上直接读取权重，省去下载和重新上传。

## 文档

0.x 期间命令、JSON 和本地数据库结构都可能变更。替换仍在管理任务的旧程序或清空本地历史前，请先读[升级说明](manual/zh-Hans/upgrading.md)。

| 想做什么 | 去哪里看 |
| --- | --- |
| 租 AutoDL、等原机有卡或管理 Colab | [云资源](manual/zh-Hans/cloud.md) |
| 排障、停止任务、下载文件 | [运行指南](manual/zh-Hans/guide.md) · [故障恢复](manual/zh-Hans/troubleshooting.md) |
| 复用数据、环境和启动命令 | [配置](manual/zh-Hans/configuration.md) |
| 共享显卡、接收通知、空闲关机 | [队列与通知](manual/zh-Hans/async.md) |
| 编写自动化程序 | [JSON](manual/zh-Hans/json.md) · [任务 Skill](skills/loaf/SKILL.md) · [云资源 Skill](skills/loaf-cloud/SKILL.md) |
| 参与开发 | [构建和测试](manual/zh-Hans/development.md) · [MIT 许可证](LICENSE) |
