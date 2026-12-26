# Install Loaf

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/installation.md)

Use macOS or Linux (amd64 or arm64), WSL2, or native Windows x64 (preview). The client needs OpenSSH and rsync. The remote host needs Linux amd64 or arm64, an SSH server and rsync. Loaf brings its own Linux runner. Installing the release package in your home directory needs neither Go nor administrator privileges.

## Install the latest stable release

On macOS, Linux or WSL2, run this in a terminal.

```sh
curl -fsSL https://raw.githubusercontent.com/elebirds/loaf/main/install.sh | sh
```

On native Windows, use PowerShell.

```powershell
irm https://raw.githubusercontent.com/elebirds/loaf/main/install.ps1 | iex
```

The installer checks the archive checksum and adds the package to your user PATH. Open a new terminal and run `loaf version --json`. Use the README, `manual/en/`, `examples/` and `skills/` in that installation. The repository's default branch can be ahead of the release. To use its commands, [build from the same checkout](development.md).

Running the installer again replaces the old executable without a backup. Read [upgrading](upgrading.md) first if you have active work.

- To select an exact release, including an RC, replace the final `| sh` with `| LOAF_VERSION=TAG sh` using a published tag. In PowerShell set `$env:LOAF_VERSION = 'TAG'` before installing.
- Set `LOAF_INSTALL_DIR` to an absolute path for a separate installation. Set `LOAF_NO_MODIFY_PATH=1` to manage PATH yourself.

## Windows transport

In WSL2 Ubuntu, install `sudo apt install openssh-client rsync` and use the Linux client and home directory throughout. WSL2 and native Windows keep separate histories. Use the client that submitted the run to follow its ID.

For native Windows keep projects, state and downloads on local NTFS. Install [MSYS2](https://www.msys2.org/), update it with `pacman -Syu` and run `pacman -S --needed openssh rsync` in its shell. In PowerShell set `$env:LOAF_MSYS2_ROOT = 'C:\msys64'` or add that installation's `usr/bin` to PATH. `LOAF_MSYS2_ROOT` points to the installation root. Loaf uses the adjacent `ssh.exe` and `cygpath.exe`. Each operation opens its own connection. Use forward slashes in SSH config. Downloads reject reserved names and case collisions. Symlinks need local privileges.

## Files on this computer

| Default | Unix and WSL2 | Windows |
| --- | --- | --- |
| Executable, manuals, examples and Skills | `~/.local/share/loaf/cli` | `%LOCALAPPDATA%\Loaf\bin` |
| Personal `config.toml` directory | `~/.config/loaf` | `%APPDATA%\loaf` |
| Local history and receipts | `~/.local/state/loaf` | `%LOCALAPPDATA%\loaf` |

`XDG_CONFIG_HOME` and `XDG_STATE_HOME` override the respective parent directories. Loaf appends `loaf` to each.

The package includes two optional guides for coding agents. Point the agent at [`skills/loaf/SKILL.md`](../../skills/loaf/SKILL.md) for running and retrieving work, or [`skills/loaf-cloud/SKILL.md`](../../skills/loaf-cloud/SKILL.md) for renting and managing instances. Both paths are relative to the executable's directory.

## Install manually

Choose your system and CPU on [Releases](https://github.com/elebirds/loaf/releases). For macOS choose `darwin`, for Apple Silicon choose `arm64`. Compare the SHA-256 checksum with `loaf_<version>_checksums.txt` using `shasum -a 256` or `Get-FileHash -Algorithm SHA256`. To verify provenance use `gh attestation verify ARCHIVE --repo elebirds/loaf`.

Extract to a fresh directory, add it to PATH and use the bundled manuals for that version. `BUILD.json` records the source and toolchain. For unreleased code see [building from source](development.md).
