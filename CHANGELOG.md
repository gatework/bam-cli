# Changelog

## [Unreleased]

## v0.10.0（2026-12-28）

- 新增 `bam host status EXECUTION_ID`，离线核对本地回执中的地址、各视图记录和部署任务。MCP 读取该状态需要 `sensitive_read`。记录验证与部署验证分别判定。
- 首次部署结果未知时暂停后续提交。恢复前先核对已保存的任务，避免重复分配和部署。
- 接入 Gatework 目录布局 v4。缓存节点的 SSH 专用参数迁至 `cache_node_ssh`，升级前核对信任文件、权限和未决执行。BAM SDK 保持 v0.7.0。

## v0.9.1（2026-12-27）

- 使用 BAM v0.7.0 和 netops v2.9.0，补全架构检查的包覆盖，保留命令和审批契约。

## v0.9.0（2026-12-27）

- 按环境加载 BAM 配置、SSH 信任与凭据，变更记录统一放入 `data/changes/bam/`。
- 主机操作独立保存计划，恢复时核验计划及其引用。修复未初始化时的版本查询。

**目录切换要求**：默认根为 `~/.gatework`，可通过 `GATEWORK_HOME` 选择全新绝对路径。先停止旧写入者并保留只读副本。用新版 NetOps CLI 执行 `netops settings migrate --from-config DIR --dry-run --json` 预览配置。重新部署凭据并重建缓存，旧记录只用原工具查看。参阅[布局和迁移步骤](https://github.com/gatework/netops/blob/v2.4.0/docs/layout-v3.md)。

## v0.8.0（2026-12-26）

- 适配 NetOps v2，使用按版本隔离的环境和统一的 `gatework.operation.v2` 操作文档。旧版数据保留只读，按原回执核对未决操作。
- 区分查看计划的摘要和回读执行结果的 ID。规划、确认和执行仍由运维人员负责。

## v0.7.0（2026-12-26）

- 源码构建最低要求升至 Go 1.27。预编译包仅提供 macOS arm64 和 Linux amd64 版本。

## v0.6.2（2026-12-26）

- 升级至 netops v1.2.1，修复并发首次打开同一环境库时，SQLite 切换 WAL 模式可能导致写入失败的问题。保留已有数据格式，无需迁移。

## v0.6.1（2026-12-26）

- 更新 netops、net-connector 和 expect。发行包提供 macOS arm64、Linux amd64 和 Linux arm64 版本。

## v0.6.0（2026-12-26）

- 迁移至 netops v1 及新版连接器，关闭执行回执句柄。升级前用原版本处理在途任务，保留旧数据和读取工具。新版本使用独立的 v1 数据目录。
- 继续使用 bam v0.6.0。普通修改默认预览，实际写入需要显式选择执行。
