# 从 bam-cli v0.4.0 迁移

**升级前先检查所有脚本中的写操作。** 普通变更不带选项时预览，退出码为 0 也可能尚未写入。仅用退出码判断发布成功的脚本需要同时核对结果状态。旧命令名没有兼容别名。

## 先选操作，再选执行方式

下面的右栏均为查询或预览。先核对环境、配置 ID、视图和目标设备，再按下一张表选择执行方式。

| 原写法 | 当前写法 |
| --- | --- |
| `bam app.example.com` | `bam dns app.example.com` |
| `bam a.example.com b.example.com` | `bam dns lookup a.example.com b.example.com` |
| `bam dns app.example.com 192.0.2.2` | 写法相同，默认预览添加缺少的 IPv4 值 |
| `bam dns www.example.com --cname app.example.com` | `bam dns www.example.com app.example.com` |
| `bam ip 192.0.2.2 --live` | `bam ip 192.0.2.2`，按 MAC 查询也使用 `bam ip` |
| `bam ip-assign 192.0.2.2` | 写法相同，预览固化当前 MAC，指定绑定时在地址后写 MAC |
| `bam host add node.example.com --network 192.0.2.0/24 --ip 192.0.2.2` | `bam host node.example.com 192.0.2.2`，自动确认所属网段 |
| `bam host add node.example.com --network 192.0.2.0/24 --next` | `bam host node.example.com 192.0.2.0/24` |
| `bam dhcp-pool 192.0.2.0/24` | 查询写法相同。开通用 `bam dhcp-pool add 192.0.2.0/24` |
| `bam forward app.example.com --profile global` | `bam dns-forward app.example.com --profile global`，关闭 CNAME 追踪用 `--follow-cname=false` |
| `bam flush --file domains.txt` | `bam dns-flush -f domains.txt` |
| `bam batch changes.yml` | `bam batch -f changes.yml` |
| `bam deploy dhcp --network 192.0.2.0/24` | 写法相同，先列出设备，加 `--apply` 才提交 |

**两个域名跟在 `bam dns` 后表示 CNAME 变更。** 批量查询请始终写 `bam dns lookup`。原生查询默认联机，查看已保存快照用 `--offline`。保留 `bam config check --live` 做配置联机检查。

| 原意 | 普通变更的新选项 |
| --- | --- |
| `--dry-run` 仅预览对象 | 省略执行选项 |
| 一并预览部署目标 | `--deploy` |
| `--no-deploy` 只保存 | `--apply` |
| 原来默认保存并部署 | `--apply --deploy` |
| 原来保存并等待部署 | `--apply --deploy --wait` |
| 单独部署或刷新缓存 | `bam deploy dns --apply` 或 `bam dns-flush app.example.com --apply` |

普通命令使用 `--dry-run` 或 `--no-deploy` 会以 2 退出，布尔值写成 false 也一样。专用审批流程 `bam change` 保留 `--plan`、`--show`、`--apply <摘要> --confirm <摘要>`、`--verify` 和只保存的 `--no-deploy`。服务部署另行授权。

## 文件和脚本

在流水线中使用 `--json`，只解析标准输出。诊断写入标准错误。下面的命令只预览，文本清单每行按 `bam dns` 后的业务数据填写，选项放在命令行上。

```sh
printf '%s\n' 'app.example.com 192.0.2.2' 'api.example.com 192.0.2.3' |
  bam dns -f - --timeout 30s --json > preview.json
```

多种任务混用时传入 `bam batch -f changes.yml`。整批预检通过后才开始执行。同一域名和视图的地址合到一行。若前一条记录任务会影响后一条，预览返回 `conflicts_with` 指向前一项的序号，执行前整批停止。YAML 字段不接受显式 null，布尔值写 true 或 false。整批预检后，执行每项前重新比对计划。父区域或部署设备变化时停止后续任务，检查已完成的步骤再重新预览。涉及前置变更后刷新缓存时，必须同时选择部署。BAM 请求间没有跨对象事务，后续失败不会撤销已保存的步骤。

### 删除和替换

普通预览遇到破坏性步骤会提供完整摘要。交互终端中可按提示输入前 8 位。JSON、静默模式、标准输入清单和无终端的执行需要显式传入完整摘要。先生成供审核的文件。

```sh
set -eu
bam dns app.example.com 192.0.2.2 --replace --deploy --json > review.json
jq -e '.result.state == "planned" and (.result.plan_digest | length == 64)' review.json
```

如果预览只增加地址，可能无需确认。请核对实际步骤。审批后让执行作业读取已经核准且不可被输入方替换的文件，保留预览时的环境、数据和部署选择。

```sh
set -eu
digest=$(jq -er '.result.plan_digest | select(length == 64)' approved.json)
bam dns app.example.com 192.0.2.2 --replace --deploy --apply --wait \
  --confirm "$digest" --json > receipt.json
jq -e '.result.state == "complete"' receipt.json
```

清单使用 `.result[0].plan_digest`，同一批次的每行共享这个摘要。切勿取行内嵌套的单项摘要来批准整批。摘要用于比较计划，权限仍由凭据和上游审批控制。摘要失效时重新核对差异，避免在执行作业中自动生成新摘要并重试。

### 核对回执

- 退出码 0 表示命令按请求完成。普通变更的 `planned` 表示预览，`unchanged` 表示无需写入，`submitted` 表示已提交部署。只保存时的 `complete` 不能证明设备已上线。脚本应按 `schema` 解析各命令的 `result`。
- 退出码 1 表示执行失败或结果未确认。检查 `issues`、逐项状态、已完成步骤和部署 ID。保留失败回执，用 `bam deploy status ID` 或 `bam deploy wait ID` 核对部署。主机上线使用 `bam host resume ID` 复查。
- 退出码 2 表示参数或配置错误。文本清单的行级错误可按 `issues[].field` 中的 `file[行号]` 定位。退出码 130 表示操作被中断。发生中断后也要先核对回执。

## 配置和发布顺序

1. 将服务地址改为 HTTPS，配置受信 CA。移除 YAML 中的 `bam.password` 和 `ssh.password`，按[配置示例](../bam.example.yml)选择一种 BAM 凭据和适当的 SSH 认证。使用受控代理时，预览严格检查主机密钥。
2. 核对环境对应的配置文件。非默认环境使用 `~/.gatework/environments/<名称>/config/bam.yml`。从 YAML 移除 `environment`。日常 DNS 优先用 `dns.view_groups.default`，否则用 `dns.default_view`。旧的 `production` 组需显式指定。新网段的 DNS 服务器来自 `dhcp.default_dns` 或 `--dns`。
3. 先执行 `bam config check`。在获准环境中执行 `bam config check --live`、只读查询和预览，再分批切换写入脚本。
4. bam-cli v0.5.0 使用 [BAM SDK v0.6.0](https://github.com/gatework/bam/releases/tag/v0.6.0)、net-connector v0.22.0 和 netops v0.25.0。审批流程直接使用 SDK 的强 ETag 和 If-Match 校验。在集成环境运行 `GOWORK=off make check`，按[验收清单](production-acceptance.md)核对发行二进制。
5. CLI 发布后再单独迁移 `netops-cli` 和 `net-mcp`。按[操作目录迁移说明](operator-migration.md)复核权限、路由、快照和测试。升级前检查 `baseline`、`fabric`、`firemon` 的已发布版本能否与选中的 net-connector 一起编译。在两个下游分别使用发布依赖运行 `make check`，避免本地工作区掩盖版本不一致。
