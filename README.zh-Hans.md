# Loaf

[English](README.md) · [安装](manual/zh-Hans/installation.md) · [命令参考](manual/zh-Hans/commands.md) · [发行版](https://github.com/elebirds/loaf/releases)

在本地写代码，交给远端 Linux 机器运行，再把结果取回来。Loaf 复用 OpenSSH 和 rsync，给每个任务独立的工作副本、日志和 ID。提交成功后合上电脑，远端任务照常运行。

## 用已有的 SSH 机器试跑

macOS、Linux 或 WSL2 可用下列命令安装最新稳定版。Windows、源码构建与指定版本见[安装说明](manual/zh-Hans/installation.md)。当前分支可能包含尚未发布的改动。

```sh
curl -fsSL https://raw.githubusercontent.com/elebirds/loaf/main/install.sh | sh
```

从源码或解压后的发行包目录开始，把 `lab-gpu` 换成能连通的 SSH 主机。[CPU 示例](examples/cpu)执行一段 shell 脚本，下载后可以在 `loaf-results/<任务 ID>/outputs/result.txt` 读到 `result=42`。

```bash
cd examples/cpu
loaf machine add lab --ssh lab-gpu
loaf machine use lab
loaf run --pull
```

## 运行自己的项目

进入项目目录，选中刚才保存的机器。让程序把结果写到 `outputs/`。

```bash
loaf machine use lab
loaf exec -- nvidia-smi
loaf run -- python3 train.py
```

记下返回的完整 ID。只要使用同一本地状态库，从任何目录都能继续。

```bash
loaf logs ID -f
loaf wait ID --pull
```

多个项目共用一张卡时，执行一次 `loaf queue enable --target lab`。使用该远端 SSH 用户的各个项目提交普通任务后，就会轮流运行。宿主可以给每个会话挂一个 `loaf wait ID --pull --json`，谁先完成就恢复谁。

| 想做什么 | 去哪里看 |
| --- | --- |
| 租 AutoDL、等原机有卡或管理 Colab | [云资源](manual/zh-Hans/cloud.md) |
| 排障、停止任务、下载文件 | [运行指南](manual/zh-Hans/guide.md) · [故障恢复](manual/zh-Hans/troubleshooting.md) |
| 复用数据、环境和启动命令 | [配置](manual/zh-Hans/configuration.md) |
| 共享显卡、接收通知、空闲关机 | [队列与通知](manual/zh-Hans/async.md) |
| 编写自动化程序 | [JSON](manual/zh-Hans/json.md) · [任务 Skill](skills/loaf/SKILL.md) · [云资源 Skill](skills/loaf-cloud/SKILL.md) |
| 开发或更新 Loaf | [开发](manual/zh-Hans/development.md) · [升级](manual/zh-Hans/upgrading.md) · [MIT 许可证](LICENSE) |
