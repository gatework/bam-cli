# BAM 操作目录迁移

本文供链接 `bam-cli/operator` 的 `netops-cli` 和 `net-mcp` 维护者使用。bam-cli v0.5.0 已使用 BAM SDK v0.6.0。使用 `GOWORK=off make check` 验证发布依赖。bam-cli 发布后，在两个下游模块中更新依赖并重建二进制。不要把本地工作区或 `replace` 写入发布版本。

## 查询和权限

原生命令默认联机读取，完整成功后保存公开快照。需要离线数据时，把 `--offline` 放在查询命令之后，例如 `bam dns lookup app.example.test --offline`。联机失败会返回失败或部分结果，不会自动改用旧快照。

链接调用仍按权限区分读取和采集。读取操作固定使用 `--offline`，仅对应的 `.refresh` 操作联机。聚合调用需要 `collect` 授权，受管端点需要 `online_read`。调用方不能传入 `live` 或 `offline` 来切换权限。配置检查默认在本地完成，`bam config check --live` 仅供原生 CLI 使用。

- 聚合目录使用 `Operations()`。HTTP 使用 `OperationsForEnvironment(environment, root)`，端点选择环境，不接收调用方的 `environment`。非默认环境优先配置在 `~/.gatework/environments/<环境名>/bam.yml`。使用单独的显式配置时，在其中声明同名的 `environment`。
- 缺少快照时，按 `next_actions` 中的操作和参数请求已授权的刷新。保留视图、区域和原始域名等查询条件。HTTP 的参数不包含环境。在数据库中，缺少证据与空的地址列表含义不同。
- `bam.ip` 和 `bam.ipam.address.get` 共用地址登记，统一用 `bam.ip.refresh` 采集。离线查询只需要环境数据库，按服务器和配置分别取该地址最后一次完整登记。其他离线查询要先读取本地配置，按服务器、配置、视图和查询参数精确匹配公开快照。
- 原生 `bam dns NAME` 和 `bam dns lookup NAME` 共用 `gatework.operation.v2` 文档中的 `bam.dns.lookup` 操作（结果版本 1）。每项包含域名、视图和记录。需要旧式单域记录列表时使用 `bam dns record list NAME`。旧操作 ID 的快照不会自动改名，需要用新操作重新采集。

显式选择 `--view-group` 时，快照键包含组名和实际视图 ID。升级后请按原环境和组重新采集。复制或导出的环境库须与所选环境一致。旧快照在读取时也会按公开字段重新过滤。

## 调用映射

| 旧操作 ID | 新操作 ID | 参数及行为 |
| --- | --- | --- |
| `bam.lookup` | `bam.dns.lookup` | `target` 为首个域名，`targets` 为其余域名数组，读取和刷新同时迁移 |
| `bam.dns.record.get` 和 `bam.dns.record.get.refresh` | 同名 | 必须传入 `zone`。重新核对输入契约指纹及区域归属 |
| `bam.dns.record.list` | 同名 | 可传 `targets`，数组只允许一个域名。也可只传 `zone`。支持 `detail` |
| `bam.bdds` | 同名 | 读取和刷新均支持 `detail` |
| `bam.dhcp-pool.show` | `bam.dhcp-pool` | 保留 `network`，刷新使用 `bam.dhcp-pool.refresh` |
| `bam.dns.forward.get` | `bam.dns-forward.get` | 保留 `domain` 和视图选择，刷新 ID 同步调整 |
| `bam.forward`、`bam.dns.forward.set` | `bam.dns-forward` | 交接时提供 `domains` 或 `file` |
| `bam.flush`、`bam.dns.cache.flush` | `bam.dns-flush` | 交接时提供 `domains` 或 `file` |
| `bam.host.add` | `bam.host` | 使用 `domain` 和 `target`，后者是 IPv4 地址或网段 CIDR |
| `bam.dns` | 同名 | 变更预览使用 `domain` 和 `values`，后者是多个 IPv4 地址或一个 CNAME 目标。批量任务可用 `file` |
| `bam.batch` | 同名 | 交接参数 `file` 现在生成 `--file=文件名`，标准输入使用 `--file=-` |
| `bam.deploy.submit` | `bam.deploy` | 以 `service` 指定 `dns` 或 `dhcp` |

`bam.ip` 只查询 IPv4 或 MAC。固定绑定仍使用 `bam.ip-assign`。普通变更操作保留 `operator_cli` 效果，只返回 `requires_operator`、参数向量和所缺输入。执行、确认和凭据参数不对调用方开放。专门的 `bam.change.apply` 保留完整计划摘要交接，受管执行继续走独立复核、授权与回执流程。

## 合并前的依赖检查

Go 会在同一构建中选用一个 net-connector 版本。与 bam-cli v0.5.0 一起编译时，baseline v0.16.0、fabric v0.22.0 和 firemon v0.25.0 的适配代码仍引用 net-connector v0.22.0 已移除的 `bootstrap.Configurations` 或 `bootstrap.OpenConfigurations`。这些组合无法直接构建。请先选用已适配的模块版本，然后在两个下游分别执行 `GOWORK=off go test -run '^$' ./...` 和下面的验收。仅在本地工作区通过时，保留迁移分支，暂缓切换下游发行版本。

## 下游验收

1. 将 `netops-cli/suite` 的 `TestBAMOperatorRoutes` 更新到新主机操作 ID 和参数。用 `netops describe --module bam` 对照授权、输入模式和操作列表。
2. 在 `net-mcp/cmd/net-mcp` 执行 `TestStdioBAMRefreshKeepsDeclaredScope` 和 `TestStdioRouteContracts`。为每个测试环境准备独立的 BAM 配置，验证聚合与绑定两种调用的环境边界。更新引用旧操作 ID 的示例和测试数据。
3. 使用临时环境库和合成服务检查离线未命中、显式刷新、原范围再次读取，以及刷新失败后保留原快照。普通交接不得触发设备请求或写入。
4. 在 `net-mcp/internal/server` 逐项比对 `AccessFingerprint` 依赖的操作 ID、效果、路由和输入输出模式。若链接版本使用 `reviewed_access.json`，仅在核对权限和设备范围后更新对应记录，删除已撤销的项目，并运行 `TestPublishedAccessBindings`。若新版本提供原生 `ManagedAccess`，直接验证新声明的效果和拒绝路径。禁止仅按名称放行或整批自动采信新指纹。
5. 固定已发布的依赖版本，分别执行两个下游仓库的 `make check`。保留升级前的版本清单与审核记录。回退时同步恢复模块版本与对应的权限清单。
