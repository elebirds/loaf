# Install Loaf

[Home](../../README.md) · [Command reference](commands.md) · [简体中文](../zh-Hans/installation.md)

## One-command install or update

On macOS, Linux or WSL:

```sh
curl -fsSL https://raw.githubusercontent.com/elebirds/loaf/main/install.sh | sh
```

On native Windows, run in PowerShell:

```powershell
irm https://raw.githubusercontent.com/elebirds/loaf/main/install.ps1 | iex
```

The installer selects the latest **stable** public GitHub Release
(`releases/latest`, never auto-installing prereleases/RCs unless explicitly
requested via `LOAF_VERSION`), verifies its download checksum, and installs the
complete package. Run the same command to update: it replaces the files in its
installation directory without keeping old executables. It does not change Loaf
configuration, credentials, task databases, or remote processes. No
administrator privileges or Go compiler are needed. Native Windows remains a
preview target.

The default package directories are `~/.local/share/loaf/cli` on Unix and
`%LOCALAPPDATA%\Loaf\bin` on Windows. They contain `loaf`/`loaf.exe`, manuals,
examples, and licenses, plus Skills for [run execution](../../skills/loaf/SKILL.md)
and [AutoDL lifecycle](../../skills/loaf-cloud/SKILL.md). The installer adds
that directory to user PATH without duplicates. On Unix, open a new terminal
or run the activation command it prints; PowerShell also updates PATH in the
current session.

Optional environment variables:
- `LOAF_INSTALL_DIR`: absolute package directory override.
- `LOAF_VERSION`: exact release tag to install (required to install a prerelease/RC).
- `LOAF_NO_MODIFY_PATH=1`: leave shell startup files / user PATH unchanged.

The Unix script configures Bash, Zsh, Fish, or the POSIX login profile selected
by the user's shell. OpenSSH and rsync are still needed for remote workflows;
on Windows, follow the [MSYS2 setup](#native-windows) below.

## Manual installation

Download the archive for your platform and its checksums file from
[Releases](https://github.com/elebirds/loaf/releases). Filenames use `darwin`
for macOS, `linux` for Linux, `arm64` for Apple Silicon/ARM64, and `amd64` for
Intel/AMD x86-64. Extract the archive into a new directory.

Use the manuals inside that archive for its available commands. The repository's
`main` branch can contain features newer than the latest published release;
`VERSION` records a target, not proof of a published release. Formal `1.x`
updates preserve access to supported earlier formal `1.x` work. Development,
`0.x`, and RC state is not imported; see [upgrading](upgrading.md).

Archives contain one executable, both READMEs, manuals, examples, both Skills
(`skills/loaf` and `skills/loaf-cloud`), `BUILD.json`, and third-party license
texts. From an extracted archive directory:

```bash
mkdir -p "$HOME/.local/bin"
install -m 755 loaf "$HOME/.local/bin/loaf"
"$HOME/.local/bin/loaf" version --json
```

Add that directory to PATH if needed. Running an archive needs OpenSSH and rsync
locally, not Go. The remote machine needs Linux (amd64 or arm64) and rsync;
Loaf automatically discovers existing `.venv`, Conda, `~/.local/bin`, and CUDA
paths when running commands remotely.

Archives target macOS/Linux amd64 and arm64, plus native Windows x64. WSL2
Ubuntu x64 uses the Linux amd64 archive. Runners remain Linux amd64/arm64.
Native Windows x64 is a preview target; native Windows ARM64, Windows remote
execution, and UNC network shares are outside this release's scope.

`BUILD.json` records the source revision, modified-tree state, Go version,
target, and dependency notice inventory. `loaf version --json` exposes the
corresponding build identity. Verify checksums from the download directory:

```bash
# archive is the exact filename of your archive
grep -F "  $archive" "loaf_${version}_checksums.txt" | shasum -a 256 -c -
```

Published release archives carry GitHub build-provenance attestations,
verifiable with `gh attestation verify "$archive" --repo elebirds/loaf`. See
[GitHub's verification guide](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations#verifying-artifact-attestations-with-the-github-cli).

### Release and development state

Formal `1.x` builds use `stable-v1/state.db` under the platform's Loaf state
directory; development and RC builds use `state-v4/state.db`. Configuration and
credentials remain separate. Neither layout imports older development stores.
See [upgrading](upgrading.md) for the remote project and queue state boundaries.

### Native Windows

Use the `windows_amd64.zip` archive on a local NTFS drive. Extract into a new
directory with PowerShell `Expand-Archive`, run `./loaf.exe version --json`, and
add the directory to user PATH. Verify the ZIP using `Get-FileHash -Algorithm SHA256`
against the checksums file.

Install [MSYS2](https://www.msys2.org/), update it with `pacman -Syu`, and
install the paired transport tools:

```bash
pacman -S --needed openssh rsync
```

Point Loaf at that installation:

```powershell
$env:LOAF_MSYS2_ROOT = 'C:\msys64'
loaf version --json
loaf machine add lab --ssh lab-gpu
loaf machine use lab
loaf check --json
```

For CMD use `set "LOAF_MSYS2_ROOT=C:\msys64"`. When absent, Loaf locates
`rsync.exe` on PATH and requires its sibling MSYS2 OpenSSH and `cygpath.exe`. It
never downloads dependencies or mixes Windows OpenSSH, Git SSH, Cygwin, or WSL
tools. In SSH config files, use forward slashes and quote paths containing
spaces.

Native Windows opens an independent SSH connection per operation (no private
ControlMaster). Cloud password authentication uses a private native askpass
helper; ordinary static SSH authentication and host verification remain
OpenSSH-owned. Keep projects, state, and download destinations on local NTFS
drives. Downloads reject Windows reserved names, illegal characters, and case
collisions before transfer. Relative symlinks require symlink privileges on the
destination filesystem. Native Windows supports local state, remote queues, and
HTTP webhooks.

### WSL2

Inside Ubuntu, install `sudo apt install openssh-client rsync`, then install the
Linux amd64 archive using the Unix steps above. Run the Linux `loaf` inside WSL,
including for projects under `/mnt/c`; do not mix `loaf.exe`. Keep state and
credentials in the Linux home directory, separate from Windows. Linux private
SSH ControlMaster reuse (for both static and cloud targets) works normally
inside WSL2.

### Build from source

Requires Go 1.27.4, Git, OpenSSH, and rsync (the Go version is pinned in
`mise.toml`). The repository is a single Go module (`go.mod`).

```bash
bash scripts/build.sh
export PATH="$PWD/dist:$PATH"
loaf --help
```

`scripts/build.sh` is the complete build entry point: it embeds Linux amd64 and
arm64 runners and produces `dist/loaf` (`dist/loaf.exe` on Windows), a platform
archive, and `loaf_<version>_checksums.txt`. Do not use plain `go install` as a
complete build because it omits embedded runners. Set `VERSION` for an exact
build tag or `LOAF_BUILD_TARGETS` (e.g. `linux/amd64 darwin/arm64 windows/amd64`)
to cross-package. On Windows, run from Git Bash or MSYS2 Bash; `-race` checks
also require a C compiler such as MSYS2 UCRT64 GCC.
