# Build and test Loaf

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/development.md)

Use the Go version pinned in `mise.toml` (1.27.5), Git, Bash, OpenSSH and rsync. On Windows use Git Bash or MSYS2 Bash. Race tests need a C compiler.

```bash
bash scripts/build.sh
export PATH="$PWD/dist:$PATH"
loaf version --json
```

The build embeds both Linux runners and writes the client, archives and checksums to `dist/`. A plain `go install` omits the runners. Override `VERSION` for a specific build identity or set `LOAF_BUILD_TARGETS='linux/amd64 darwin/arm64 windows/amd64'` to cross-package.

## Follow one run through the code

1. `cmd/loaf` wires dependencies. `internal/cli` parses flags, collects optional inline input and renders results in the selected language. `internal/client` connects project, machine, queue and cloud operations to local configuration and transports.
2. `internal/run` freezes a run's target, command and output paths. `internal/sync` selects files. `internal/ssh` uses OpenSSH and rsync to reach `loaf-runner`. Remote code in `internal/remote` holds the project lock from receipt into `cache/` through the independent copy at `runs/<id>/work`.
3. Direct launches go to a Supervisor. An enabled machine queue first reserves capacity in SQLite, then its Coordinator dispatches the original ID. Each Supervisor owns a process group and records the outcome before any terminal webhook.
4. The local client follows that ID through [status and wait](guide.md). A waiting process may exit while work continues. See [JSON results](json.md) for submission, execution, query and save outcomes.

## Persistent state

The first path in each pair is for formal 1.x. The second is for development and prereleases. See [local directories](installation.md) and [upgrade boundaries](upgrading.md).

| Owner | SQLite file | Schema |
| --- | --- | --- |
| Local history and cloud receipts | `<state>/stable-v1/state.db` or `<state>/state-v4/state.db` | 7 |
| Remote project ownership and runs | `<project>/.loaf-control-v3/state.sqlite3` | 6 |
| Remote SSH user's machine queue | Under `~/.local/share/loaf/` in `queue-stable-v1/state.sqlite3` or `queue-v2/state.sqlite3` | 6 |

`internal/state` uses short transactions. File locks span transfers and process lifetimes. Read-only queries never start work.

## Check a change

```bash
go run ./scripts/format.go -- internal/cli
go test ./internal/cli
go tool depguard ./cmd/... ./internal/... ./scripts/... ./tests/...
bash scripts/check.sh
```

Use the repository's four-space formatter on the files you edited. The full check adds formatting validation, vet, race tests, govulncheck and a diff check. After editing CLI grammar or help, regenerate both command references.

```bash
LOAF_UPDATE_MANUAL=1 go test ./internal/cli -run TestCommandReferenceAndExamples
go test ./internal/cli -run 'TestCommandReferenceAndExamples|TestPublicDocumentationLinks|TestPublicJSONContractExamples'
```

For process, file or transport changes the Docker suite runs packaged binaries, real SSH and rsync, temporary keys and CPU workloads. Provider tests use simulated responses. Select one test, the full suite or the formal upgrade check as needed.

```bash
bash scripts/integration.sh -run TestProjectRunWaitAndRecovery
bash scripts/integration.sh
LOAF_V1_COMPAT=1 bash scripts/integration.sh
```
