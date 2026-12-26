# 升级后继续管理原任务

[首页](../../README.zh-Hans.md) · [命令参考](commands.md) · [English](../en/upgrading.md)

替换程序前先用 `loaf version --json` 确认版本，查看各项目未完成的任务、机器队列和待核实的云请求。[安装程序](installation.md)会替换可执行文件，保留配置、凭据、数据库和远端进程。

## 从 0.x、开发版或 RC 切换

保留原程序与数据，直到取回结果并核清所有可能产生费用的操作。这些版本的历史没有导入或迁移机制。新版本显示空历史，也可能仍有旧实例在计费。

1. 用原客户端完成旧任务。若要复用开发版的状态路径，先备份旧状态。
2. 用原客户端等机器队列跑完，再关闭队列。等 Coordinator 退出后才能移走不兼容的旧队列目录。同一机器上的两套队列可能分配到相同的显卡。
3. 格式不兼容时，为新任务选一个新的远端根目录，例如 `loaf machine add fresh --ssh lab-gpu --remote-dir '~/loaf-new'`。切换根目录不会改变机器队列。切换前核对[存储位置](development.md)。
4. 继续使用符合要求的 TOML 和凭据。若校验报错，按提示修改过时的设置。移动数据库文件无法转换版本系列。

例如，当前版本的远端项目和队列都要求结构版本 6。结构版本 5 的项目请保留原目录和原程序。旧开发版队列排空、关闭且确认 Coordinator 退出后，改名保存整个 `queue-v2` 目录，包括可能存在的 SQLite WAL 文件，再启用新队列。

## 从 1.x 正式版升级到更高的 1.x 正式版

兼容承诺从 **v1.0.0** 开始。新版可继续管理早期 1.x 正式版创建的任务、任务键、队列和云请求。沿用原 ID 和本地状态即可。

```bash
loaf status ID --local --json
loaf logs ID
loaf pull ID
```

`version` 记录创建任务的版本，`client_version` 记录当前版本。`compatible` 根据版本系列与支持的格式判断。正在运行的 Supervisor 和兼容的 Coordinator 会继续工作。使用旧组件尚未支持的功能时可能需要单独更新组件。

Loaf 遇到未知格式会在写入前停止。若出现 `VERSION_MISMATCH`，对照 `expected_version` 和 `actual_version`，换回原客户端。降级和跨大版本升级没有兼容承诺。
