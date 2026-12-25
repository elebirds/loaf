# 升级时保留对已有任务的访问

[首页](../../README.zh-Hans.md) · [安装](installation.md) · [English](../en/upgrading.md)

## 使用安装器更新

再次执行[安装命令](installation.md#一条命令安装或更新)，即可覆盖为最新公开发布的稳定版（如需测试预发布／RC，请显式设置 `LOAF_VERSION`）。
安装器不保留旧二进制，也不修改配置、凭据、任务数据库或远端进程。这不会迁移不受支持的开发期历史，下文的正式兼容边界仍然适用。

## 兼容承诺从首个正式 1.0 版本开始

兼容基线是 **`v1.0.0` 正式版**，不包括之前的开发版本或 RC。
更新的正式 `1.x` CLI 支持继续管理较早正式 `1.x` 创建的工作：Run、Job Key、机器队列与云操作收据。原有 Run ID、来源软件版本、机器绑定与冻结的输出选择均保持不变。

从 `v1.0.0` 升级到后续正式 `1.x` 后，在同一项目中直接沿用原 ID：

```bash
loaf status RUN_ID --json
loaf logs RUN_ID
loaf pull RUN_ID
```

停止和清理保持原有的授权与适用条件。旧的兼容正式 Coordinator 可以继续派发原队列，新 CLI 可通过共享操作集查询、控制和提交任务。仅当新功能依赖旧组件不具备的能力时才需显式升级该组件，不影响原有操作。

软件身份与 JSON、wire 和数据库格式独立管理。`loaf status ID --local` 同时展示任务的原始 `version` 和当前 `client_version`，`compatible` 检查格式与系列兼容性，而不是简单比较版本字符串相等。部署仍按版本化路径验证精确的内置 helper；新控制 helper 绝不会热替换或重启运行中的 Supervisor、重发启动或改写保存的 Run 绑定。

该承诺只涵盖更新的正式 `1.x` 客户端管理较早正式 `1.x` 工作；旧客户端读取新格式、降级和跨主版本升级不在承诺范围内。未知格式会被明确拒绝，绝不覆盖原数据。

## 正式状态与开发状态分开

正式 `1.x` 构建在平台 Loaf 状态目录下固定使用 `stable-v1/state.db`。目录名标识受支持的发行系列而非 SQLite schema，普通 `1.x` 更新不会新建空历史。可用 `loaf version --json` 查看当前构建身份。

开发构建与预发布版（包括 `v1.0.0-rc.*`）使用 `state-v4/state.db`，并要求匹配的开发软件身份。v1.0 的 SQLite 布局如下：

- **本地数据库**（`stable-v1/state.db` 或 `state-v4/state.db`）：**schema 7**，4 张表（`meta`、`projects`、`runs`、`cloud_requests`）。
- **远端项目数据库**（`<远端项目>/.loaf-control-v3/state.sqlite3`）：**schema 6**，2 张表（`ownership`、`runs`）。
- **远端机器队列账本**：正式 `1.x` 使用 `~/.local/share/loaf/queue-stable-v1/state.sqlite3`，开发版与 RC 使用 `~/.local/share/loaf/queue-v2/state.sqlite3`。均为 **schema 6**，2 张表（`queue_owner`、`queue_requests`）。

当前构建拒绝打开 schema 5 的开发版队列。请保留原程序，等旧队列任务结束后用原程序禁用队列。确认 Coordinator 退出后，将整个旧 `queue-v2` 目录改名保留，再启用新队列。仅更换项目目录不会更换机器队列。

每个数据库均记录正式或开发兼容系列。把开发库复制到正式目录不会使其成为受支持的正式状态；任何未知系列或 schema 都会在写入前被拒绝。

从开发版切换到正式 `v1.0.0` 时，请使用新的受管远端项目根。正式与开发队列各用独立账本，彼此不协调 GPU 容量；在同一机器启用正式队列前，先让开发队列收尾并退役。Coordinator 仍在使用的账本须保留。

## 从开发版切换到正式版只分界一次

当前构建要求远端项目库使用 schema 6。使用 schema 5 的任务请保留原程序和目录，用原程序管理。新任务可通过 `loaf machine add NAME --ssh HOST --remote-dir '~/loaf-new'` 指定新的远端存储根目录。

`v0.x`、开发构建与 RC 的历史数据不受支持：不提供自动导入、数据库转换、旧版适配器或改绑。替换唯一的开发 CLI 前，请按版本号保留原程序及所需数据，用于收尾、观察、停止或取回存量任务并核对未确认的云端付费操作。正式版历史为空不代表此前的云资源申请未发生。

符合当前 TOML 格式的 `config.toml` 与 `loaf.toml` 可继续读取，已保存凭据不会被删除；若校验提示过时的开发期配置项，移除即可。不要把开发记录搬入正式库，也不要替换运行中的 Supervisor。

## 版本不兼容诊断

`VERSION_MISMATCH` 对不支持的软件配对仍提供 `expected_version` 与 `actual_version`。普通 runner 操作在需要时会自动部署和校验当前内置控制 helper；只读预览不部署。
