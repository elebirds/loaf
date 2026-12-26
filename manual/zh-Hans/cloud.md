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

无人值守时可用 `cloud account add NAME --product pro --auth developer --token-env NAME_OF_VARIABLE` 引用环境变量。会话接口与开发者接口的能力不同，选择产品参数前查 `loaf help cloud acquire --json`。

## 等原机 GPU 开机

```bash
loaf cloud info gpu
loaf cloud start gpu --wait-gpu 2h --max-compute-hourly-price 3.00 --wait 2m -i
```

对于已关机的普通按量实例，`--wait-gpu` 限制前台等卡时间，`--wait` 控制平台受理开机后观察多久。请换成自己的价格上限。可用 `--run RUN_ID` 代替别名，操作任务原来绑定的机器。无卡时可继续等，或另行决定是否用 `--no-gpu` 开机取数据、付费克隆换机。

## 只查库存

```bash
loaf cloud catalog gpu --query 4090
loaf cloud catalog region
loaf cloud catalog image --query PyTorch
loaf cloud search --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --show-rejected
loaf cloud search --gpu-model 'RTX 4090' --watch 10m --json
```

单次搜索查完就返回。监测会一直持续到指定时限，最长 24 小时，有卡后也会继续。两者都不会下单。示例按卡型声明顺序选择，优先满足第一档，同档优先选整机时价更低的报价。硬件参数未知时无法满足对应下限。

## 租一台实例

用 `loaf cloud acquire -i` 选择新建或克隆，再选卡型、数量、地区、预算和等卡时间。新建时还可选择镜像和机器别名。确认下单前，Loaf 会显示等价命令，也可以把这些选择存为个人模板。已确定的条件可以直接写成参数，其余部分由 Loaf 提问。

自动化时先确定别名和镜像，离线预览计划。

```bash
loaf cloud acquire gpu --pool 'RTX 4090<=2.6,RTX 4090D<=2.2' --image IMAGE --wait 30m --dry-run --json
```

`--dry-run` 不调用平台。获得下单授权后移除它并加 `-y`。核对整机每小时算力价格上限，单位为人民币，付费存储另设每日上限。

`--wait 0s` 只试一次，指定时长可以限时，`--wait forever` 持续等卡，必须设置价格上限。中断等待不会关闭已创建的实例。没收到结果时，先[核对原请求](#核对原请求)再决定下一步。

AutoDL 默认每 2 秒查询，最短 1 秒，遇到限流会退避。用 `--offer OFFER_ID` 固定单一候选。可用 `--webhook URL` 让前台命令发送租用成功或失败通知。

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

`loaf cloud acquire gpu-copy --clone-from gpu -i` 从已关机实例克隆，沿用源账号、区域、镜像和磁盘约束，默认等卡 30 分钟。`--replace` 在复制完成且 SSH 就绪后才切换现有别名。旧任务保留原绑定。`--release-source` 会在成功后永久销毁源实例，需单独授权。

## 磁盘、电源和定时

```bash
loaf cloud resize gpu --data-disk 200GB --quote --json
loaf cloud resize gpu --data-disk 200GB -i
```

`--data-disk` 表示包含免费额度的目标总容量。新建和克隆也可用 `--expand-data-disk` 指定付费扩容量。已有磁盘只支持扩容。非交互变更需用 `--max-storage-daily-price` 限制扩容后整块付费盘的每日费用。提交前核对报价和实例 ID。关机后付费盘仍可能按日计费。

运行中的普通按量实例可能需要重启才能应用扩容。另行授权 `--restart`，或稍后执行 `cloud restart gpu --wait 3m -i`。先检查其他用户和外部任务。若扩容成功而重启失败，只处理重启问题。

| 目的 | 命令或选项 |
| --- | --- |
| 关闭整台机器 | `loaf cloud stop gpu -i` |
| 按已完成任务操作原机 | `loaf cloud stop --run RUN_ID -i`，关机前检查 Loaf 活动 |
| 为普通按量实例设置截止时间 | 租用、开机或直跑时加 `--shutdown-after 6h`，或用 `--shutdown-at` 指定带时区的 RFC 3339 时间，精确到分钟 |
| 调整已有定时 | 在 `cloud stop gpu` 后加 `--after 3h`、`--at TIMESTAMP`、`--extend 1h`、`--cancel-schedule` 中的一项 |
| 永久销毁实例 | 先备份结果并确认实例 ID，再执行 `loaf cloud release INSTANCE -i` |

平台定时可能中断所有任务和下载。即使任务没启动，也要用 `cloud info` 和定时收据核实。不带定时编辑选项的 `cloud stop` 会立即关机。条件关机见[队列与任务策略](async.md)。

## 核对原请求

保留请求、账号、产品和实例 ID。丢失响应时可能已经开始计费。遇到 `CLOUD_UNCONFIRMED` 或退出码 3，查看收据，若有 `error.blocking_request_id` 则使用它。在平台核实后对原请求进行对账。

```bash
loaf cloud requests REQUEST --json
loaf cloud reconcile REQUEST --instance INSTANCE --json
```

- `created` 表示实例已创建。用 `loaf cloud bind --request REQUEST --json` 续连，旧别名可能仍指向其他机器。
- 磁盘、电源、定时或释放操作待确认时，对各自的请求执行 `cloud reconcile REQUEST`，核实后再做变更。
- 仅在确认没有创建实例并获得授权后使用 `--no-instance -y`。结果不明时切勿重新下单。

## Google Colab

两种账号路径选一种。`api` 后端使用配额项目，支持应用默认凭据。`tun` 后端可复用 Colab CLI 登录，也可用 `--oauth-client-file FILE` 完成 OAuth 登录。

```bash
loaf cloud account add ultra-api --provider colab --auth adc --quota-project PROJECT
loaf cloud login ultra --provider colab --from-colab-cli
```

以 `ultra` 为例，先用 `loaf cloud catalog gpu --account ultra` 查看可用卡型。用 `loaf cloud acquire notebook --account ultra --pool 'H100,G4,A100,L4' --colab-high-mem --min-ccu-balance 50 --wait 30m --dry-run --json` 预览。消耗算力单位前需获得授权。默认每 60 秒查询，最短 30 秒。遇到配额、账号或前置条件错误，先解决原因再尝试。

Colab 绑定短期 HTTPS 代理，暂不支持 SSH 执行或导出。代理令牌需保密。`cloud info notebook` 查询内核，`cloud keepalive notebook --for 30m` 限时前台保活，`cloud release notebook` 用于授权后销毁。Colab 没有关机保盘模式。
