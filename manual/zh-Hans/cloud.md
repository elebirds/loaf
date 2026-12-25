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
2. **算力与预算：** 选择 GPU 型号／卡数、地区（按数据中心分组）、每小时算力上限和等卡时长（`--wait`）。克隆时可保留源机 GPU 规格，或改选卡型、卡数、有序价格池；源机地区和镜像保持不变。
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
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --watch 10m --json

# 多级优先级池抢卡（优先 RTX 4090 <= 2.6，其次 RTX 4090D <= 2.2）：
loaf cloud acquire gpu \
  --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' \
  --region northwest,neimeng \
  --image IMAGE_UUID \
  --wait forever --webhook https://hooks.example/loaf -y

# 固定 `cloud search` 返回的候选（绝不静默替换成其他机器）：
loaf cloud acquire gpu --offer OFFER_ID \
  --image IMAGE_UUID --max-compute-hourly-price 2.50 -y --json
```

`cloud search` 默认只查一次，即使模板设置了租卡等待时间。只有显式指定 `--watch 时长`（大于零，最长 24h）才会持续监测。有卡后也会继续监测，绝不下单。用 `--poll-interval` 调节监测间隔时必须指定 `--watch`。加 `--json` 后，单次查询返回一个对象，监测逐行输出 NDJSON。

两种查询都默认在 `rejected_summary` 中按未入选原因计数。加 `--show-rejected` 后还能在 `rejected` 按报价 ID 查看具体原因；计数仍保留，空映射会省略。

抢卡流程：
- **优先级池匹配：** 按 `--pool` 声明顺序优先匹配高优先级卡型，同级内按每小时算力价格升序排列。同一配置层内 `--pool` 与 `--gpu-model` 不可混用。
- **有界并发核价（标准实例）：** 单次 `cloud search` 最多为 25 个候选核价，并发上限为 5。列表价略超预算的卡型，如果按最高 15% 会员／学生折扣估算能进入预算，仍可入围；最终以实时核价为准，不放宽实际预算上限。
- **扫到即下单：** 写入本地写前 `intent` 收据并对胜出候选执行一次精准下单前核价后立即下单，省去冗余的整页二次重扫。
- **不同别名并发查库存：** 分别获授权的租用命令即使使用同一账号，也可以同时轮询。每个别名同一时间只能有一个租用流程；同账号的下单尝试串行，竞争时可能返回 `CLOUD_BUSY`。每条命令最多租一台实例。
- **高频抖动轮询：** `poll_interval` 默认 **`2s`**（支持最低 `1s`、最高 `10m`），带随机抖动并在 429/5xx 时指数退避。`--wait 0s` 仅尝试一次，指定时长最多等 24h，`--wait forever` 持续等待至成功、取消或遇到错误。AutoDL 持续抢卡须设价格上限。指定 `--offer` 只尝试一次。
- **401 会话静默续期：** 通宵 `--wait forever` 抢卡遇到会话过期且已存登录 SHA-1 摘要时，自动静默换新 Token 并更新本地凭据库（遇 `AUTH_CHALLENGE_REQUIRED` 立即显式报错，绝不死循环）。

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

优先级为 **命令行参数 → 项目模板 → 用户模板 → 默认值**，逐字段独立继承；列表项（`--gpu-model`、`--pool`、`--region`）整体替换低优先级列表。资源模板不设置 `currency`。预算使用人民币十进制字符串表示**整机每小时算力价**，扩容存储单独使用 `--max-storage-daily-price`。

`wait_timeout` 与 `cloud acquire --wait` 的取值相同。即使模板设了 `wait_timeout = "forever"`，本次传 `--wait 10m` 也最多只等十分钟。新建默认只尝试一次，克隆默认等 30 分钟。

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

### 等原机 GPU 开机

```bash
loaf cloud info gpu
loaf cloud start gpu --wait-gpu 2h --wait 2m -i
loaf cloud start --run RUN_ID --wait-gpu forever --max-compute-hourly-price 3.00 --wait 2m -y --json
```

普通按量实例关机后，需要原宿主机同时空出所需的 GPU。`--wait-gpu` 控制受理前等卡的时间。省略或传 `0s` 只尝试一次，指定时长最多等 24h，传 `forever` 则在前台等到开机受理、取消或遇到错误。`--wait-gpu` 与 `--no-gpu` 互斥。`--wait` 单独控制受理后观察电源状态的时间，默认 0s，最长 30m。SSH 可用性另用 `loaf check --target gpu` 验证。

等卡需要整机计算时价上限。用 `-i` 确认当前报价，或传 `--max-compute-hourly-price`。`-y` 需要明确传入上限或设置用户安全上限。Loaf 取较低的上限，在提交前核验实时报价，最终按 AutoDL 开机时的价格计费。等卡只操作原实例，按别名等卡时发现改绑会在提交前退出。平台提供原机余量时先查库存。只有平台明确拒绝且原因为缺卡时，才会再次请求开机。Ctrl+C 停止观察，已受理的开机继续生效。Loaf 不会自动克隆或启动训练。

`--progress=json` 向 stderr 发送进度。`--webhook URL` 通知本次开机结果，事件为 `cloud.start.accepted`、`cloud.start.completed` 或 `cloud.start.failed`。等卡默认沿用用户通知设置，`--webhook ''` 禁用。观察失败时开机仍可能已受理，请查看回执。

### 按原任务开关机

```bash
loaf cloud start --run RUN_ID -i
loaf cloud stop --run RUN_ID --wait 2m -i
```

可用 `loaf status RUN_ID --local` 离线核对原实例和别名改绑情况。在当前项目指定一个任务 ID，沿用提交时绑定的账号、产品和实例，即使别名已改绑也如此。不要同时传别名、实例 ID、`--account` 或 `--product`。按任务关机会立即核实任务已成功、失败或达到运行时限，并检查同一次开机、同一 SSH 用户的其他 Loaf 活动与未完成队列。机器繁忙或无法确认时跳过关机，旧 runner 不支持检查时也会跳过。请另行确认手工启动的进程、其他用户的任务以及检查后新增的工作。关机会影响整台实例，不会自动下载文件。如需等待任务并先拉取成功产物，用 `loaf wait RUN_ID --pull --auto-stop`。

### 设置、延长或取消平台定时关机

普通按量实例可以在抢到新机、克隆或原机开机时加 `--shutdown-after 6h`。倒计时从 Loaf 观察到实例运行、准备设置定时起算。等卡时间不计入，之后的克隆复制、SSH 就绪和下载可能占用这段时间。要在固定时刻关机，用 `--shutdown-at 2030-01-02T23:00:00+08:00`。这些选项仅本次生效，抢机成功不会自动启动任务。直连任务也支持这两个参数，参见[如何选择关机方式](async.md)。

```bash
loaf cloud acquire gpu --image IMAGE_ID --max-compute-hourly-price 3.00 --wait forever --shutdown-after 6h -i
loaf cloud start gpu --wait-gpu 2h --shutdown-after 6h -i
loaf cloud info gpu
loaf cloud stop gpu --after 3h -i
loaf cloud stop gpu --at 2030-01-02T23:00:00+08:00 -i
loaf cloud stop gpu --extend 1h -i
loaf cloud stop gpu --cancel-schedule -i
```

以上是独立示例。`cloud stop gpu` 不带定时参数会立即关机。修改运行中实例的计划时，`--after` 从现在重算，`--at` 设定时刻，`--extend` 在现有时间上顺延，`--cancel-schedule` 只取消平台定时。四选一，不与 `--run` 或 `--wait` 同用。相对时长按整分钟设置，新倒计时至少 2 分钟，向下取整至分钟。绝对时间用带时区且秒为 00 的 RFC3339，至少留 1 分钟。Loaf 会转换为北京时间。开机、抢机或提交任务时不会静默延后已有的更早定时。

平台定时一旦确认，本地退出后仍有效。到点会关闭整台机器，不检查忙闲，也不等待任务或下载。取消平台定时不会撤销任务结束或队列空闲关机。`cloud list/info` 可查看截止时间、剩余时间和按当前时价估算的剩余算力费，存储另计。若开机或创建后定时设置失败，实例可能继续计费。请用返回的实例 ID 核对 `cloud info`，有未确认的定时请求时先用 `cloud reconcile REQUEST`。`cloud bind --request REQUEST` 仅继续绑定，不重设定时，也不要重复购买。

### 新建或克隆时指定总容量

```bash
loaf cloud acquire gpu-copy --clone-from gpu --data-disk 300GB --max-storage-daily-price 2.00 -i
```

普通实例新建或克隆时，`--data-disk 300GB` 指数据盘总容量。目标主机自带 100 GB 时，按 200 GB 付费空间筛选、报价和下单。原有 `--expand-data-disk 200` 仍表示付费部分，二者互斥。目标总容量覆盖模板中的付费容量设置。克隆时目标总量和付费部分都要能容纳源盘，容量无法核实时不会下单。使用 `--wait forever` 或 `--offer` 指定总容量时还需设置每日存储费上限。

### 扩容已有普通按量实例的数据盘

```bash
loaf cloud resize gpu --data-disk 200GB --quote --json
loaf cloud resize gpu --data-disk 200GB -i
loaf cloud resize gpu --data-disk 200GB --max-storage-daily-price 1.20 -y --json
```

第一行只在线查价，确认后任选一种执行方式。`--data-disk` 指目标总容量，含免费额度和已购容量。已有 `acquire --expand-data-disk` 仍按付费扩容量输入。相同容量不重复提交，不支持缩容。非交互变更需要指定扩容后整块付费盘的每日费用上限（元）。Loaf 在提交前复核容量和报价。若仅返回 `accepted` 或结果不明，用 `loaf cloud reconcile REQUEST` 核实原请求。运行中扩盘需重启才能生效。默认只扩盘。可选择扩盘时加 `--restart`，或稍后单独重启。

```bash
loaf cloud resize gpu --data-disk 200GB --restart --wait 3m -i
loaf cloud restart gpu --max-compute-hourly-price 3.00 --wait 3m -i
```

仅在平台确认运行中的实例已扩容后才重启。原机关机、容量相同或扩容未确认时不重启。普通按量实例使用平台原生重启，重启前核实最新时价并通过 SSH 检查 Loaf 活动和队列。请另行确认其他用户和外部程序。机器忙、检查失败或超出价格限制时保留已扩容量，避免再次扩盘。不会先关机再抢卡。`--wait` 默认 0s，最多 30m。`accepted` 仅表示受理，需看到重启过程后恢复运行或开机时间更新才能确认完成。

关机后付费数据盘继续计费，当天按最高容量结算。`cloud list` 最多查询 25 块已关机付费盘的日费，缺失表示价格未知，可用 `cloud info` 单独核实。平台提供数据时，两条命令同时显示原机空闲卡数、付费容量与可扩空间。释放前 3 天、主机下架前 7 天会提示备份。若只有停机时间、创建时间和地区，则按普通实例控制台的保留规则标注预计释放时间，最终以平台为准。

### 无卡救数据（`--no-gpu`）、开关机与销毁实例

```bash
loaf cloud start gpu --wait 2m -y
loaf cloud start gpu --no-gpu --wait 2m -y     # 低价无卡模式开机救数据
loaf cloud stop gpu --wait 2m -y               # 关闭整台实例（不同于 loaf stop 任务）
loaf cloud release gpu -y                      # 永久释放（销毁）实例
```

- 当 `loaf cloud start <alias>` 遇 `NO_STOCK` 时，普通实例优先建议原机等卡。其他 `next_actions` 包括 `loaf cloud start <alias> --no-gpu` 与 `loaf cloud acquire <alias> --clone-from <alias> --replace`。
- `loaf cloud release <alias> -y` 永久销毁云实例；先结束活跃任务并拉回所需产物。Agent 执行 `acquire`、`start`、`stop`、`resize`、`restart`、`release` 前须获得用户明确授权，再同时传 `-y` 与 `--json`。Loaf 在变更前写入本地意图收据。
- 已获关机授权时，直连任务用 `run --auto-stop`；排队任务用 `queue enable --idle-shutdown <时长>` 或 `wait --auto-stop`，详见[关机与队列规则](async.md)。

## 监测、Pro 接口与不确定对账

| 操作 | 行为 |
| --- | --- |
| `cloud search` | 有界的只读库存与报价查询。 |
| `cloud search --watch 10m` | 前台只读监测十分钟。 |
| `cloud acquire <alias>` | 显式授权最多租用一台实例。 |

会话模式 Pro 支持 `westDC3`／`beijingDC2` 数据中心的 `search` 与 `acquire`，可以用 `--gpu-spec-id` 选择规格。租用时还需指定 `--cuda-from`。开发者令牌 Pro 支持 `list`、`info`、`credentials`、`start`、`stop`、`release` 及 `acquire --gpu-spec <uuid> --allow-unquoted`（不突破生效预算上限）。

```bash
loaf cloud requests --json
loaf cloud requests <request-id> --json
loaf cloud reconcile <request-id> --instance <known-instance-id> --json
loaf cloud reconcile <request-id> --no-instance -y --json
```

付费、电源和释放请求前均会在本地 SQLite 写入收据。响应不明时返回 `CLOUD_UNCONFIRMED`（退出码 3）。未对账的下单请求会阻止同账号再次下单；未对账的电源或释放请求会阻止对该实例执行其他生命周期变更。若本次被已有收据阻塞，`error.blocking_request_id` 指出要查的原收据。在 AutoDL 控制台核实结果后，对原请求执行 `cloud reconcile`。

收据处于 `created` 时，实例已创建但尚未绑定，同一个别名即便换账号也不能再次租用。要保留实例，用 `cloud bind --request REQUEST` 续连。若已获释放授权，请使用收据里的**实例 ID**及对应账号和产品；别名可能仍指向旧实例。确认释放后，租用收据会变为 `released`。若从 Loaf 之外删除了实例，执行 `loaf cloud reconcile REQUEST --json`，核实保存的实例确已消失后才标记为 `released`；仍存在则保持 `created`。

## Google Colab 算力管理（双后端：`api` 与 `tun`）

Loaf 支持通过两套显式后端管理 Google Colab 云计算资源（含 Google AI Pro/Ultra
附带的计算点数），且**绝不静默跨后端回退下单**：

- **`api`（`colaboratory.googleapis.com/v1beta`，配置了 GCP 项目时优先）：**
  需要在 GCP 项目中启用 `colaboratory.googleapis.com` 并提供 `--quota-project`
  （或使用自带 quota project 的 `gcloud` ADC）。支持官方 REST 与 LRO 异步操作
  （`operation_id`），中断后可用 `cloud reconcile` 确定性核对。
- **`tun`（`colab.research.google.com/tun/m/*`，零 GCP 配置默认）：**
  无需配置 GCP 项目，可直接导入本地已登录的 `google-colab-cli` 凭据（`--from-colab-cli`）
  或使用个人 Google OAuth2 Desktop 凭证直连，并通过 `/tun/m/ccu-info` 读取剩余
  CCU 余额、每小时消耗速率与可用 GPU/TPU 列表（可用时补充 `v1/user-info`）。

```bash
# 方式 A：通过 gcloud ADC + GCP 项目使用官方 v1beta API
loaf cloud account add ultra-api --provider colab --auth adc --quota-project YOUR_GCP_PROJECT --default

# 方式 B：直接复用本地已登录的 google-colab-cli 凭据（零 GCP 默认走 tun）
loaf cloud login ultra --provider colab --from-colab-cli --default

# 方式 C：零 GCP 配置 OAuth2 登录（默认使用 tun；传入 --quota-project 则默认使用 api）
loaf cloud login ultra --provider colab --oauth-client-file /path/to/client_secret.json --default
loaf cloud login ultra --provider colab --oauth-client-file /path/to/client_secret.json --no-browser

# 查看当前账号可用加速器并做离线预览
loaf cloud catalog gpu --account ultra --json
loaf cloud acquire colab-gpu --pool 'H100,G4,A100,L4' --colab-high-mem --min-ccu-balance 50 --dry-run --json

# 有序降级池安全抢卡（最小轮询 30s，默认 60s，退避上限 10m）
loaf cloud acquire colab-gpu --pool 'H100,G4,A100,L4' --colab-high-mem --min-ccu-balance 50 --wait 30m -y

# 查看运行时列表、Jupyter 内核活跃状态与短期 Proxy Token
loaf cloud list --account ultra
loaf cloud info colab-gpu
loaf cloud credentials colab-gpu --show-token

# 显式限时前台保活（不起隐蔽后台常驻进程）
loaf cloud keepalive colab-gpu --for 30m
loaf cloud keepalive colab-gpu --for 2h --release-on-exit -y

# 用完及时释放（Colab 无关机保盘模式）
loaf cloud release colab-gpu -y
```

Colab 关键安全规则：
- **防封控与熔断**：Colab 强制最小轮询间隔 `30s`（默认 `60s`，指数退避上限 `10m`，连续快速 `503` 触发 `5m` 冷却）。遇到 `CLOUD_ACCOUNT_RESTRICTED`（`outcome=5`）、`CLOUD_QUOTA_EXCEEDED`、`CLOUD_TOO_MANY_INSTANCES`（`HTTP 412`）、`CLOUD_PRECONDITION_FAILED` 或 `CLOUD_QUOTA_PROJECT_DENIED` 会立即熔断退出，绝不继续重试。
- **第一阶段不含 SSH**：Colab 实例通过 HTTPS Runtime Proxy 就绪绑定，不导出到 `loaf machine ssh-config`；`search`/`start`/`stop`/`restart`/`resize`/`--clone-from` 统一返回 `UNSUPPORTED_CAPABILITY`。
