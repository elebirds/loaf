# 找卡或管理已有实例

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/cloud.md)

普通 SSH 机器无需云账号。有实例时先查原机。租用可能产生费用，每次命令最多创建一台实例。抢卡在前台运行，成功后由你决定何时提交任务。

## 登录 AutoDL

```bash
loaf cloud login --prompt main --default
loaf cloud list
loaf cloud info INSTANCE
```

支持手机号和 `subuser@master-id`。用 `--account` 选账号，用 `--product standard` 或 `--product pro` 选产品。会话登录可用于两种产品。凭据默认保存到系统钥匙串，使用私有文件需显式选择 `--credential-store file`。会话令牌和保存的密码摘要都要保密。`--remember-password=false` 仅保存当前会话。遇到验证挑战时先完成验证，再按提示使用 `--verify`。

无人值守时可用 `cloud account add NAME --product pro --auth developer --token-env NAME_OF_VARIABLE` 引用环境变量。Pro 会话接口用 `--gpu-spec-id` 选卡，开发者令牌接口使用 `--gpu-spec UUID`。新建 Pro 实例还要指定 `--cuda-from`。无法报价时需显式允许 `--allow-unquoted`，已有价格上限仍然生效。可用参数见 `loaf help cloud acquire --json`。

## 等原机 GPU 开机

```bash
loaf cloud info gpu
loaf cloud start gpu --wait-gpu 2h --max-compute-hourly-price 3.00 --wait 2m -i
```

对已关机的普通按量实例，两段等待各有用途。

- `--wait-gpu` 在原机等卡。省略或设为 `0s` 只试一次。限时最多 24 小时，也可用 `forever`。等卡需用 `-i` 确认报价或给出价格上限。请换成自己的预算。取数据时可单独用 `--no-gpu` 无卡开机，与等卡选项互斥。
- `--wait` 控制平台受理开机后观察多久，默认 `0s`，最长 `30m`。中断观察不会撤销已受理的开机。另用 `loaf check --target gpu` 核对 SSH 是否就绪。

普通实例带卡开机遇到 `NO_STOCK`，可在已授权的预算内用 `--wait-gpu` 等原机有卡。克隆会另开一台计费实例。

### 按任务 ID 开关原机

在任意目录执行 `loaf status RUN_ID --local --json`，再回到 `data.project_root` 指向的原项目，执行 `loaf cloud start --run RUN_ID -i` 或 `loaf cloud stop --run RUN_ID -i`。省略别名、账号和产品。即使别名已改绑，命令仍按任务保存的实例操作。

关机前会核对任务结果、机器是否重启过和当前是否空闲。`RUN_BOOT_CHANGED` 表示无法确认机器仍处于任务运行时的那次开机。遇到这个错误或 `RUN_NOT_ELIGIBLE`、`MACHINE_NOT_IDLE`、`SHUTDOWN_UNVERIFIED` 时，先核对原实例和当前任务。不要改用别名绕过关机检查。

## 只查库存

```bash
loaf cloud catalog gpu --query 4090
loaf cloud catalog region
loaf cloud catalog image --query PyTorch
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --show-rejected
loaf cloud search --gpu-model 'RTX 4090' --watch 10m --json
```

AutoDL 标准版默认在公开地区搜索和租用。用 `--region` 或资源配置指定地区 ID，也可选择有权限使用的企业区。传入空列表会清除已配置的地区，恢复公开地区默认值。

单次搜索查完就返回。监测会一直持续到指定时限，最长 24 小时，有卡后也会继续。两者都不会下单。示例按卡型声明顺序选择，优先满足第一档，同档优先选整机时价更低的报价。硬件参数未知时无法满足对应下限。

所有候选询价都失败时，Loaf 会返回平台错误。部分询价失败时，仍可使用其他符合条件的有效报价。等待期间若平台确认刚刚售罄，Loaf 会继续查询。

## 租一台实例

用 `loaf cloud acquire -i` 选择新建或克隆，再选卡型、数量、地区、预算和等卡时间。新建时还可选择镜像和机器别名。确认下单前，Loaf 会显示等价命令，也可以把这些选择存为个人模板。已确定的条件可以直接写成参数，其余部分由 Loaf 提问。

自动化时先确定别名和镜像，离线预览计划。

```bash
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --image IMAGE --wait 30m --dry-run --json
```

`--dry-run` 不调用平台。获得下单授权后移除它并加 `-y`。核对整机每小时算力价格上限，单位为人民币，付费存储另设每日上限。

`PRICE_LIMIT_EXCEEDED` 表示报价超过上限，`PRICE_UNVERIFIABLE` 表示无法核实价格。先核对实时报价和计费单位，未经授权不要放宽价格限制。

`--wait 0s` 只试一次，指定时长可以限时，`--wait forever` 持续等卡，必须设置价格上限。中断等待不会关闭已创建的实例。没收到结果时，先[核对原请求](#核对原请求)再决定下一步。

AutoDL 默认每 2 秒查询，最短 1 秒，遇到限流会退避。只接受指定报价时，使用 `--offer OFFER_ID` 并设置算力价格上限，省略 `--wait`。Loaf 只尝试这份报价一次。使用 `--offer` 或 `--wait forever` 且指定磁盘容量或扩容量时，还要传 `--max-storage-daily-price`。

前台进程按个人[通知设置](async.md#可选-http-通知)发送 `cloud.acquire.ready` 或 `cloud.acquire.failed`。用 `--webhook URL` 指定地址，用 `--webhook ''` 关闭本次通知。改用其他地址时，Loaf 不会转发原地址的 Bearer 令牌。

### 复用条件

将命名模板放在项目 `loaf.toml` 或个人 `config.toml`，把镜像换成真实 ID。

```toml
[resources.train]
pool = ["RTX 4090<=2.6", "RTX 4090D<=2.2"]
gpu_count = 1
min_gpu_memory_gib = 24
wait_timeout = "30m"

[resources.train.autodl]
image = "IMAGE"
```

用 `loaf cloud profile show train` 检查，提交时加 `--profile train`。逐项优先采用命令行、项目、个人设置和默认值。列表整体替换，同一层的 `pool` 与 `gpu_model` 二选一。个人 `[cloud.safety]` 下的 `max_compute_hourly_price = "3.00"` 和 `currency = "CNY"` 可设置不可突破的上限。

### 连接或克隆

新租实例就绪后通常会绑定别名。绑定已有实例时用实例 ID。

```bash
loaf cloud bind gpu --instance INSTANCE
loaf machine use gpu
loaf check
loaf ssh
```

首次绑定 AutoDL 时，若可写，优先使用 `/root/autodl-tmp/loaf/projects`，并尝试安装本机默认公钥。原生 SSH 和 IDE 的接入步骤见[在编辑器中连接远端机器](guide.md#在编辑器中连接远端机器)。保持 `cloud credentials` 的默认脱敏设置。

`loaf cloud acquire gpu-copy --clone-from gpu -i` 从已关机实例克隆，沿用源账号、区域、镜像和磁盘约束，未指定卡型和数量时也从源实例继承。默认等卡 30 分钟。`--replace` 在复制完成且 SSH 就绪后才切换现有别名。旧任务保留原绑定。`--release-source` 会在成功后永久销毁源实例，需单独授权。

`--wait` 控制等卡时间。创建成功后，`--ready-timeout` 控制等待就绪的时间，新建默认 5 分钟，克隆默认 30 分钟，克隆最长可设 2 小时。大盘复制未完成就超时时，用 `loaf cloud bind --request REQUEST --ready-timeout 1h` 续连。此时实例可能已经计费。

## 磁盘、电源和定时

```bash
loaf cloud resize gpu --data-disk 200GB --quote --json
loaf cloud resize gpu --data-disk 200GB -i
```

`--data-disk` 表示包含免费额度的目标总容量。新建和克隆也可用 `--expand-data-disk` 指定付费扩容量。例如免费 100 GB 时，`--data-disk 300GB` 与 `--expand-data-disk 200` 都表示额外付费 200 GB，二选一。已有磁盘只支持扩容。非交互变更需用 `--max-storage-daily-price` 限制扩容后整块付费盘的每日费用。提交前核对报价和实例 ID。关机后付费盘仍可能按日计费。

运行中的普通按量实例可能需要重启才能应用扩容。另行授权 `--restart`，或稍后执行 `cloud restart gpu --wait 3m -i`。先检查其他用户和外部任务。`accepted` 只表示平台已受理。分别核实新总容量和重启结果。若扩容成功而重启失败，只处理重启问题。

| 目的 | 命令或选项 |
| --- | --- |
| 关闭整台机器 | `loaf cloud stop gpu -i` |
| 按已完成任务操作原机 | `loaf cloud stop --run RUN_ID -i`，关机前检查 Loaf 活动 |
| 为普通按量实例设置截止时间 | 租用、开机或直跑时加 `--shutdown-after 6h`，或用 `--shutdown-at` 指定带时区的 RFC 3339 时间，精确到分钟 |
| 调整已有定时 | `loaf cloud stop gpu --after 3h -i`。也可将 `--after 3h` 换成 `--at TIMESTAMP`、`--extend 1h` 或 `--cancel-schedule` |
| 永久销毁实例 | 先备份结果并确认实例 ID，再执行 `loaf cloud release INSTANCE -i` |

**不带定时选项的 `cloud stop` 会立即关机。** 编辑定时时省略 `--run` 和 `--wait`。`--after` 从现在起算，至少两分钟，按整分钟填写。`--at` 替换截止时间，`--extend` 在原截止时间上追加，`--cancel-schedule` 只移除平台定时。租用、开机和运行任务时不会自动推迟已有的更早定时。

已确认的定时在断线后仍生效，可能中断所有任务和下载。即使启动任务失败，也要用实例 ID 查 `cloud info`，用定时自己的请求 ID 对账。续连不会重新设置定时。条件关机见[队列与任务策略](async.md)。

## 核对原请求

保留请求、账号、产品和实例 ID。丢失响应时可能已经开始计费。遇到 `CLOUD_UNCONFIRMED` 或退出码 3，查看收据，若有 `error.blocking_request_id` 则使用它。在平台核实后对原请求进行对账。

```bash
loaf cloud requests REQUEST --json
loaf cloud list --account ACCOUNT --product PRODUCT --limit 1000 --json
loaf cloud reconcile REQUEST --instance INSTANCE --json
```

- AutoDL 可能在 HTTP 200 响应中返回业务错误。查看 `error.provider_code` 和 `error.provider_message`，也可在原请求收据的 `data` 中查看同名字段。若 Loaf 报告 `CLOUD_UNCONFIRMED`，仍有可能已开始计费。用原账号和产品查询，检查 `data.complete` 并比对实例 ID。单次列表中没有新实例不足以证明创建失败。
- 下单结果不明时，同一账号再次下单可能被阻止。电源或释放请求不明时，受影响的是该实例后续的变更。
- 如果首次保存本地收据失败，`cloud acquire` 返回 `not_created`、零次尝试和空请求 ID。本次订单未发送，修复本地存储问题后再试。
- 若 `error.stage=save_acquisition`，平台已创建实例，本地收据可能仍是 `intent`。保留请求和实例两个 ID，恢复本地写入后执行建议的 `cloud reconcile REQUEST --instance INSTANCE`。保存成功后再执行返回的绑定命令。若申请过定时关机，还要单独核实定时器。
- 已保存的 `created` 收据会为该实例保留别名，直到绑定或释放。用 `loaf cloud bind --request REQUEST --json` 续连。若已获授权销毁，使用收据上的实例 ID、账号和产品，旧别名可能仍指向其他机器。若已在平台销毁，用 `loaf cloud reconcile REQUEST --json` 核实实例是否仍存在。
- 磁盘、电源、定时或释放操作待确认时，对各自的请求执行 `cloud reconcile REQUEST`，核实后再做变更。
- 仅在确认没有创建实例并获得授权后使用 `--no-instance -y`。结果不明时切勿重新下单。

## Google Colab

两种账号路径选一种。`api` 后端使用配额项目，支持应用默认凭据。`tun` 后端可复用 Colab CLI 登录，也可用 `--oauth-client-file FILE` 完成 OAuth 登录。

```bash
loaf cloud account add ultra-api --provider colab --auth adc --quota-project PROJECT
loaf cloud login ultra --provider colab --from-colab-cli
```

以 `ultra` 为例，先用 `loaf cloud catalog gpu --account ultra` 查看可用卡型。用 `loaf cloud acquire notebook --account ultra --pool 'H100,G4,A100,L4' --colab-high-mem --min-ccu-balance 50 --wait 30m --dry-run --json` 预览。消耗算力单位前需获得授权。默认每 60 秒查询，最短 30 秒。遇到配额、账号或前置条件错误，先解决原因再尝试。

Colab 绑定短期 HTTPS 代理，暂不支持 SSH 执行或导出。代理令牌需保密。`cloud info notebook` 查询内核，`cloud keepalive notebook --for 30m` 限时前台保活，`cloud release notebook -i` 用于授权后销毁。`--release-on-exit` 授权在保活结束时销毁运行时，先保存结果。Colab 没有关机保盘模式。
