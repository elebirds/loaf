# 命令与最简用法

[首页](../../README.zh-Hans.md) · [使用指南](guide.md) · [English](../en/commands.md)

用 `loaf help run --json` 查看参数、默认值和示例。把 `run` 换成要查的命令，示例中的名称和 ID 换成自己的。`-i` 只启用终端交互，不代表授权，不能与 `--json` 合用。执行[云操作](cloud.md)或删除前先确认授权。另见[配置](configuration.md)与 [JSON 结果](json.md)。

## 全局选项

| 选项 | 类型 | 用途 |
| --- | --- | --- |
| `--lang` | `string` | 界面语言：auto、en 或 zh-Hans。 |
| `--json` | `bool` | 输出 JSON；exec、logs -f 和 cloud search --watch 使用 NDJSON。 |
| `--interactive` | `bool` | 允许按需补齐当前命令的输入和确认；提示需要终端，不可与 --json 合用。 |
| `--trace` | `bool` | 为有限命令报告脱敏 SSH 阶段耗时及连接／重试计数。 |
| `--target` | `string` | 覆盖当前项目的目标别名。 |
| `--help` | `bool` | 显示帮助。 |
| `--version` | `bool` | 显示构建版本。 |

## 实验与项目文件

| 调用示例 | 用途 |
| --- | --- |
| `loaf run -- python3 train.py` | 用本地源码的独立副本运行任务。默认提交后返回 ID，已启用队列时自动入队。 |
| `loaf status` | 列出本项目的本地历史，或按 ID 或项目任务键查询单个任务。 |
| `loaf logs r_0123456789abcdef01234567` | 按完整任务 ID 查看或跟踪日志。 |
| `loaf stop r_0123456789abcdef01234567` | 按 ID 停止或取消一个任务。 |
| `loaf wait r_0123456789abcdef01234567` | 等待一个指定 ID 的任务。 |
| `loaf path r_0123456789abcdef01234567 outputs/best.pt` | 检查一个文件，输出它在原机器上的绝对路径。 |
| `loaf pull r_0123456789abcdef01234567` | 按任务 ID 从该任务的独立工作副本下载文件。 |
| `loaf clean r_0123456789abcdef01234567 --dry-run` | 清理已结束任务的远端数据。 |
| `loaf push --dry-run` | 刷新调试目录中的源码，或将数据原样上传到已声明的共享目录。覆盖同名文件，保留远端独有文件。 |
| `loaf queue` | 查看所选机器上正在运行和排队的任务。 |
| `loaf queue list` | 列出所选机器的队列和共享并发额度。 |
| `loaf queue enable --target gpu` | 为当前机器和 SSH 用户启用共享队列。新队列默认一次运行一个任务。 |
| `loaf queue disable --target gpu` | 空闲时关闭队列和空闲关机。 |
| `loaf queue pause` | 暂停新派发，运行中任务继续。 |
| `loaf queue resume` | 从持久队列恢复派发。 |
| `loaf queue reset` | 重置孤立或克隆迁移后的目标队列。 |

## 机器与前台操作

| 调用示例 | 用途 |
| --- | --- |
| `loaf machine` | 管理已保存的机器与当前项目的机器选择。 |
| `loaf machine list` | 列出保存的机器。 |
| `loaf machine show lab` | 查看一台机器的配置。 |
| `loaf machine add lab --ssh lab-gpu` | 保存 SSH 机器别名。 |
| `loaf machine use lab` | 选择当前项目的默认机器。 |
| `loaf machine remove lab` | 移除本地机器别名，保留任务和远端文件。 |
| `loaf machine ssh-config` | 为已配置机器生成 OpenSSH 配置片段。 |
| `loaf exec -- nvidia-smi` | 在已推送源码的项目目录前台执行命令，未推送时使用远端主目录。 |
| `loaf ssh` | 在已推送源码的项目目录打开 SSH 终端，未推送时使用远端主目录。 |
| `loaf forward 6006` | 通过前台 SSH 连接转发本地回环端口。 |

## 云资源

| 调用示例 | 用途 |
| --- | --- |
| `loaf cloud` | 查询和管理云资源。 |

### 常用云命令

| 调用示例 | 用途 |
| --- | --- |
| `loaf cloud login --prompt main --default` | 登录 AutoDL 主账号、子账号或 Google Colab |
| `loaf cloud list` | 分页查看此账号的实例 |
| `loaf cloud info instance-id` | 查看实例信息，不暴露凭据 |
| `loaf cloud start instance-id -i` | 按别名、实例 ID 或原任务开机，可等待原机 GPU |
| `loaf cloud restart gpu --wait 3m -i` | 检查 Loaf 活动后重启运行中的普通实例 |
| `loaf cloud stop instance-id -i` | 立即关机、管理定时关机，或按已结束任务核验原实例后关机 |
| `loaf cloud resize gpu --data-disk 200GB --quote` | 查询普通实例数据盘报价或扩至指定总容量 |
| `loaf cloud release instance-id -i` | 永久释放（销毁）一台云实例。 |
| `loaf cloud keepalive gpu --for 30m` | 为 Colab 运行时执行显式限时的前台保活循环 |
| `loaf cloud search` | 只读查库存和报价，加 --watch 持续监测，绝不下单 |
| `loaf cloud acquire -i` | 每次最多租用一台 AutoDL 实例或一个 Colab 运行时并绑定别名 |
| `loaf cloud bind gpu --instance instance-id` | 绑定已有实例，验证 AutoDL 的 SSH 连接或 Colab 代理 |

### 高级云命令

| 调用示例 | 用途 |
| --- | --- |
| `loaf cloud catalog gpu` | 列出平台 GPU 型号。 |
| `loaf cloud catalog region` | 按名称和标识列出地区。 |
| `loaf cloud catalog image` | 搜索实际可用的环境镜像。 |
| `loaf cloud profile` | 离线列出、查看、保存或删除资源模板。 |
| `loaf cloud profile list` | 列出个人和项目资源模板。 |
| `loaf cloud profile show train` | 查看模板的有效资源条件。 |
| `loaf cloud profile save train` | 离线保存生效的资源偏好 |
| `loaf cloud profile remove train -i` | 删除个人资源模板 |
| `loaf cloud logout main` | 清除所选账号保存的会话和登录摘要 |
| `loaf cloud credentials instance-id` | 查看 SSH 或 Colab 代理连接信息，默认隐藏密码和令牌 |
| `loaf cloud requests` | 查看本地租用及开关机操作凭据 |
| `loaf cloud reconcile request-id --instance instance-id` | 核对未确认请求，不重放创建或开关机操作 |
| `loaf cloud account` | 管理用户私有的云账号凭据引用 |
| `loaf cloud account use main` | 选择默认账号，可同时设置默认产品。 |
| `loaf cloud account list` | 列出账号引用，不读取令牌 |
| `loaf cloud account add main --token-env AUTODL_TOKEN` | 保存平台产品及令牌环境变量引用 |
| `loaf cloud account remove main` | 删除账号别名，保留已有实例绑定 |

## 诊断与帮助

| 调用示例 | 用途 |
| --- | --- |
| `loaf check` | 检查连接与远端基础环境。 |
| `loaf version` | 显示构建与协议版本、源码提交和平台。 |
| `loaf help run` | 显示命令帮助。 |
