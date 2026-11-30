# 显式使用 AutoDL 资源

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/cloud.md)

## 选择操作

使用直接命令管理云账号和实例：

```bash
loaf cloud login --prompt main --default
loaf cloud list
loaf cloud info INSTANCE_ID
loaf cloud acquire -i
```

`loaf cloud acquire -i` 提供精简的 4 步行内交互流程，用于选择 GPU、镜像与预算（或从已有云机器克隆）。其他云操作均按参数直接执行，必要时单步确认。`loaf cloud --help` 把 `list`、`search`、`acquire` 与实例生命周期等常用命令和 `catalog`、`profile`、`requests`、`reconcile` 等进阶命令分组排列。裸 `loaf cloud` 无论是否带 `-i` 都显示同样的离线帮助。自动化调用使用 `--json`（不可与 `-i` 合用）；Agent 可用 [loaf-cloud Skill](../../skills/loaf-cloud/SKILL.md) 查询资源并执行已获明确授权的实例变更。

`cloud list` 和 `cloud info` 会显示平台提供的 GPU 型号、卡数、整机每小时价格、计费方式和无卡模式标记。以无卡模式启动时，结果仍可能显示实例配置的卡型和卡数。

## 行内交互租卡或克隆（`-i`）

```bash
loaf cloud acquire -i
```

启用 `-i` 后，Loaf 依次运行 4 步轻量化行内交互（命令行参数或 `--profile` 已填项自动跳过）：

1. **模式：** 新建空白实例，或从已有云机器别名克隆（若已指定 `--clone-from` 或尚无云别名则跳过）。
2. **算力与预算：** 选择 GPU 型号／卡数、地区（按数据中心分组）、每小时算力上限和等待策略（`--continuous` 或有限 `--wait`）。克隆时可保留源机 GPU 规格，或改选卡型、卡数、有序价格池；源机地区和镜像保持不变。
3. **环境与别名：** 选择基础镜像或私有镜像（克隆模式自动跳过），确定目标别名，并按需确认 `--replace`／`--release-source`。
4. **复核与确认：** 展示生效条件并在 stderr 打印等价单行 CLI 命令，可选一键保存为个人资源模板，经明确确认后最多下单 1 台实例。

抢卡轮询、克隆拷贝和 SSH 探活期间，Loaf 向 stderr 输出简洁的带时间戳单行进度（`--progress=auto|plain|json|none`）。按 Ctrl+C 取消等待不会关掉已创建的实例。传入 `--yes`、`--dry-run` 或 `--json` 将完全跳过交互提示。

### 发现选项并复用资源模板

```bash
loaf cloud catalog gpu --query 4090
loaf cloud catalog region
loaf cloud catalog image --query PyTorch
loaf cloud catalog image --kind private
loaf cloud account use main
loaf cloud profile list
loaf cloud profile show train
loaf cloud profile save train --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --image IMAGE
loaf cloud profile remove train -y
```

目录查询返回规范 ID（不是实时库存）。标准实例地区与 Pro 数据中心使用不同的 ID。`profile save` 离线将个人偏好写入 `~/.config/loaf/config.toml`（覆盖需 `--replace`）；`profile remove` 只删除个人模板，不影响项目 `loaf.toml` 中的同名模板。

## 高速多级抢卡与自动化

使用 `--pool` 在一条命令里表达有序 GPU／价格优先级池（也可在模板中写 `pool = [...]`）：

```bash
# 离线本地校验：不读凭据、不联网、不分配 ID、不写状态
loaf cloud acquire gpu --profile train --dry-run --json

# 下单前只读查询库存和报价
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --json
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --show-rejected --json

# 多级优先级池抢卡（优先 RTX 4090 <= 2.6，其次 RTX 4090D <= 2.2）：
loaf cloud acquire gpu \
  --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' \
  --region northwest,neimeng \
  --image IMAGE_UUID \
  --continuous --webhook https://hooks.example/loaf -y

# 固定 `cloud search` 返回的候选（绝不静默替换成其他机器）：
loaf cloud acquire gpu --offer OFFER_ID \
  --image IMAGE_UUID --max-compute-hourly-price 2.50 -y --json
```

`cloud search --json` 默认在 `rejected_summary` 中按未入选原因计数。加 `--show-rejected` 后还能在 `rejected` 按报价 ID 查看具体原因；计数仍保留，空映射会省略。

抢卡流程：
- **优先级池匹配：** 按 `--pool` 声明顺序优先匹配高优先级卡型，同级内按每小时算力价格升序排列。同一配置层内 `--pool` 与 `--gpu-model` 不可混用。
- **有界并发核价（标准实例）：** `cloud search` 最多为 25 个候选核价，并发上限为 5。列表价略超预算的卡型，如果按最高 15% 会员／学生折扣估算能进入预算，仍可入围；最终以实时核价为准，不放宽实际预算上限。
- **扫到即下单：** 写入本地写前 `intent` 收据并对胜出候选执行一次精准下单前核价后立即下单，省去冗余的整页二次重扫。
- **不同别名并发查库存：** 分别获授权的租用命令即使使用同一账号，也可以同时轮询。每个别名同一时间只能有一个租用流程；同账号的下单尝试串行，竞争时可能返回 `CLOUD_BUSY`。每条命令最多租一台实例。
- **高频抖动轮询：** `poll_interval` 默认 **`2s`**（支持最低 `1s`、最高 `10m`），带随机抖动并在 429/5xx 时指数退避。`--continuous` 持续等待至成功或取消，`--wait` 最长 24h，`--wait 0s` 仅尝试一次。
- **401 会话静默续期：** 通宵 `--continuous` 抢卡遇到会话过期且已存登录 SHA-1 摘要时，自动静默换新 Token 并更新本地凭据库（遇 `AUTH_CHALLENGE_REQUIRED` 立即显式报错，绝不死循环）。

`cloud acquire --webhook URL` 由前台命令发送结果通知：成功为 `cloud.acquire.ready`，失败为 `cloud.acquire.failed`，有错误码时附带原因。省略时沿用用户 `[notify]` 配置，传 `--webhook ''` 可单次关闭。投递结果不改变租用结果，也不会启动任务。参见 [Webhook 规则](async.md)。

## 账号与凭据

已有静态 SSH 目标无需云账号。使用 AutoDL 时，可通过主账号手机号或 `subuser@master-id` 登录；一次验证会话同时支持普通实例（`standard`）与 Pro（`pro`）：

```bash
loaf cloud login --prompt main --username 'your-subuser@master-id' --default
loaf cloud list --account main
loaf cloud list --account main --product pro
```

选择凭据保存后端（默认 `keyring`，或私有文件模式 `file`，位于 `$XDG_STATE_HOME/loaf/credentials/`，`0700`／`0600` 权限）：

```bash
loaf cloud login --prompt main --credential-store keyring
loaf cloud login --prompt main --credential-store file
```

可在 `~/.config/loaf/config.toml` 中设置新登录默认后端（不可写在项目 `loaf.toml` 中）：

```toml
[cloud]
credential_store = "file"    # 或 "keyring"
```

默认（`--remember-password=true`）保存会话 Token 及 AutoDL SHA-1 密码摘要（等价于密码）以支持自动续期；传 `--remember-password=false` 则仅保存当前会话。主账号遇短信／验证码挑战时返回 `AUTH_CHALLENGE_REQUIRED`，验证后可用 `--verify` 输入短信码。

自动化场景也支持显式环境变量引用（TOML 仅保存变量名）：

```bash
loaf cloud account add autodl-pro --product pro --auth developer --token-env AUTODL_PRO_TOKEN
loaf cloud account add autodl-session --product standard --auth session --token-env AUTODL_WEB_TOKEN
```

## 接入实例、自动探测 `/root/autodl-tmp` 与原生 SSH

```bash
loaf cloud credentials <instance-id>            # 默认隐藏密码，--show-password 才显示
loaf cloud bind gpu --instance <instance-id>
loaf machine use gpu
loaf machine ssh-config --write                 # 打通原生 `ssh gpu`、VS Code Remote、Cursor
loaf ssh --target gpu                           # 通过内存 askpass 自动免密登录
```

- **自动探测 `/root/autodl-tmp`：** 首次 SSH 探活成功且未显式指定 `--remote-dir` 时，Loaf 自动探测 `/root/autodl-tmp` 是否可写，并将其设为 `remote_base = "/root/autodl-tmp/loaf/projects"`，避免写爆 30 GB 系统盘。
- **Loaf 免输入密码：** 云连接首次默认使用 OpenSSH `accept-new`，优先密钥认证，并通过进程内私有 askpass 自动提供实例密码（包括交互式 `loaf ssh`）。密码不会落盘或打印。
- **绑定时授权公钥：** SSH 就绪后，`cloud bind` 按 `id_ed25519.pub`、`id_ecdsa.pub`、`id_rsa.pub` 的顺序查找首个可用本地公钥，尝试将其追加到远端用户的 `~/.ssh/authorized_keys`（已有相同行则不重复写入）。`ssh_key_authorized: true` 表示公钥已就位，持有对应私钥的原生客户端无需输入实例密码。没有公钥或写入失败时，绑定仍可成功。
- **导出原生 SSH 主机：** `loaf machine ssh-config --write` 生成 `~/.ssh/config.d/loaf`，并在 `~/.ssh/config` 中加入一次 `Include`。VS Code Remote、Cursor 和原生 `ssh`／`scp` 通过 `loaf __ssh-proxy <alias>` 解析当前实例。代理按实例缓存主机、端口与用户名 30 秒，不保存密码；缓存的地址连不上时会重新查询。`machine remove <alias>` 会从已有导出文件中移除对应 `Host` 块，不会释放实例。
- **私有 ControlMaster：** Unix／macOS／WSL2 为每个目标复用命令级私有 OpenSSH 主连接，贯穿探活、Runner RPC 与 rsync。
- **失败断点续连（不重租）：** 若实例已创建但 SSH 就绪超时，用原请求 ID 续连即可：
  ```bash
  loaf cloud bind --request <request-id>
  ```

## 资源条件、模板与安全上限

在项目 `loaf.toml`（`[resources.<name>]`）或用户 `config.toml`（`[resources.<name>]`、`[cloud.defaults]`）中复用条件：

```toml
[resources.train]
pool = ["RTX 4090<=2.6", "RTX 4090D<=2.2"]
gpu_count = 1
min_gpu_memory_gib = 24       # 单卡显存下限
min_memory_gib = 32
regions = ["northwest-region", "neimeng-region"]
wait_timeout = "30m"
poll_interval = "2s"

[resources.train.autodl]
image = "your-image-uuid"
```

优先级为 **命令行参数 → 项目模板 → 用户模板 → 默认值**，逐字段独立继承；列表项（`--gpu-model`、`--pool`、`--region`）整体替换低优先级列表。预算使用人民币十进制字符串表示**整机每小时算力价**，扩容存储单独使用 `--max-storage-daily-price`。

在 `~/.config/loaf/config.toml` 中可设置个人安全上限，项目配置与命令行均无法突破：

```toml
[cloud.safety]
max_compute_hourly_price = "3.00"
currency = "CNY"
```

## 原位克隆换卡、无卡开机与实例释放

### 原位克隆换卡，保留源实例（`--clone-from --replace`）

已有已关机实例因原宿主机无卡无法启动时，直接在同区域克隆系统盘与数据盘并接管别名：

```bash
loaf cloud acquire gpu --clone-from gpu --replace \
  --max-compute-hourly-price 3.00 --ready-timeout 30m -y
```

- **完整继承源规格：** 未显式覆盖时自动继承源机的 `gpu_model`、`gpu_count`、`region`、镜像与数据盘扩容配置（可换卡型／池或调大 `--expand-data-disk`）。
- **原位接管（`--replace`）：** 数据盘拷贝完成且 SSH 就绪后，才把别名 `gpu` 切换到新实例，并刷新已有且可写的 `~/.ssh/config.d/loaf`。就绪失败时别名不变，历史任务始终保留原实例绑定。
- **释放源机（`--release-source`）：** 仅在单独获准销毁源实例时使用。新机数据盘拷贝成功且 SSH 就绪后才会释放旧实例，结果在 `source_release` 中附带释放收据。
- **支持大盘拷贝时长：** 克隆 `--ready-timeout` 上限放宽至 **`2h`**（指定 `--clone-from` 时默认 `30m`，新建实例默认 `5m`，超大盘可设 `1h`），清晰区分 `starting`、`copying`（带停滞检测）和 `connecting` 阶段；超时后可用 `loaf cloud bind gpu --request <request-id> --ready-timeout 1h` 续等。
- 克隆后，账本没有未完成工作时，`queue list` 或 `queue enable` 可接管账本；否则在克隆机上用 `queue reset` 关闭旧机遗留的未完成请求，而不是重放它们。详见[队列说明](async.md)。

### 无卡救数据（`--no-gpu`）、开关机与销毁实例

```bash
loaf cloud start gpu --wait 2m -y
loaf cloud start gpu --no-gpu --wait 2m -y     # 低价无卡模式开机救数据
loaf cloud stop gpu --wait 2m -y               # 关闭整台实例（不同于 loaf stop 任务）
loaf cloud release gpu -y                      # 永久释放（销毁）实例
```

- 当 `loaf cloud start <alias>` 遇 `NO_STOCK` 时，Loaf 自动返回两条结构化 `next_actions`：`loaf cloud start <alias> --no-gpu` 与 `loaf cloud acquire <alias> --clone-from <alias> --replace`。
- `loaf cloud release <alias> -y` 永久销毁云实例；先结束活跃任务并拉回所需产物。Agent 执行 `acquire`、`start`、`stop`、`release` 前须获得用户明确授权，再同时传 `-y` 与 `--json`。Loaf 在变更前写入本地意图收据。
- 已获关机授权时，直连任务用 `run --auto-stop`；排队任务用 `queue enable --idle-shutdown <时长>` 或 `wait --auto-stop`，详见[关机与队列规则](async.md)。

## 监测、Pro 接口与不确定对账

| 操作 | 行为 |
| --- | --- |
| `cloud search` | 有界的只读库存与报价查询。 |
| `cloud watch` | 前台只读监测（需指定 `--wait`），绝不下单。 |
| `cloud acquire <alias>` | 显式授权最多租用一台实例。 |

会话模式 Pro 支持 `westDC3`／`beijingDC2` 数据中心的 `search`、`watch` 与 `acquire`（配合 `--gpu-spec-id` 和 `--cuda-from`）。开发者令牌 Pro 支持 `list`、`info`、`credentials`、`start`、`stop`、`release` 及 `acquire --gpu-spec <uuid> --allow-unquoted`（不突破生效预算上限）。

```bash
loaf cloud requests --json
loaf cloud requests <request-id> --json
loaf cloud reconcile <request-id> --instance <known-instance-id> --json
loaf cloud reconcile <request-id> --no-instance -y --json
```

付费、电源和释放请求前均会在本地 SQLite 写入收据。响应不明时返回 `CLOUD_UNCONFIRMED`（退出码 3）。未对账的下单请求会阻止同账号再次下单；未对账的电源或释放请求会阻止对该实例执行其他生命周期变更。若本次被已有收据阻塞，`error.blocking_request_id` 指出要查的原收据。在 AutoDL 控制台核实结果后，对原请求执行 `cloud reconcile`。

收据处于 `created` 时，实例已创建但尚未绑定，同一个别名即便换账号也不能再次租用。要保留实例，用 `cloud bind --request REQUEST` 续连。若已获释放授权，请使用收据里的**实例 ID**及对应账号和产品；别名可能仍指向旧实例。确认释放后，租用收据会变为 `released`。若从 Loaf 之外删除了实例，执行 `loaf cloud reconcile REQUEST --json`，核实保存的实例确已消失后才标记为 `released`；仍存在则保持 `created`。
