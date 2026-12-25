# 命令与最简用法

[首页](../../README.zh-Hans.md) · [使用指南](guide.md) · [English](../en/commands.md)

由 CLI 声明生成。示例中的别名、ID、主机与环境变量引用为占位值。云调用需已配置适用账号与资源条件，变更仍须明确授权和确认，详见[云资源前提](cloud.md)。添加 `--json` 获取非交互结构化结果；原生 `ssh` 和 `forward` 除外。Agent 后续操作应明确填写任务 ID。

## 全局选项

| 选项 | 类型 | 用途 |
| --- | --- | --- |
| `--lang` | `string` | 界面语言：auto、en 或 zh-Hans。 |
| `--json` | `bool` | 输出 JSON；exec、logs -f 和 cloud watch 使用 NDJSON。 |
| `--interactive` | `bool` | 允许按需补齐当前命令的输入和确认；提示需要终端，不可与 --json 合用。 |
| `--trace` | `bool` | 为有限命令报告脱敏 SSH 阶段耗时及连接／重试计数。 |
| `--target` | `string` | 覆盖当前项目的目标别名。 |
| `--help` | `bool` | 显示帮助。 |
| `--version` | `bool` | 显示构建版本。 |

## 实验与项目文件

| 命令 | 最简调用 | 用途 |
| --- | --- | --- |
| `loaf run` | `loaf run -- python3 train.py` | 同步项目并启动可找回的后台任务。 |
| `loaf status` | `loaf status` | 查询指定任务或列出当前项目最近的任务。 |
| `loaf logs` | `loaf logs` | 读取有限日志尾部或持续查看任务日志。 |
| `loaf stop` | `loaf stop` | 停止最近的任务、指定 ID 的任务，或匹配全部给定标签的任务。 |
| `loaf inspect` | `loaf inspect --job-key pilot/a/1` | 离线查看已保存任务的详情。 |
| `loaf outputs` | `loaf outputs` | 查看任务的输出文件。 |
| `loaf wait` | `loaf wait --tag experiment` | 等待选定任务完成。 |
| `loaf pull` | `loaf pull` | 下载已保存任务的选定输出。 |
| `loaf clean` | `loaf clean r_example --dry-run` | 清理已结束任务的远端数据。 |
| `loaf sync` | `loaf sync --dry-run` | 将当前工作源码同步到受管远端缓存。 |
| `loaf upload` | `loaf upload ./weights checkpoints` | 将本地文件或目录中的内容上传到已声明的共享目录。 |
| `loaf queue` | `loaf queue` | 将任务加入可选的单机 FIFO 队列。 |
| `loaf queue list` | `loaf queue list` | 列出所选机器的队列和共享并发额度。 |
| `loaf queue enable` | `loaf queue enable --slots 1` | 显式启用固定并发额度的 FIFO 派发。 |
| `loaf queue pause` | `loaf queue pause` | 暂停新派发，运行中任务继续。 |
| `loaf queue resume` | `loaf queue resume` | 从持久队列恢复派发。 |
| `loaf queue reset` | `loaf queue reset` | 重置孤立或克隆迁移后的目标队列。 |

## 机器与前台操作

| 命令 | 最简调用 | 用途 |
| --- | --- | --- |
| `loaf machine` | `loaf machine` | 管理已保存的机器与当前项目的机器选择。 |
| `loaf machine list` | `loaf machine list` | 列出保存的机器。 |
| `loaf machine show` | `loaf machine show lab` | 查看一台机器的配置。 |
| `loaf machine add` | `loaf machine add lab --ssh lab-gpu` | 保存 SSH 机器别名。 |
| `loaf machine use` | `loaf machine use lab` | 选择当前项目的默认机器。 |
| `loaf machine set` | `loaf machine set lab --run-mode queue` | 设置 run 向此机器别名提交新任务的方式。 |
| `loaf machine remove` | `loaf machine remove lab` | 移除本地机器别名，保留任务和远端文件。 |
| `loaf machine ssh-config` | `loaf machine ssh-config` | 为已配置机器生成 OpenSSH 配置片段。 |
| `loaf exec` | `loaf exec -- nvidia-smi` | 在所选机器上执行前台命令。 |
| `loaf ssh` | `loaf ssh` | 打开所选机器的原生 SSH 交互终端。 |
| `loaf forward` | `loaf forward 6006` | 通过前台 SSH 连接转发本地回环端口。 |

## 云资源

| 命令 | 最简调用 | 用途 |
| --- | --- | --- |
| `loaf cloud` | `loaf cloud` | 查询和管理云资源。 |

### 常用云命令

| 命令 | 最简调用 | 用途 |
| --- | --- | --- |
| `loaf cloud login` | `loaf cloud login main` | 通过 AutoDL 主账号或子账号密码登录 |
| `loaf cloud list` | `loaf cloud list` | 分页查看此账号的实例 |
| `loaf cloud info` | `loaf cloud info instance-id` | 查看实例信息，不暴露凭据 |
| `loaf cloud start` | `loaf cloud start instance-id` | 按别名、实例 ID 或原任务开机，可等待原机 GPU |
| `loaf cloud restart` | `loaf cloud restart gpu --wait 3m -i` | 检查 Loaf 活动后重启运行中的普通实例 |
| `loaf cloud stop` | `loaf cloud stop instance-id` | 立即关机、管理定时关机，或按已结束任务核验原实例后关机 |
| `loaf cloud resize` | `loaf cloud resize gpu --data-disk 200GB --quote` | 查询普通实例数据盘报价或扩至指定总容量 |
| `loaf cloud release` | `loaf cloud release instance-id` | 永久释放（销毁）一台云实例。 |
| `loaf cloud keepalive` | `loaf cloud keepalive gpu --for 30m` | 为 Colab 运行时执行显式限时的前台保活循环 |
| `loaf cloud search` | `loaf cloud search` | 只读查询一次库存并筛选排序 |
| `loaf cloud acquire` | `loaf cloud acquire` | 租用最多一台实例并接入 SSH 机器 |
| `loaf cloud bind` | `loaf cloud bind gpu --instance instance-id` | 绑定已有实例并验证 SSH 身份认证 |

### 高级云命令

| 命令 | 最简调用 | 用途 |
| --- | --- | --- |
| `loaf cloud catalog` | `loaf cloud catalog gpu` | 查找 GPU、地区和镜像选项。 |
| `loaf cloud catalog gpu` | `loaf cloud catalog gpu` | 列出平台 GPU 型号。 |
| `loaf cloud catalog region` | `loaf cloud catalog region` | 按名称和标识列出地区。 |
| `loaf cloud catalog image` | `loaf cloud catalog image` | 搜索实际可用的环境镜像。 |
| `loaf cloud profile` | `loaf cloud profile` | 离线列出、查看、保存或删除资源模板。 |
| `loaf cloud profile list` | `loaf cloud profile list` | 列出个人和项目资源模板。 |
| `loaf cloud profile show` | `loaf cloud profile show train` | 查看模板的有效资源条件。 |
| `loaf cloud profile save` | `loaf cloud profile save train` | 离线保存生效的资源偏好 |
| `loaf cloud profile remove` | `loaf cloud profile remove train --yes` | 删除个人资源模板 |
| `loaf cloud logout` | `loaf cloud logout main` | 清除所选账号保存的会话和登录摘要 |
| `loaf cloud credentials` | `loaf cloud credentials instance-id` | 获取当前 SSH 连接信息，默认隐藏密码 |
| `loaf cloud watch` | `loaf cloud watch --wait 10m` | 前台只读监测库存，不租用实例 |
| `loaf cloud requests` | `loaf cloud requests` | 查看本地租用及开关机操作凭据 |
| `loaf cloud reconcile` | `loaf cloud reconcile request-id --instance instance-id` | 核对未确认请求，不重放创建或开关机操作 |
| `loaf cloud account` | `loaf cloud account` | 管理用户私有的云账号凭据引用 |
| `loaf cloud account use` | `loaf cloud account use main` | 选择默认账号，可同时设置默认产品。 |
| `loaf cloud account list` | `loaf cloud account list` | 列出账号引用，不读取令牌 |
| `loaf cloud account add` | `loaf cloud account add main --token-env AUTODL_TOKEN` | 保存平台产品及令牌环境变量引用 |
| `loaf cloud account remove` | `loaf cloud account remove main` | 删除账号别名，保留已有实例绑定 |

## 诊断与帮助

| 命令 | 最简调用 | 用途 |
| --- | --- | --- |
| `loaf check` | `loaf check` | 检查连接与远端基础环境。 |
| `loaf version` | `loaf version` | 显示构建与协议版本、源码提交和平台。 |
| `loaf help` | `loaf help run` | 显示命令帮助。 |

## 参数与条件

使用 `loaf help COMMAND` 查看参数描述、内置默认值、范围及示例；`loaf help COMMAND --json` 增加结构化参数元数据。清单与帮助来自同一命令声明。[参数构造](guide.md#准确构造参数)说明原样 argv、重复选项、CSV、false/零/空值和 Shell 边界。[配置参考](configuration.md)解释生效优先级，[JSON](json.md)说明结果与错误。

命令直接执行。`-i / --interactive` 只允许补齐当前命令的输入或确认。裸 `loaf` 和 `loaf cloud` 即使带 `-i` 也显示离线帮助；`machine`、`status`、`queue` 保持有限查询语义。交互输入需要终端，与 `--json` 冲突，也不代表批准变更。

`logs`、`outputs`、`pull` 不带 ID 时选择最近已提交或未确认的任务。`stop` 不指定 ID 或标签时也使用此默认选择。`wait` 必须明确 ID 或标签，`clean` 必须明确 ID。其他常用调用：

```bash
loaf run
loaf run -e MODE=pilot -- python3 train.py
loaf status ID
loaf logs ID -f
loaf stop ID1 ID2
loaf wait ID1 ID2 --fail-fast
loaf pull ID1 ID2 --into ./comparison
loaf upload ./weights checkpoints --dry-run
loaf check --targets a,b
loaf cloud search --show-rejected --json
loaf cloud acquire gpu-copy --clone-from old-gpu -i
loaf cloud bind gpu --request REQUEST
loaf cloud requests REQUEST
```
