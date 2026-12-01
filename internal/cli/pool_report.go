package cli

import (
	"cmp"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strings"

	"github.com/gatework/bam/deployment"
	"github.com/gatework/bam/dhcp"
	"github.com/gatework/bam/ipam"
)

func (p poolReport) writeResult(w io.Writer, result changeResult, detail, noDeploy bool) error {
	var report strings.Builder
	status, saved := poolWriteStatus(result, noDeploy)
	fmt.Fprintf(&report, "%s · DHCP 地址池 · %s", p.scope.cidr, status)
	if detail && p.current.Network.ID > 0 {
		fmt.Fprintf(&report, "（网段 ID %d）", p.current.Network.ID)
	}
	report.WriteByte('\n')
	if saved {
		p.appendSavedPool(&report, result.Steps, detail)
		if len(result.Deployments) == 0 && len(p.targets) != 0 {
			names := make([]string, 0, len(p.targets))
			for _, target := range p.targets {
				names = append(names, targetLabel(target))
			}
			fmt.Fprintf(&report, "  负责 BDDS  %s\n", strings.Join(names, "、"))
		}
	}
	if detail || !saved || result.State == "partial" {
		appendPoolResultSteps(&report, result.Steps)
	}
	if !saved {
		appendPoolRoleRecovery(&report, result.Steps)
	}
	p.appendPoolDeployments(&report, result.Deployments)
	return writeReport(w, &report)
}

func poolWriteStatus(result changeResult, noDeploy bool) (string, bool) {
	switch result.State {
	case "unchanged":
		return "BAM 配置已一致，本次未写入或部署", true
	case "complete", "submitted":
		if len(result.Steps) == 0 {
			return "BAM 配置已一致", true
		}
		if noDeploy {
			return "配置已保存到 BAM，尚未部署", true
		}
		return "配置已写入 BAM", true
	case "partial":
		if len(result.Deployments) > 0 {
			if len(result.Steps) == 0 {
				return "BAM 配置已一致，部署未全部完成", true
			}
			return "配置已写入 BAM，部署未全部完成", true
		}
		return "BAM 写入部分完成，未提交部署", false
	case "pending":
		return "BAM 写入待处理，未提交部署", false
	case "rejected":
		return "BAM 拒绝写入，未提交部署", false
	case "not_started":
		return "本次未执行 BAM 写入或部署", false
	default:
		return "BAM 写入结果未确认，未提交部署", false
	}
}

func (p poolReport) appendSavedPool(out *strings.Builder, steps []step, detail bool) {
	gateway := p.current.Network.Gateway
	routers := p.optionField("", 3).before
	dns := p.optionField("", 6).before
	for _, item := range steps {
		switch spec := item.Detail.(type) {
		case ipam.NetworkSpec:
			gateway = spec.Gateway
		case netip.Addr:
			gateway = &spec
		case dhcp.ClientOptionSpec:
			value := spec.Value
			if actual, ok := item.Result.(dhcp.Option); ok && !actual.Value.IsZero() {
				value = actual.Value
			}
			switch spec.Code {
			case 3:
				routers = poolOptionValue(value)
			case 6:
				dns = poolOptionValue(value)
			}
		}
		if actual, ok := item.Result.(ipam.Network); ok && actual.Gateway != nil {
			gateway = actual.Gateway
		}
	}
	fmt.Fprintf(out, "  地址池范围  %s\n", p.savedRange(steps, detail))
	gatewayIP := "未配置"
	if gateway != nil && gateway.IsValid() {
		gatewayIP = gateway.String()
	}
	if gatewayIP == routers {
		fmt.Fprintf(out, "  网关（含 DHCP Option 3）  %s\n", gatewayIP)
	} else {
		fmt.Fprintf(out, "  网段网关  %s\n  DHCP 网关（Option 3）  %s\n", gatewayIP, routers)
	}
	fmt.Fprintf(out, "  客户端 DNS（Option 6）  %s\n", dns)
}

func (p poolReport) savedRange(steps []step, detail bool) string {
	for _, item := range steps {
		if item.Action == "create_range" || item.Action == "update_range" {
			actual, _ := item.Result.(dhcp.Range)
			requested, _ := item.Detail.(string)
			return poolRangeText(cmp.Or(actual.Range, requested))
		}
	}
	var ranges []string
	for _, entry := range p.current.Ranges {
		text := poolRangeText(entry.Range)
		if p.input.rangeID != 0 && p.input.rangeID != entry.ID ||
			!p.input.update && p.input.start != "" && text != p.input.start+"-"+p.input.end {
			continue
		}
		if detail && entry.ID > 0 {
			text += fmt.Sprintf("（ID %d）", entry.ID)
		}
		ranges = append(ranges, text)
	}
	return cmp.Or(strings.Join(ranges, "、"), "未配置")
}

func poolRangeText(raw string) string {
	interval, err := parsePoolRange(raw)
	if err != nil {
		return "BAM 范围无法识别"
	}
	return interval.String()
}

func appendPoolResultSteps(out *strings.Builder, steps []step) {
	for _, item := range steps {
		state := changeStepLabel(item.State)
		if item.State == "pending" && item.WorkflowID > 0 {
			state = "待审批"
		}
		fmt.Fprintf(out, "  %s  %s", state, actionLabel(item.Action))
		switch spec := item.Detail.(type) {
		case dhcp.ClientOptionSpec:
			fmt.Fprintf(out, "（Option %d）", spec.Code)
		case poolRoleBinding:
			fmt.Fprintf(out, " · %s", spec.describe())
		}
		if id := poolStepID(item); id > 0 {
			fmt.Fprintf(out, " · 对象 ID %d", id)
		}
		if item.WorkflowID > 0 {
			fmt.Fprintf(out, " · 审批工作流 %d", item.WorkflowID)
		}
		out.WriteByte('\n')
	}
}

func poolStepID(item step) int64 {
	switch row := item.Result.(type) {
	case ipam.Block:
		return cmp.Or(row.ID, item.ObjectID)
	case ipam.Network:
		return cmp.Or(row.ID, item.ObjectID)
	case dhcp.Role:
		return cmp.Or(row.ID, item.ObjectID)
	case dhcp.Option:
		return cmp.Or(row.ID, item.ObjectID)
	case dhcp.Range:
		return cmp.Or(row.ID, item.ObjectID)
	default:
		return item.ObjectID
	}
}

func (p poolReport) appendPoolDeployments(out *strings.Builder, rows []deploymentResult) {
	for _, row := range rows {
		if p.input.server != "" && len(p.targets) == 1 && p.targets[0].ServerID == row.ServerID {
			out.WriteString("  DHCP 主服务器部署  ")
		} else {
			out.WriteString("  BDDS 部署  ")
		}
		appendDeployment(out, row, p.configPath)
		if len(rows) != 1 || row.TaskID <= 0 || row.WaitUnconfirmed {
			continue
		}
		switch row.State {
		case string(deployment.StatePending), string(deployment.StateQueued), string(deployment.StateRunning), string(deployment.StateCancelling):
			if command := deployStatusCommand(os.Args[0], p.configPath, row.TaskID); command != "" {
				fmt.Fprintf(out, "  查询进度  %s\n", command)
			}
		}
	}
}
