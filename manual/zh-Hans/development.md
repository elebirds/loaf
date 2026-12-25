# 构建和测试 Loaf

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/development.md)

使用 `mise.toml` 指定的 Go 1.27.5，并准备 Git、Bash、OpenSSH 和 rsync。Windows 使用 Git Bash 或 MSYS2 Bash。竞态测试还需要 C 编译器。

```bash
bash scripts/build.sh
export PATH="$PWD/dist:$PATH"
loaf version --json
```

构建脚本嵌入两种架构的 Linux 运行程序，在 `dist/` 生成客户端、压缩包和校验文件。单独运行 `go install` 会缺少运行程序。用 `VERSION` 指定构建版本，或用 `LOAF_BUILD_TARGETS='linux/amd64 darwin/arm64 windows/amd64'` 跨平台打包。

## 沿一次提交读代码

1. `cmd/loaf` 组装依赖。`internal/cli` 解析参数、按需收集交互输入并按语言呈现结果。`internal/client` 为项目、机器、队列和云资源操作接入本机配置与传输工具。
2. `internal/run` 固定本次任务的目标、命令和产物路径。`internal/sync` 选择文件。`internal/ssh` 用 OpenSSH 和 rsync 连接 `loaf-runner`。`internal/remote` 从接收文件到 `cache/` 开始持有项目锁，直到完成 `runs/<id>/work` 的独立副本。
3. 直跑任务交给 Supervisor。启用机器队列后，Coordinator 先在 SQLite 中预留容量，再用原 ID 派发。每个 Supervisor 管理一个进程组，先保存结果再发送终态通知。
4. 本机用原 ID [查询或等待](guide.md)。等待进程可以离开，任务继续运行。提交、执行、查询和保存结果的区别见 [JSON 约定](json.md)。

## 持久化状态

同一行有两个路径时，前者供 1.x 正式版使用，后者供开发版和预发布版使用。另见[本机路径](installation.md)与[升级边界](upgrading.md)。

| 用途 | SQLite 文件 | 结构版本 |
| --- | --- | --- |
| 本机历史和云请求回执 | `<state>/stable-v1/state.db` 或 `<state>/state-v4/state.db` | 7 |
| 远端项目归属和任务 | `<project>/.loaf-control-v3/state.sqlite3` | 6 |
| 远端 SSH 用户的机器队列 | `~/.local/share/loaf/` 下的 `queue-stable-v1/state.sqlite3` 或 `queue-v2/state.sqlite3` | 6 |

`internal/state` 使用短事务。传输和进程存续期间使用文件锁。只读查询不会启动任务。

## 验证改动

```bash
go run ./scripts/format.go -- internal/cli
go test ./internal/cli
go tool depguard ./cmd/... ./internal/... ./scripts/... ./tests/...
bash scripts/check.sh
```

对修改的文件使用仓库自带的四空格格式化工具。完整检查还会验证格式，执行 vet、竞态测试、govulncheck 和差异检查。调整 CLI 语法或帮助后重新生成双语命令参考。

```bash
LOAF_UPDATE_MANUAL=1 go test ./internal/cli -run TestCommandReferenceAndExamples
go test ./internal/cli -run 'TestCommandReferenceAndExamples|TestPublicDocumentationLinks|TestPublicJSONContractExamples'
```

进程、文件和传输改动可以用 Docker 集成测试验证。它使用打包后的程序、真实 SSH 与 rsync、临时密钥和 CPU 任务。云平台使用模拟响应。按需选择单项、全套或正式版升级测试。

```bash
bash scripts/integration.sh -run TestProjectRunWaitAndRecovery
bash scripts/integration.sh
LOAF_V1_COMPAT=1 bash scripts/integration.sh
```
