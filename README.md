# bam-cli

`bam` 是管理 BlueCat Address Manager（BAM）和 DNS/DHCP Server（BDDS）的 Go 命令行工具，以 BAM 9.6 REST v2 为基线。

## 升级到 v0.10.0

本版继续使用 BAM SDK v0.7.0，设备查询、批次和执行记录改用 Gatework 目录布局 v4。缓存节点的 SSH 专用参数迁至 `cache_node_ssh`。切换前保留原程序和原数据，按原回执核实未决变更。新目录没有旧回执时，先回读 BAM 核对状态，避免重复写入。

## 常用操作

```sh
bam dns app.example.com                         # 查询域名
bam dns app.example.com 192.0.2.2                # 预览添加 A 记录
bam dns www.example.com app.example.com          # 预览设置 CNAME
bam dns lookup www.example.com app.example.com   # 同时查询两个域名
bam ip 192.0.2.2                                 # 查询 IPv4 分配
bam ip 02:00:00:00:00:02                        # 查询 MAC 关联的地址
bam ip-assign 192.0.2.2                          # 预览固化当前 MAC
bam host app.example.com 192.0.2.0/24            # 预览分配静态地址并关联 Host
bam dhcp-pool 192.0.2.0/24                       # 查看地址池
bam dns-forward external.example.com             # 预览配置转发
bam dns-flush app.example.com                    # 预检缓存节点
bam bdds                                         # 查看设备清单
bam help dns                                     # 查看参数和示例
```

**查询默认联机，变更默认仅预览。** `bam dns` 后跟一个域名时查询记录，第二个域名表示 CNAME 目标。一次查询多个域名请用 `bam dns lookup`。

| 目的 | 命令 |
| --- | --- |
| 核对变更 | `bam dns app.example.com 192.0.2.2` |
| 同时核对部署目标 | `bam dns app.example.com 192.0.2.2 --deploy` |
| 保存到 BAM | `bam dns app.example.com 192.0.2.2 --apply` |
| 保存并部署 | `bam dns app.example.com 192.0.2.2 --apply --deploy` |
| 保存、部署并等待结果 | `bam dns app.example.com 192.0.2.2 --apply --deploy --wait` |

涉及删除或替换时，先核对预览中的对象、视图和摘要。交互执行按提示输入摘要前 8 位。脚本须用 `--apply --confirm <完整摘要>`，并保留预览时的 `--deploy` 选择。计划变化时重新预览。**完整服务部署可能同时发布其他待部署变更。**

从旧版升级请先阅读[命令与脚本迁移说明](docs/migration.md)。维护 `netops-cli` 或 `net-mcp` 的开发者请参阅[操作目录迁移说明](docs/operator-migration.md)。

## 安装和配置

从 [GitHub Releases](https://github.com/gatework/bam-cli/releases) 下载适用于 macOS arm64 或 Linux amd64 的压缩包和 `SHA256SUMS`。解压前在 Linux 上执行 `sha256sum --ignore-missing -c SHA256SUMS`，在 macOS 上用 `shasum -a 256` 计算并逐项核对。压缩包包含 `bam` 和配置示例。

使用 Go 1.27 或更高版本从源码构建，检查[示例配置](bam.example.yml)。

```sh
make build
bin/bam --help
bin/bam config check
```

根目录默认为 `~/.gatework`，可用绝对路径 `GATEWORK_HOME` 整体调整。若默认目录已含旧配置，先指定新的空根目录，用 `netops settings migrate --from-config "$HOME/.gatework" --dry-run --json` 预览配置转换。旧执行记录仅用原工具只读复核。新缓存重新采集。

在新根目录运行配套的 `netops settings init` 创建 `gatework.yml`，用 `netops settings paths --module bam --json` 核对路径。指定环境时请先准备 `environments/<环境名>/config/environment.yml` 和设备清单。目录建议 `0700`，私有文件 `0600`。

- 将示例复制到 `environments/<环境名>/config/bam.yml`，填写服务地址、视图、设备和资源 ID。通过 `--environment`、`GATEWORK_ENVIRONMENT` 或全局默认值选择环境。移除原有 YAML 中的 `environment` 字段。`--config`、`BAM_CONFIG` 只能选择当前环境 `config/` 内的文件。
- CA 和 SSH 指纹文件保存在 `config/`，SSH 私钥保存在 `secrets/`，相对路径从配置文件所在目录解析。默认排除凭据的迁移清单需在目标端另行配置密钥。
- 查询快照与登记存入当前环境的 `data/environment.sqlite`。诊断默认使用 stderr，显式开启根配置的 `logging.file.enabled` 后额外写入 `logs/bam/diagnostic-*.jsonl` 并轮转。
- 受审变更保存在 `data/changes/bam/`，主机操作独立保存在 `data/changes/bam/hosts/`。两个账本各有 `plans/`、`journal.sqlite` 和 `attempts/`。搬迁前停写并核对未决操作，连同 `hosts/owners/` 和完整数据库文件组一起备份。缓存清理不影响这两套记录。
- `bam.url` 仅接受 HTTPS，可带 `/api/v2`。内部 CA 用 `bam.ca_file` 指定。BAM 凭据通过环境变量提供，`BAM_PASSWORD`、`BAM_API_TOKEN` 和 `BAM_BEARER_TOKEN` 三选一。密码和 API 令牌还需配置 `bam.username`。YAML 中的 `bam.password` 和 `ssh.password` 会触发配置错误。
- BDDS 通过 `cache_node_ssh.identity_file` 使用 SSH 密钥，密钥口令由 `BAM_SSH_PASSPHRASE` 提供。密码认证使用 `BAM_SSH_PASSWORD`。交互终端缺少 SSH 凭据时可以按提示输入隐藏密码。脚本应提前提供凭据。
- 普通 SSH 目标须先核验密钥并加入 `known_hosts`。只有获准自动更新指纹的受控代理才列入 `cache_node_ssh.proxy_hosts`。代理专用文件为配置目录下的 `bam-proxy.known_hosts`，须与常规指纹文件分开。预览会连接 SSH 并严格校验已登记指纹，未知或已变化的密钥会阻止预检，预览不会新增或修改指纹。`--apply` 允许登记或替换受控代理的密钥，请先核实代理路径。

```sh
bam config show
bam config check                   # 本地校验
bam config check --live            # 联机核对 BAM 配置范围
bam --environment lab config check
```

## 查询与离线复查

日常查询会读取 BAM，完整成功后保存公开快照。联机失败时报告错误或部分结果。需要查看已保存的数据时使用 `--offline`，该模式不会连接 BAM。配置、环境或查询条件变化后可能需要重新联机查询。快照缺失与 BAM 已确认的空结果含义不同。

```sh
bam dns app.example.com --detail
bam dns app.example.com --detail --offline
bam dns lookup app.example.com api.example.com --client-matches
bam dns-forward get external.example.com
bam ip 192.0.2.2 --detail
bam bdds --detail
```

DNS 查询默认展示直接记录和转发配置。`--detail` 展开所选视图、继承来源、区域 ID、记录 ID 和 TTL。`--client-matches` 展开客户端匹配规则。多域名查询遇到分页或单项请求失败时保留已读记录，并标明未查全的域名。

联机查询 IPv4 时，`--detail` 在文本中增加网段利用率和租约信息。离线地址登记和 JSON 保持相同的公开字段。按 MAC 查询可查看各个关联 IP 的分配状态。`bam bdds` 显示设备名称、管理 IP、服务 IP、服务器 ID 和接口 ID，`--detail` 补充接口名称和 xHA 成员。

### 日常巡检

`bam patrol --environment lab --detail` 与 MCP `bam_patrol` 只读本地成功查询和最近尝试回执，均不发起补采。可在该环境的 `config/bam/patrol.yml` 中放置最多 64 条关注记录。下面的样例与单域名单视图查询 `bam dns lookup app.example.com --view 10 --offline` 共用快照。

```yaml
targets:
  - name: 内网应用
    domain: app.example.com
    view: 10
    type: A
    expected: ["192.0.2.10", "192.0.2.11"]
    severity: high
```

按服务、配置、视图、完整查询参数匹配。A、AAAA、CNAME 分别比较完整集合，Host 按地址族拆分。每个视图单独配置，带 `--detail`、视图组或多域名的历史查询不能替代单视图查询。未配置清单时仅报告最近匹配的 DNS 查询时间及缺口。MCP 使用清单序号代替名称。

默认只展示每项最近一次成功查询，变化待核。使用 `--before ID --after ID` 固定同一查询的有序快照。超过运行态复用窗口、视图不符或证据缺失时标为待核。手选快照只比较命中的关注项，未覆盖的视图单独列为待核。旧数据没有尝试回执时保留 `latest_attempt_unknown`。最近一次查询失败或中断时，旧的成功快照仍可查阅，`bam review` 分别显示历史结果和当前缺口。查询同一服务、配置和查询参数只保留一份最新尝试回执。

固定复核时沿用 `bam review` 操作返回的 `--before`、`--after`、`--subject-key` 和 `--basis`。依据绑定对象、批次和规范化预期记录集，预期顺序不影响判断。若清单已变更，`review_basis_changed` 提示核对原预期，无法复现时保留待核。显式按今天的预期重评可以省略 `--basis`，此时 `decision_mode` 为 `current_conditions`。DNS 记录符合预期仍需另行核验业务结果。

### 多视图变更对账

普通多视图 DNS 变更在应用前保存执行 ID 和计划摘要。CLI 在每个写入或部署请求前记录意图，并分别保存响应状态与任务编号。未确认的写入不能据此重放。预览不会建立执行记录。

```sh
bam receipt --environment lab
bam receipt <执行ID> --environment lab --json
```

省略执行 ID 时列出同一环境、服务和配置的最近 20 份回执。查询仅访问本地记录，未确认项请人工核对 BAM 审计历史。部署任务已提交、部署已完成和客户端实际解析成功须分别核验。Host 事务和单对象审批变更继续使用各自的回执。

## DNS 记录与转发

`bam dns`、`bam dns-forward` 和 `bam host` 优先选择 `dns.view_groups.default`，未配置该组时使用 `dns.default_view`。可用 `--view 10` 或 `--view-group site` 选择单个视图或一个已配置的组。两者互斥。按资源 ID 操作的单视图命令使用 `dns.default_view` 或显式视图。

```sh
bam dns app.example.com 192.0.2.2 192.0.2.3 --ttl 300
bam dns app.example.com 192.0.2.3 --replace --detail
bam dns alias.example.com origin.example.net --external
bam dns-forward external.example.com --profile global
bam dns-forward external.example.com --force --detail
```

- A 记录默认补充缺少的 IPv4 值，`--replace` 替换同名 IPv4 值。预览列出新增和移除的地址，内容相同的视图合并展示。`--override` 为该域名创建独立区域来强制解析。上级为转发区域且域名尚无记录时，自动使用独立区域。
- CNAME 默认关联同视图下的 Host。外部目标加 `--external`。使用 `bam help dns record` 查看按记录 ID 操作、其他记录类型和关联目标的参数。
- 转发默认采用 `local` 方案。`--profile global` 默认递归追踪 CNAME，可用 `--follow-cname=false` 关闭。`--force` 会删除精确匹配的区域及其内容再重建。删除和重建分多次请求完成，部分失败时需逐步核对。
- 管理区域、记录、强解析和黑名单时，分别使用 `bam dns zone`、`bam dns record`、`bam dns override` 和 `bam dns blacklist`。

## 静态地址和主机上线

```sh
bam ip-assign 192.0.2.20
bam ip-assign 192.0.2.21 02:00:00:00:00:21
bam host node.example.com 192.0.2.8
bam host node.example.com 192.0.2.0/24 --apply --deploy --wait
bam host status "$EXECUTION_ID"
bam host resume "$EXECUTION_ID"
bam host resume "$EXECUTION_ID" --apply
```

`bam ip-assign` 默认固化 BAM 中的当前 MAC。显式指定 MAC 可绑定空闲 IP 或固化同 MAC 的租约。提交前重新核对 IP、MAC 和分配状态，租约变化时停止写入。

`bam host` 接受指定 IPv4 或网段 CIDR。指定 IPv4 时自动查找唯一所属网段。指定网段时优先复用其中唯一且归属一致的静态地址，有多个候选时请直接指定 IPv4。需要新地址时，所有视图共享一次分配。

1. 预检网段、各视图和最具体的普通区域。网络地址、广播地址、网关、同名 CNAME、记录冲突和归属不明均会阻止写入。所需区域应已存在。
2. 已有 Host 仅追加关联，保留原有 A、AAAA、TTL 和 PTR。新建 Host 默认关闭 PTR，加 `--ptr` 启用。写入后逐视图回读核验。BAM 回读成功后仍应检查客户端实际 DNS 应答。
3. `--deploy` 会预检权威角色，涉及 PTR 时还检查网段及父地址块。`--apply --deploy` 在核验成功后按服务器去重并提交完整 DNS 部署。

配置已经一致时，重复执行相同的主机命令不会重新提交部署。已有保存回执需要补部署时，先用 `bam host resume "$EXECUTION_ID"` 核对，再用 `bam host resume "$EXECUTION_ID" --apply --deploy`。

主机预检得到待执行操作后，客户端将计划保存在本机 `data/changes/bam/hosts/plans/<摘要>.json`，并在 JSON 中返回 `plan_digest`。预览不创建执行回执，不写 BAM。`--apply` 会重新预检并绑定本次实际执行的计划，预览摘要本身不授予写入权限。计划包含原网络标识、各视图与原有关联、地址和本次预检的部署目标。恢复时会核对计划、日志和回执，三者缺失或不一致时停止。请从同一备份恢复完整账本，保留旧版记录供旧工具只读核对。

先运行 `bam host status "$EXECUTION_ID"` 离线查看这次执行的最后一份本地回执。该命令按环境、服务和配置核对执行号及原计划摘要，分别限制计划和回执在 4 MiB 以内。它不连接 BAM。MCP 的 `bam_host_status` 需要 `sensitive_read`，参数 `execution_id` 是 32 位小写十六进制字符串。只返回地址分配、视图关联与部署进度，不返回历史关联或服务端消息。

`verified` 只确认地址与全部视图关联。查看 `review_state` 区分需要人工复核中断任务的 `review_resume`、需要核对部署或告警的 `review_deployments` 和本回执内无待核项的 `none`。未记录部署时，不可推断变更已生效。首次提交和恢复遇到未知部署状态都先保留任务号。启用 `--wait` 时先回读该任务，无法确认则停止后续提交。缺少可用任务号时必须先核对服务端历史。

中断、待审批或部分成功时，请保留 `result.execution_id` 和当前环境工具目录中的 `hosts/attempts/<执行 ID>/host.json`。在原环境、BAM 服务和配置下运行 `bam host resume` 复查，确认后再加 `--apply`。已确认的关联和已取得任务 ID 的部署会保留。恢复时仍需显式选择部署和等待。并发保护只覆盖共享回执目录的进程。

若自动分配结果未知，先人工核对 BAM 地址归属。确认实际地址后，用 `bam host resume "$EXECUTION_ID" --confirmed-ip 192.0.2.8` 预览，再加 `--apply` 补齐缺少的关联。该流程只接受原网段内已存在且归属一致的静态地址，不会再次分配。

## DHCP 地址池与部署

```sh
bam dhcp-pool 192.0.2.0/24
bam dhcp-pool add 192.0.2.0/24 --server bdds-a
bam dhcp-pool update 192.0.2.0/24 --gateway 192.0.2.254 --dns 192.0.2.53,192.0.2.54 --detail
bam deploy dhcp --network 192.0.2.0/24
bam deploy dhcp --server-id 42 --apply --wait
bam deploy dns
bam deploy status 103
bam deploy wait 103
```

- `add` 可开通网段和池。新网段默认网关为最后一个可用地址，DNS 来自 `dhcp.default_dns` 或显式 `--dns`。现有网段省略参数时沿用已有设置。`update` 可调整网关、DNS 或池范围。网关同时更新网段网关和 DHCP Option 3，DNS 更新 Option 6。池级覆盖继续生效。
- `192.0.2.0/24` 的默认池范围为 `192.0.2.1` 至 `192.0.2.200`。默认范围不适合较小网段时用 `--start` 和 `--end` 共同指定。调整多个池所在网段时用 `--range-id` 选池，保留已有排除地址并避开网关。
- 已有本地或继承的 DHCP 角色时沿用主服务器及故障转移配置。缺少角色时，`--server` 接受 `bam bdds` 清单中的设备名、管理 IP、服务 IP 或服务器 ID，在该网段创建 `PRIMARY` 角色。角色冲突时停止写入。
- 单独部署默认列出目标服务器，加 `--apply` 提交，加 `--apply --wait` 等待结果。DHCP 使用 `--network` 查找网段角色，或通过可重复的 `--server-id` 指定设备。DNS 默认使用默认视图对应的设备。部署被中断或结果未确认时，使用返回的任务 ID 查询或等待终态。
- 更多资源操作见 `bam help dhcp` 和 `bam help ipam`。

## 文件输入与缓存刷新

`bam dns -f records.txt` 每行填写一个域名及一个或多个 IPv4 地址，或一个 CNAME 目标。空行和 `#` 注释会被忽略。同一视图、同一域名的多个地址请写在同一行。若前一项的写入会影响后一项，预览会标出冲突，执行会在第一笔写入前停止。

```text
app.example.com 192.0.2.2 192.0.2.3
www.example.com app.example.com
```

`bam dns-forward` 和 `bam dns-flush` 的文本清单每行只填一个域名。`-f -` 从标准输入读取，不能与直接输入的域名混用。文件或标准输入上限为 8 MiB。文本清单每行应小于 64 KiB。

```sh
bam dns -f records.txt
bam dns-forward -f domains.txt --profile global
bam dns-flush -f domains.txt
bam dns-flush app.example.com --server cache1.example.com --apply
bam batch -f changes.yml
```

`bam dns-flush` 默认连接配置中的 SSH 节点，检查指纹和 HA 状态。使用 `--server` 选择节点，`--host-timeout` 调整单台服务器超时。加 `--apply` 后，仅在符合条件的节点上执行指定域名的 `rndc flushname`。`ssh.host_names` 可为连接 IP 或 IP:端口标注设备名称。

混合任务使用 YAML 清单，任务按顺序处理。`view` 与 `view_group` 可用于 `record` 和 `forward`，省略时采用各自默认范围。

```yaml
tasks:
  - {action: forward, name: external.example.com, profile: global, follow_cname: false}
  - {action: record, name: app.example.com, addresses: ["192.0.2.2", "192.0.2.3"]}
  - {action: record, name: alias.example.com, cname: origin.example.net, external: true}
  - {action: flush, name: app.example.com, servers: ["192.0.2.10"]}
```

批次中的连续 DNS 变更会合并部署。部分写入、待审批或结果未确认会阻止后续自动部署。只有显式 `flush` 任务会刷新缓存。像上例这样先变更 DNS 再刷新缓存时，执行需加 `--apply --deploy`，等待前段部署成功后再刷新。若只希望保存记录，请将刷新任务拆到另一个清单中。

## 脚本与验收

使用 `--json` 或 `--format json` 输出单份 JSON 文档，外层使用 `gatework.operation.v2`。脚本按 `operation` 和 `result_version` 解析业务结果，检查 `status`、`issues`、`evidence` 和 `result`。部分成功返回 `partial` 和非零退出码。`--json` 会关闭交互和进度提示。文本输出可用 `--quiet` 隐藏进度和提示，`--no-input` 禁用交互，`--timeout 30s` 为整条命令设置超时。

`bam dns NAME` 和 `bam dns lookup NAME` 共用 `bam.dns.lookup` 操作（结果版本 1）和快照，每项包含域名、视图和记录。单独读取记录列表可用 `bam dns record list NAME`。离线查询缺少快照时，可查看 `next_actions` 的联机查询建议。

退出码 `0` 表示命令完成，`1` 表示失败或结果未确认，`2` 表示参数或配置错误，`130` 表示操作中断。遇到失败或中断时先检查已有结果，避免重复提交。针对单对象的独立审批流程见 `bam help change`。

`make check` 检查格式、静态分析、包依赖、竞态、依赖完整性和已知漏洞，并构建二进制。完整步骤见[离线复验与现场待验清单](docs/production-acceptance.md)。现场验收时，先核对目标版本和 `/api/openapi.json`，用 `bam config check --live` 检查配置范围。再在获准的隔离区域、DHCP 客户端和缓存节点上分别验证部署终态、DNS 应答、DHCP 分配和缓存刷新。
