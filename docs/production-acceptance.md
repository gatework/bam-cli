# BAM 与 BDDS 上线验收

**代码检查、BAM 保存、服务部署、客户端生效分别留证。** 下面的现场表格初始状态均为待验。没有目标环境的实测记录时，只能确认离线检查结果。

## 离线复验

在两个模块的父目录中执行。先准备所需 Go 工具链和模块缓存。合成服务只使用回环地址和临时目录。完整检查中的 `govulncheck` 需要访问漏洞库，其他构建工具也可能需要下载依赖。

```sh
set -eu
for module in bam bam-cli; do
  (cd "$module" && go version && GOWORK=off make check && git diff --check)
done
(cd bam-cli && go version -m bin/bam && bin/bam --help)
```

预热依赖后，可在禁止模块下载的情况下单独重跑 CLI 故障测试。以下命令在 `bam-cli` 目录运行，包含真实子进程和标准输入测试。

```sh
GOWORK=off GOPROXY=off go test -race -count=1 ./cmd/bam ./internal/... ./operator ./registration
```

| 离线场景 | 应观察到的行为 |
| --- | --- |
| 标准输入有坏行，或使用废弃的执行参数 | 退出 2，业务请求数为零，诊断与 JSON 分流 |
| 普通 DNS 变更 | 默认预览零写入，单用 `--apply` 保存一次且不部署 |
| 整批预检失败、同一视图同名记录写入冲突 | 写入前停止，合并记录后重新预览 |
| 预检后父区域或部署设备变化 | 不向新目标写入，保留已执行项，停止后续任务和合并部署 |
| BAM 返回 HTTP 206，或 A 记录新增回执中的地址、TTL、视图或父区域不符 | 不把部分结果当作成功。新增结果未确认时保留可用记录 ID，不删除旧值、不部署 |
| Host 关联变化、恢复回执残缺、部署等待中断 | 旧摘要失效，不盲目重试分配或关联，凭已知部署 ID 继续核查 |
| 错误环境、错误 MAC 或跨区域响应 | 不用错误数据覆盖先前完整快照，离线查询不发网络请求 |

### 依赖版本

用 `go version -m bin/bam` 记录实际打包的 SDK、net-connector 和 netops 版本。bam-cli v0.5.0 使用 BAM SDK v0.6.0。SDK 负责强 ETag、If-Match、HTTP 206、非法 UTF-8 和分页参数校验。部署前按[迁移说明](migration.md)检查脚本和依赖。

## 现场待验

先取得隔离环境的授权，记录允许变更的视图、测试域名、网段、设备、窗口和恢复负责人。预览前检查 BAM 中其他待部署的改动。完整部署会发布同一服务器的其他待生效配置。缺少隔离范围或恢复方案时只进行获准的只读检查。

下面以约定目录中的 `lab` 环境为例。凭据由受控环境注入。仅在已核准现场替换环境名及测试数据后使用。联机读取可能保存本地快照。

```sh
bam --environment lab config check
bam --environment lab config check --live
bam --environment lab bdds --detail
bam --environment lab dns app.example.com --detail
bam --environment lab ip 192.0.2.2
bam --environment lab dhcp-pool 192.0.2.0/24
bam --environment lab dns app.example.com 192.0.2.2 --deploy --json
```

| 待验项 | 通过条件与证据 |
| --- | --- |
| 环境与认证 | 记录 BAM、BDDS 版本及目标 `/api/openapi.json` 的版本或校验值。比对证书、SSH 指纹、配置 ID、视图与设备清单。用只读身份核查权限边界 |
| 预览与审批 | 在 BAM 审计中核对默认预览无业务写入。验证当前版本的响应字段、强 ETag 和 If-Match。隔离对象变化后，旧摘要和失效版本条件均无法覆盖新内容 |
| DNS 与转发 | 用隔离域名逐一验证 A、CNAME、Host、PTR 和转发。对比只保存、部署完成前后的 BAM 回读、每台 BDDS 应答与对应视图的客户端解析。记录 TTL、任务 ID 和终态 |
| IPAM 与 DHCP | 核对网段、网关、地址池边界、排除地址、主备角色、Option 3 和 6。由隔离客户端获取并续租，核对 IP、MAC、网关、DNS 和固定绑定 |
| HA 与缓存 | 核对活动节点和非活动节点判定，预览不执行刷新。实际刷新仅针对获准域名与适用节点，记录命令退出状态、缓存变化及客户端复查结果 |
| 中断与恢复 | 在隔离环境演练部分成功和等待中断。用原执行 ID 或任务 ID 恢复，核对无重复分配、无重复部署，未确认的变更没有触发后续刷新 |
| 清理 | 对照变更前基线，逐项核准恢复，核查 BAM、BDDS 及客户端结果，确认没有遗留测试资源或待处理部署 |

### 异常处理和记录

- `planned` 只表示预览。`submitted` 需用 `bam deploy status ID` 或 `bam deploy wait ID` 查终态。只保存得到的 `complete` 仍需另查设备。
- `pending` 先核对审批工作流。`partial`、`unconfirmed` 或中断时，保留退出码、成功步骤、对象 ID 和任务 ID，按 ID 回读后再决定是否补做。BAM 的多次请求没有跨对象回滚。
- 主机流程用 `bam host resume ID` 复核。自动分配结果未知时，先核实归属。回执残缺时保留原件并查 BAM 审计，不要通过删除回执强行重跑。
- 每项记录时间、操作者、变更单号、二进制版本与校验值、脱敏命令、预期、实际、结论和证据位置。原始 JSON 和回执可能包含内部资产信息，限制访问。不要收集令牌、密码、私钥或认证头。
