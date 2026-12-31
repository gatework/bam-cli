package operator

import (
	"context"

	domain "github.com/gatework/bam-cli/internal/cli"
	"github.com/gatework/netops/v2/patrol"
)

// ReadPatrol returns a projected view of the same offline observations as the CLI.
func ReadPatrol(ctx context.Context, q patrol.Query) (patrol.Report, error) {
	return domain.ReadPatrol(ctx, q)
}

// PatrolTemplate describes optional DNS record checks for config/bam/patrol.yml.
const PatrolTemplate = `# 仅离线复查已保存的 bam dns lookup 查询，不启动采集。
# 查不到同一查询最近的成功回执时，保留原快照并注明本次缺口。
# 每个目标选择一个视图。可重复列出同一域名在不同视图的预期值。
# view 为 DNS 视图 ID。type 支持 A、AAAA、CNAME。expected 是完整预期集合。
# targets:
#   - name: 核心业务内网
#     domain: app.example.com
#     view: 1
#     type: A
#     expected: ["192.0.2.10"]
#     severity: high
`
