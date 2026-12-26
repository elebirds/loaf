# 安装 Loaf

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/installation.md)

本机支持 macOS 和 Linux 的 amd64、arm64，另支持 WSL2 和原生 Windows x64 预览版。本机需要 OpenSSH 和 rsync。远端需要 Linux amd64 或 arm64、SSH 服务和 rsync。Loaf 自带远端运行程序。将发行包安装到个人目录无需 Go 或管理员权限。

## 安装最新稳定版

在 macOS、Linux 或 WSL2 的终端执行以下命令。

```sh
curl -fsSL https://raw.githubusercontent.com/elebirds/loaf/main/install.sh | sh
```

原生 Windows 使用 PowerShell。

```powershell
irm https://raw.githubusercontent.com/elebirds/loaf/main/install.ps1 | iex
```

安装程序校验下载包并把安装目录加入用户 PATH。打开新终端，执行 `loaf version --json` 确认版本。使用安装目录里的 README、`manual/zh-Hans/`、`examples/` 和 `skills/`。仓库默认分支可能包含未发布的命令，要使用这些命令请[从同一份源码构建](development.md)。

再次安装会替换旧程序，不保留备份。还有任务在运行时先看[升级说明](upgrading.md)。

- 指定版本或安装 RC 时，将命令末尾的 `| sh` 改成 `| LOAF_VERSION=TAG sh`，用已发布的标签替换 TAG。PowerShell 在安装前设置 `$env:LOAF_VERSION = 'TAG'`。
- 设置绝对路径 `LOAF_INSTALL_DIR` 可另选安装目录。设置 `LOAF_NO_MODIFY_PATH=1` 可自行管理 PATH。

## Windows 的连接工具

在 WSL2 的 Ubuntu 中执行 `sudo apt install openssh-client rsync`，全程使用 Linux 版客户端和 Linux 主目录。WSL2 和原生 Windows 各自保存历史。用提交时的客户端继续查询任务 ID。

使用原生 Windows 时，项目、状态和下载放在本地 NTFS 盘。安装 [MSYS2](https://www.msys2.org/)，在其终端用 `pacman -Syu` 更新，再执行 `pacman -S --needed openssh rsync`。在 PowerShell 设置 `$env:LOAF_MSYS2_ROOT = 'C:\msys64'`，或将这套工具的 `usr/bin` 加入 PATH。`LOAF_MSYS2_ROOT` 应指向安装根目录。Loaf 会使用同目录下的 `ssh.exe` 和 `cygpath.exe`。每次操作独立连接。SSH 配置中的路径用正斜杠。下载会拒绝保留名称和大小写冲突，创建软链接需要本机权限。

## 本机文件

| 默认位置 | Unix 与 WSL2 | Windows |
| --- | --- | --- |
| 程序、手册、示例和 Skill | `~/.local/share/loaf/cli` | `%LOCALAPPDATA%\Loaf\bin` |
| 个人 `config.toml` 所在目录 | `~/.config/loaf` | `%APPDATA%\loaf` |
| 历史与操作回执 | `~/.local/state/loaf` | `%LOCALAPPDATA%\loaf` |

`XDG_CONFIG_HOME` 和 `XDG_STATE_HOME` 可分别覆盖配置与状态的父目录。Loaf 在其下使用 `loaf` 子目录。

发行包里有两份可选的 Agent 操作指南。提交和回收任务用 [`skills/loaf/SKILL.md`](../../skills/loaf/SKILL.md)，租卡与管理实例用 [`skills/loaf-cloud/SKILL.md`](../../skills/loaf-cloud/SKILL.md)。将可执行文件所在目录下对应的文件交给 Agent 阅读即可。

## 手动安装

从[发行页](https://github.com/elebirds/loaf/releases)按系统和处理器选择压缩包。macOS 选 `darwin`，Apple Silicon 选 `arm64`。用 `shasum -a 256` 或 `Get-FileHash -Algorithm SHA256` 计算校验值，与 `loaf_<version>_checksums.txt` 对照。可用 `gh attestation verify ARCHIVE --repo elebirds/loaf` 验证构建来源。

解压到新目录，将该目录加入 PATH。命令以随包手册为准，源码与工具链信息见 `BUILD.json`。试用未发布功能请看[源码构建](development.md)。
