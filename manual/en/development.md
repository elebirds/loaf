# Build and test Loaf

[Home](../../README.md) · [Commands](commands.md) · [简体中文](../zh-Hans/development.md)

Use the Go version pinned in `mise.toml` (1.27.5), Git, Bash, OpenSSH and rsync. On Windows use Git Bash or MSYS2 Bash. Race tests need a C compiler.

```bash
bash scripts/build.sh
export PATH="$PWD/dist:$PATH"
loaf version --json
```

The build embeds both Linux runners and writes the client, archives and checksums to `dist/`. A plain `go install` omits the runners. Override `VERSION` for a specific build identity or set `LOAF_BUILD_TARGETS='linux/amd64 darwin/arm64 windows/amd64'` to cross-package.

## What belongs in Loaf

Keep the ordinary path to one `loaf run`. It checks the machine, deploys the runner, syncs the project, prepares an isolated copy and submits the command. Direct runs need neither a Coordinator nor a database service. Queuing and webhooks are optional.

The host maps run IDs to sessions and decides when to wake an agent. Project code owns experiment logic and retries. Keep workflow graphs, preemption and multi-node scheduling outside Loaf.

## Follow one run through the code

1. `cmd/loaf` wires dependencies. `internal/cli` parses flags, collects optional inline input and renders results in the selected language. `internal/client` connects project, machine, queue and cloud operations to local configuration and transports.
2. `internal/run` freezes a run's target, command and output paths. `internal/sync` selects files. `internal/ssh` uses OpenSSH and rsync to reach `loaf-runner`. Under `<base>/.loaf/<project>/`, `internal/remote` holds one lock while receiving local sources into `cache/`, optionally refreshing `<base>/<project>/` and copying the cache to `runs/<id>/work`. The private `checkout` file records the editable directory's device and inode and, after a source push, the full project ID.
3. Direct launches go to a Supervisor. An enabled machine queue first reserves capacity in SQLite, then its Coordinator dispatches the original ID. Each Supervisor owns a process group and records the outcome before any terminal webhook.
4. The local client follows that ID through [status and wait](guide.md). A waiting process may exit while work continues. See [JSON results](json.md) for submission, execution, query and save outcomes.

For saved run IDs, job keys and bindings start in `internal/task`. Configuration lives in `internal/config`. Queue contracts live in `internal/queue` and the admission ledger in `internal/state/queue`. `cmd/loaf-runner` dispatches Linux control requests and starts Supervisors and Coordinators.

## How the remote runner gets there

Plain `loaf check` only probes the host. Use `loaf check --runner` to test deployment before sending code. On first use Loaf streams the embedded runner over SSH, checks the decompressed length, publishes it atomically at `~/.local/share/loaf/bin/<version>/loaf-runner` and verifies the version. Only an explicit report that gzip is missing triggers an uncompressed upload.

Later submissions check prerequisites and the installed version in one SSH probe. Updating the executable leaves active Supervisors running. File sync and launch are separate operations.

## Persistent state

The first path in each pair is for formal 1.x. The second is for development and prereleases. See [local directories](installation.md) and [upgrade boundaries](upgrading.md).

| Owner | SQLite file | Schema |
| --- | --- | --- |
| Local history and cloud receipts | `<state>/stable-v1/state.db` or `<state>/state-v4/state.db` | 7 |
| Remote project ownership and runs | `<base>/.loaf/<project>/state.sqlite3` | 6 |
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
