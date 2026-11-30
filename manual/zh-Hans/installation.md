# 安装 Loaf

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/installation.md)

## 一条命令安装或更新

macOS、Linux 或 WSL：

```sh
curl -fsSL https://raw.githubusercontent.com/elebirds/loaf/main/install.sh | sh
```

原生 Windows，在 PowerShell 中执行：

```powershell
irm https://raw.githubusercontent.com/elebirds/loaf/main/install.ps1 | iex
```

安装器默认选择最新公开的**稳定版** GitHub Release（`releases/latest`，绝不自动安装预发布／RC；如需安装特定预发布版本，请显式设置 `LOAF_VERSION`），校验下载哈希后安装完整发行包。
更新时再次执行同一命令，会直接覆盖安装目录中的文件而不保留旧二进制，不会修改 Loaf 配置、凭据、任务数据库或远端进程。无需管理员权限或 Go 编译器。原生 Windows 仍为预览目标。

Unix 默认安装目录为 `~/.local/share/loaf/cli`，Windows 为 `%LOCALAPPDATA%\Loaf\bin`。目录内包含 `loaf`／`loaf.exe`、手册、示例、第三方许可证，以及[任务执行](../../skills/loaf/SKILL.md)与 [AutoDL 生命周期](../../skills/loaf-cloud/SKILL.md)两份 Skill。安装器将该目录加入用户 PATH，不重复添加。Unix 下重开终端或执行打印的激活命令即可使用；PowerShell 同时更新当前会话 PATH。

可选环境变量：
- `LOAF_INSTALL_DIR`：指定绝对安装目录。
- `LOAF_VERSION`：指定准确的发行标签（安装预发布／RC 时需显式设置）。
- `LOAF_NO_MODIFY_PATH=1`：跳过 Shell 启动文件／用户 PATH 修改。

Unix 脚本按用户 Shell 自动配置 Bash、Zsh、Fish 或 POSIX 登录 profile。远端工作流仍需本地 OpenSSH 与 rsync；Windows 请继续按下文配置 [MSYS2](#原生-windows)。

## 手动安装

从 [Releases](https://github.com/elebirds/loaf/releases) 下载对应平台的压缩包和校验文件。文件名中 `darwin` 表示 macOS、`linux` 表示 Linux、`arm64` 对应 Apple Silicon/ARM64、`amd64` 对应 Intel/AMD x86-64。将压缩包解压到新目录。

可用命令以压缩包内手册为准。仓库 `main` 分支可能包含尚未公开发布的功能，`VERSION` 记录目标版本而非发布证明。正式 `1.x` 更新保留对受支持的旧正式 `1.x` 工作的访问；开发版、`0.x` 与 RC 状态不导入，详见[升级说明](upgrading.md)。

压缩包包含单个可执行文件、双语 README、手册、示例、两份 Skill（`skills/loaf` 与 `skills/loaf-cloud`）、`BUILD.json` 和许可证原文。在解压目录中执行：

```bash
mkdir -p "$HOME/.local/bin"
install -m 755 loaf "$HOME/.local/bin/loaf"
"$HOME/.local/bin/loaf" version --json
```

按需将该目录加入 PATH。使用发行包仅需本地 OpenSSH 和 rsync，不需要 Go。远端机器需要 Linux（amd64 或 arm64）与 rsync；Loaf 执行远端命令时会自动探测已有的 `.venv`、Conda、`~/.local/bin` 和 CUDA 路径。

压缩包覆盖 macOS/Linux amd64 与 arm64，以及原生 Windows x64。WSL2 Ubuntu x64 使用 Linux amd64 包，远端 Runner 支持 Linux amd64/arm64。原生 Windows x64 仍为预览目标；原生 Windows ARM64、Windows 远端执行与 UNC 网络共享不在本版范围。

`BUILD.json` 记录源码提交、工作树修改状态、Go 版本、目标平台和依赖声明清单；`loaf version --json` 输出对应构建标识。在下载目录校验压缩包哈希：

```bash
# archive 是压缩包的准确文件名
grep -F "  $archive" "loaf_${version}_checksums.txt" | shasum -a 256 -c -
```

公开发布的压缩包附带 GitHub 构建来源证明，可用 `gh attestation verify "$archive" --repo elebirds/loaf` 验证，详见 [GitHub 验证说明](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations#verifying-artifact-attestations-with-the-github-cli)。

### 正式版与开发版状态

正式 `1.x` 构建在平台 Loaf 状态目录下使用 `stable-v1/state.db`，开发版与 RC 使用 `state-v4/state.db`；配置与凭据另行保存，两者均不导入历史开发库。远端项目与队列的状态边界见[升级说明](upgrading.md)。

### 原生 Windows

在本地 NTFS 磁盘上解压 `windows_amd64.zip`（可用 PowerShell `Expand-Archive`），运行 `./loaf.exe version --json` 并将目录加入用户 PATH；用 `Get-FileHash -Algorithm SHA256` 核对校验文件。

安装 [MSYS2](https://www.msys2.org/)，用 `pacman -Syu` 更新后安装配套传输工具：

```bash
pacman -S --needed openssh rsync
```

在 PowerShell 中指向该安装目录：

```powershell
$env:LOAF_MSYS2_ROOT = 'C:\msys64'
loaf version --json
loaf machine add lab --ssh lab-gpu
loaf machine use lab
loaf check --json
```

CMD 使用 `set "LOAF_MSYS2_ROOT=C:\msys64"`。未设置时，Loaf 从 PATH 定位 `rsync.exe`，并要求同目录的 MSYS2 OpenSSH 与 `cygpath.exe`；不混用 Windows OpenSSH、Git SSH、Cygwin 或 WSL 工具。SSH 配置路径请使用正斜杠并对含空格路径加引号。

原生 Windows 每次操作建立独立 SSH 连接（不使用私有 ControlMaster）。云实例密码认证通过私有原生 askpass helper 完成；静态目标认证和主机密钥验证仍由 OpenSSH 负责。项目、状态与下载目录请使用本地 NTFS；下载前会自动拦截 Windows 保留名、非法字符和大小写冲突，相对软链要求目标文件系统具备软链权限。原生 Windows 支持本地状态、远端队列与 HTTP Webhook。

### WSL2

在 Ubuntu 中执行 `sudo apt install openssh-client rsync`，随后按上述 Unix 步骤安装 Linux amd64 包。包括 `/mnt/c` 下的项目，都在 WSL 内运行 Linux `loaf`（不要混用 `loaf.exe`），状态与凭据保存在 Linux 主目录并与原生 Windows 隔离。WSL2 下静态与云目标均启用 Linux 私有 SSH ControlMaster 连接复用。

### 从源码构建

需要 Go 1.27.4、Git、OpenSSH 与 rsync（Go 版本固定在 `mise.toml` 中）。仓库为单 Go 模块（`go.mod`）。

```bash
bash scripts/build.sh
export PATH="$PWD/dist:$PATH"
loaf --help
```

`scripts/build.sh` 是唯一完整构建入口：它会内嵌 Linux amd64/arm64 远端封装，并生成 `dist/loaf`（Windows 为 `dist/loaf.exe`）、平台压缩包及 `loaf_<version>_checksums.txt`。不要用普通 `go install` 代替完整构建（缺少内置 Runner）。可通过 `VERSION` 指定精确版本号，或用 `LOAF_BUILD_TARGETS`（如 `linux/amd64 darwin/arm64 windows/amd64`）打包其他目标。Windows 下在 Git Bash 或 MSYS2 Bash 中运行同一脚本；`-race` 检查另需 C 编译器（如 MSYS2 UCRT64 GCC）。
