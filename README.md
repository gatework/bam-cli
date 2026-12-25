# bam-cli

`bam` 是用于运维 BlueCat Address Manager（BAM）和 DNS/DHCP Server（BDDS）的独立 Go 程序。BAM 以 9.6 REST v2 为基线，构建需要 Go 1.26 或以上版本。

从 [GitHub Releases](https://github.com/gatework/bam-cli/releases) 下载对应 macOS 或 Linux、amd64 或 arm64 的压缩包和 `SHA256SUMS`。解压前用 `sha256sum --ignore-missing -c SHA256SUMS`（Linux）或 `shasum -a 256`（macOS，逐项比对）核对文件。压缩包包含 `bam` 和配置示例。

也可以用 Go 安装指定版本。

```sh
go install github.com/gatework/bam-cli/cmd/bam@v0.4.0
bam --version
```

从源码构建并检查示例配置。

```sh
make build
bin/bam --help
bin/bam --example
bin/bam --config bam.example.yml config check
```

将配置示例复制到 `~/.gatework/bam.yml`，按实际环境填写服务器、视图和资源 ID。显式 `--config` 优先于 `BAM_CONFIG` 和默认路径。`GATEWORK_CONFIG_HOME` 可替换默认配置目录。CA 证书、SSH 密钥和 `known_hosts` 的相对路径从配置文件所在目录解析。

- **BAM REST API。** 设置 `BAM_PASSWORD`、`BAM_API_TOKEN`（REST v2 API 令牌）或 `BAM_BEARER_TOKEN` 中的一项。三项都为空时，读取私有配置中的 `bam.password`。密码和 API 令牌认证都需要 `bam.username`。BAM 使用内部 CA 时，用 `bam.ca_file` 指定 CA 证书，并确保访问地址与服务端证书匹配。 原 Ruby 使用内网 HTTP 时，可显式设置 `bam.url: http://<BAM地址>`。HTTP 会以明文发送认证请求。
- **BDDS SSH。** 可用 `ssh.identity_file` 指定密钥，密钥口令通过 `BAM_SSH_PASSPHRASE` 传入。也可用 `BAM_SSH_PASSWORD` 或 `ssh.password`，环境变量优先。交互终端在缺少凭据时提示一次并隐藏输入。非交互、`--json` 和 `--quiet` 调用需要预先配置凭据。普通目标的主机密钥须先核验并加入 `known_hosts`。受控代理端点可列入 `ssh.proxy_hosts`，连接时自动登记或更新指纹，写入配置目录下的 `bam-proxy.known_hosts`。该文件须与常规 `known_hosts` 分开。配置检查会识别目录别名、已有硬链接和悬空符号链接。尚未创建的文件若位于同一目录，名称须能在忽略大小写时区分。此模式信任代理路径提供的主机密钥，dry-run 也会建立 SSH 连接并更新该专用文件。
- **配置权限。** 含密码的配置文件应设为 `0600`。`bam config show` 会隐藏两类密码字段。

## 主机上线和恢复

从 v0.4.0 开始可使用 `bam host`。
主机上线始终读取当前 BAM 状态，默认只预览。单视图和视图组必须显式二选一。

```sh
bam host add node.example.test --network 192.0.2.0/24 --ip 192.0.2.8 --view 10
bam host add node.example.test --network 192.0.2.0/24 --next --view-group site --deploy
bam host add node.example.test --network 192.0.2.0/24 --next --view-group site --apply --deploy --wait
bam host resume "$EXECUTION_ID"
bam host resume "$EXECUTION_ID" --apply
```

1. 先核对配置、网段、所有视图和各自最具体的普通区域。拒绝网络地址、广播地址、网关、同名 CNAME、冲突的 Generic 记录、动态主机和不明归属。不会创建区域。
2. `--next` 优先复用目标网段内唯一且归属一致的静态 IPv4。出现多个候选时用 `--ip` 指定。需要新地址时，所有视图共享一次 BAM 分配。已有 Host 只追加关联，保留原有 A、AAAA、TTL 和 PTR。新建 Host 默认关闭 PTR，显式 `--ptr` 才启用。
3. `--apply` 才发出写入。逐视图回读后再次核验全部配置。即便未部署，设备的动态更新或即时部署策略也可能生效。BAM 回读无法证明客户端已收到预期的 DNS 应答。
4. `--deploy` 在预检时沿区域到视图的层级解析权威角色，涉及 PTR 时也检查网段和父地址块。归属不明会阻止本次写入。与 `--apply` 一起使用且全部核验通过后，按服务器 ID 去重并逐台提交**完整 DNS 部署**。这可能同时发布其他待部署变更。预览能列出目标服务器，无法枚举其他变更。`--wait` 需要上述两个开关。
5. 使用 `--json` 可读取 `result.execution_id`、`records`、`allocation` 和 `deployments`。回执保存在该环境工具目录下的 `hosts/attempts/<执行 ID>/host.json`。保留这个私有目录，恢复时使用原环境、BAM 服务和配置。恢复会重新读取资源，已确认的关联不会重写，已取得任务 ID 的部署不会重提。部署和等待仍需显式选择。

遇到审批、分配结果未知或部分成功时，保留执行 ID，先核对 BAM 工作流、地址归属和部署历史。未经确认的写入不会自动重放，也不会自动回滚已成功的视图。若 `--next` 没有返回可确认的分配结果，必须人工对账。新执行遇到未完成的同名同网段操作时会提示对应回执。并发保护只覆盖使用同一回执目录的进程。

仅在原 `--next` 结果不明且已人工确认实际分配地址时，使用 `bam host resume "$EXECUTION_ID" --confirmed-ip 192.0.2.8` 预览。确认无误后给同一命令加 `--apply`。此路径只会回读原网段内已存在、归属一致的 STATIC 地址并补缺。地址不存在、属于其他主机或与现有视图冲突时都会停止，不会再次分配。

## 常用操作

```sh
bam ip 192.0.2.20 --live --detail
bam ip 192.0.2.20
bam ip 02:00:00:00:00:20
bam ip-assign 192.0.2.20
bam ip-assign 192.0.2.21 02:00:00:00:00:21
bam www.example.test api.example.test
bam forward external.example.test
bam forward external.example.test --profile global --dry-run
bam dns app.example.test 192.0.2.20 192.0.2.21
bam dns app.example.test 192.0.2.21 --replace --dry-run
bam dns alias.example.test --cname app.example.test
bam bdds
bam dhcp-pool 192.0.2.0/24
bam dhcp-pool add 192.0.2.0/24
bam dhcp-pool add 192.0.2.0/24 --server bdds-a --gateway 192.0.2.253 --dns 192.0.2.53,192.0.2.54 --dry-run
bam dhcp-pool update 192.0.2.0/24 --gateway 192.0.2.254 --dns 10.250.101.243,192.0.2.53 --dry-run --detail
bam deploy dhcp --network 192.0.2.0/24 --dry-run
```

`bam ip 地址或MAC` 从所选环境的 `<环境名>.sqlite` 查询最近一次登记。第一次查询或需要核实时，加 `--live` 读取 BAM 并保存登记。用 `--environment NAME` 选择环境。JSON 会返回观测时间、BAM 服务和配置 ID；空地址列表表示 BAM 已确认无分配记录。

DNS、DHCP、网络、BDDS 和部署状态查询也默认读取环境库。首次查询或刷新时使用相同命令的 `--live`，例如 `bam dns lookup app.example.test --live`。本地复查根据 BAM 服务、配置 ID、DNS 视图和查询条件匹配最近的完整结果。普通查询只需本地配置即可确定范围。公开快照保留名称、地址、TTL、状态和资源关系，TXT 内容和未知资源字段不导出。部署提交、等待状态变化和配置修改仍由相应的管理命令执行。



- **查询与固化。** 按 IPv4 查询时可用 `--detail` 查看网段利用率和租约。按 MAC 查询列出关联 IP 和各自分配状态。`ip-assign` 默认固化 BAM 当前记录的 MAC。显式传入 MAC 可绑定空闲 IP 或固化同 MAC 的租约。固化前会再次核对 IP、MAC 和分配状态，租约已变化时会停止该项写入。已有固定绑定时显示当前终端信息，加 `--detail` 查看网段利用率及租约详情。
- **DNS 查询与转发。** 直接传域名查看本地记录和转发服务器。结果显示 BAM 视图名称和 ID。批量查询按实际所属区域读取记录。部分请求或后续分页失败时，命令以非零状态退出，保留已读记录，并标明哪些域名未查全。有直接记录或同名区域转发配置时，默认聚焦这些视图。用 `--detail` 查看所有选定视图、继承配置、区域 ID、记录 ID 和 TTL。域名没有直接记录或转发角色时，结果会列出 BAM 返回的区域、视图或配置级转发选项及其来源。转发默认国内，国际加 `--profile global`。带客户端匹配规则的视图会显示标记。加 `--client-matches` 可按配置顺序展开完整规则，JSON 结果也保留这些规则。
- **DNS 视图。** 日常域名查询、`bam dns` 记录设置和 `bam forward` 省略范围时使用 `dns.view_groups.production`，未配置该组时使用 `dns.default_view`。指定范围时，`--view` 接受正整数 ID，`--view-group` 接受已配置的非空组名，两者互斥。多视图写入会先核对每个视图的归属和变更步骤。按资源 ID 操作的单视图命令仍使用其默认视图。
- **A 与 CNAME。** A 默认向所属权威区域补充新值。上级是转发区域且目标域名尚无记录时，会为该域名单独创建强解析。加 `--replace` 替换同名 IPv4 值，加 `--override` 使用 Ruby 同名独立区域强解析。`--ttl` 显式设置秒数。CNAME 按域名关联同视图的 Host，外部目标使用 `--cname <域名> --external`。Ruby 旧 Generic A 可继续维护，CNAME 需要 BAM 可关联的 Host。
- **查找 BDDS。** `bam bdds` 列出当前 BAM 配置托管的设备，显示名称、管理 IP、服务 IP、服务器 ID 和接口 ID。`bam bdds --detail` 同时列出接口名称及 xHA 物理成员。给池分配角色时选择单机或 xHA 逻辑服务器，命令会解析出网络接口。脚本使用 `bam bdds --json --quiet`。
- **DHCP。** 直接传 CIDR 或使用 `show` 查看地址池。`add` 可开通网段和池，`update` 用于修改现有网段的网关和 DNS 或调整池范围。网段有多个池时，用 `--range-id` 指定要调整范围的池。新网段默认网关为最后一个可用地址，默认 DNS 为 `10.250.101.243`。现有网段省略参数时沿用已有设置。显式网关更新网段网关和 Option 3，显式 DNS 更新网段 Option 6。池级覆盖继续生效。调整池范围时，已有排除地址必须保留在池内，并须避开网段及服务器专用 Option 3 的网关。没有现成池时按 Ruby 范围开通，可用 `--start` 和 `--end` 手工指定。
- **指定 DHCP 服务器。** 池由网段的 DHCP 部署角色决定在哪台 BDDS 提供服务。已有本地或继承的角色时，`add` 和 `update` 自动沿用主服务器及其故障转移配置。缺少角色时，用 `--server` 指定清单中的名称、管理 IP、服务 IP 或服务器 ID，命令只在当前网段创建 `PRIMARY` 角色。现有地址池也可单独运行 `bam dhcp-pool update 192.0.2.0/24 --server bdds-a --dry-run` 补角色。显式 `NONE` 或与所选主服务器冲突时，命令会在写入前说明原因。`--dns` 设置发给 DHCP 客户端的 DNS 地址（Option 6）。
- **部署。** 变更写入成功后自动提交 DNS 或 DHCPv4 部署。地址池、固定绑定和 IPAM 网段变更按网段的 DHCP 角色选择主节点和故障转移节点。网段未单独设置角色时，沿 BAM 的父地址块查找最近的角色。用 `--dry-run` 预览角色、拟执行的变更和部署目标。用 `--no-deploy` 将变更保存在 BAM，稍后再部署。两项一起使用时只预览保存计划。
- **核对与补交。** 已用 `--no-deploy` 保存角色和地址池时，运行 `bam deploy dhcp --network 192.0.2.0/24 --dry-run` 核对负责该网段的设备，确认后去掉 `--dry-run` 提交。也可用 `bam deploy dhcp --server-id 42` 指定设备。两种方式都在选中设备上部署完整的 DHCPv4 服务。加 `--wait` 时会逐轮查询各台服务器，遇到中断也会保留各自最近确认的任务状态。如果多台服务器返回同一个任务 ID，回执会标为 `unconfirmed`，其余任务继续等待。可用 `bam deploy status <任务ID>` 查询已提交的任务。

`bam dns` 和 `bam dhcp-pool add/update` 的 `--dry-run` 显示当前配置与计划值的差异。替换 A 记录时会列出新增和移除的地址。多个视图的当前值、计划值和附带操作相同时，合并展示一次。修改地址池时可分别核对网段网关、DHCP 下发网关、DNS 服务器顺序和池范围。加 `--detail` 可查看完整前后值、执行步骤和已有资源 ID。

执行 `dhcp-pool add/update` 时，终端用一行刷新进度。结果汇总地址池范围、网关、DNS，以及每台 BDDS 的部署状态和任务号。任务仍在运行时，可以用结果里的命令查询终态。加 `--detail` 查看各步骤和资源 ID，用 `--json --quiet` 获取完整的结构化执行结果。

YAML 清单中使用 `addresses` 或 `cname` 的记录任务采用相同的预览格式。若前项也计划修改同一视图中的同名记录，后项会标出相关任务号。各项预览依据当时读取的 BAM 配置，实际执行时逐项重新读取。

脚本可用 `bam dns lookup <域名...> --json --quiet` 从 `.result` 读取逐域名、逐视图结果数组。

## 批量操作

```sh
bam flush app.example.test api.example.test
bam flush --file domains.txt --dry-run
bam forward app.example.test
bam forward app.example.test api.example.test --profile global
bam forward --file domains.txt --force --dry-run
bam batch changes.yml --dry-run
bam batch changes.yml
```

`flush` 和 `forward` 支持直接指定域名或用 `--file` 读取文本清单。文本清单每行一个完整域名，可写空行和 `#` 注释。同一命令中的重复域名只处理一次。转发默认使用国内方案和 `production` 视图组。国际转发用 `--profile global`，可用 `--view` 或 `--view-group` 覆盖默认视图。转发命令默认汇总域名、CNAME 和部署结果。用 `--force --dry-run` 预览重建会移除的子区域和本地解析记录，加 `--detail` 核对逐视图明细。清单内省略 `profile` 时也使用国内方案。国际转发默认通过该方案的 DNS 服务地址递归追踪 CNAME，将原域名及各级目标合并部署。每台 BDDS 只提交一次，并发最多五台。可用 `--follow-cname=false` 或 `--no-follow-cname` 关闭，YAML 单项用 `follow_cname: false`。

同一批次含多种操作、转发方案或重建要求时，使用 YAML 清单。操作按清单顺序执行。

```yaml
tasks:
  - {action: forward, name: app.example.test, profile: local}
  - {action: forward, name: api.example.test, profile: global, force: true}
  - {action: record, name: portal.example.test, addresses: ["192.0.2.20", "192.0.2.21"]}
  - {action: record, name: alias.example.test, cname: origin.example.net, external: true}
  - {action: flush, name: legacy.example.test, servers: ["192.0.2.10"]}
```

- `forward` 和 `record` 可逐项指定 `view` 或 `view_group`，省略时采用日常命令的默认范围。显式 `null`、无效 ID、未知组或同时指定两者会将该项标记为 `invalid`，其余任务按原顺序处理。`addresses` 设置 A，`cname` 设置 CNAME，`override: true` 选择强解析。
- `--force` 或清单中的 `force: true` 会先删除精确匹配的区域（含原有内容），再创建区域及目标配置。先用 `--dry-run` 查看删除范围和重建步骤。删除和重建由多次 BAM 请求完成，重建失败时用逐步结果确认现场状态。
- 批量 DNS 配置逐项写入，连续的 DNS 变更合并部署，每台服务器提交一次。部分写入、待审批或结果未确认会暂停本批后续自动部署。逐项结果保留已执行的步骤和任务编号。
- 缓存仅由显式的 `flush` 操作刷新。混合清单执行到刷新项时会先部署前段 DNS 变更，确认部署成功后再检查缓存节点。`--no-deploy` 可直接按清单执行显式刷新，DNS 变更留在 BAM。
- `flush` 仅刷新指定域名。省略 `--server` 或清单中的 `servers` 时使用配置中的服务器。清单显式填写 `servers: []` 或 `servers: null` 会将该项标记为 `invalid`。程序核对主机密钥和 HA 状态，在符合条件的服务器上执行 `rndc flushname`。`--dry-run` 只做预检。单台服务器的超时可通过 `--host-timeout` 调整。用 `ssh.host_names` 为连接 IP 或 IP:端口标注设备名称，进度和结果会同时显示名称与连接地址。
- 批量 JSON 为任务数组，每项包含域名、操作、状态和适用的变更步骤或服务器结果。中断后尚未执行的任务标记为 `not_started`。

脚本使用 `--json --quiet` 获取带 `schema`、`generated` 和 `result` 的 JSON 文档，例如 `bam dns lookup` 的模式为 `bam.dns.lookup.v1`。`--format json` 与 `--json` 等价，`--format text` 使用原有中文报告。`--quiet` 隐藏执行进度和交互提示。

使用 `--json` 查询时，即使参数校验提前结束，也会输出一个带 `status`、`issues` 和 `result` 的文档。失败原因可从 `issues[].code` 读取，已知参数还会给出 `field` 和 `reason`。例如输入无效的地址时，`bam ip` 返回退出码 2，错误字段为 `target`。

离线 DNS 查询缺少已采集的证据时，`next_actions` 会保留原域名、环境及显式视图。运行 `bam dns zone get corp.example --view 42 --environment lab --json` 后，可审阅 `next_actions[0].cli` 并按元素传给子进程，随后用原命令复查。MCP 对地址分配、部署等人工操作返回 `requires_operator` 和 `result.cli`。缺少的对象、文件或服务类型见 `result.missing_inputs`。

迁移脚本时，读取旧裸数组的 `jq '.[]'` 改为 `jq '.result[]'`，读取旧裸对象字段的 `jq '.state'` 改为 `jq '.result.state'`。根命令单域查询选中单个视图时，`.result` 仍为原始逐记录数组。`bam dns lookup` 和视图组查询返回逐域名、逐视图结果。

退出码 `0` 表示命令完成，`1` 表示失败或结果未确认，`2` 表示参数或配置错误，`130` 表示操作中断。失败或中断时，若已取得部分结果，仍可从 `.result` 读取已完成和未完成的记录。

## 构建与验收

`make check` 检查格式、静态分析、包依赖、竞态、依赖完整性和已知漏洞，并构建二进制。漏洞扫描使用已打补丁的 Go 工具链。本地完整门禁在 Go 1.27.4 下验证，并用 Go 1.26.0 运行测试套件。

```sh
BAM_GO_BIN="$(GOTOOLCHAIN=go1.27.4 go env GOROOT)/bin"
PATH="$BAM_GO_BIN:$PATH" make check
```

DHCP 测试采用原 Ruby 计算规则。例如，`192.0.2.0/24` 的默认地址范围为 `192.0.2.1` 至 `192.0.2.200`。对 `/27` 网段，按原公式计算的结束地址会落到网段外，因此需要显式指定可用范围。

现场验收前，核对目标版本和 `/api/openapi.json`，用 `bam config check --live` 只读检查配置范围。在获准的隔离区域、DHCP 测试客户端和指定缓存节点上验收，并分别记录 BAM 部署终态、DNS 实际响应、DHCP 实际分配和缓存刷新结果。
