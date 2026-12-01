package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/gatework/bam/deployment"
)

type dnsRecordSummary struct {
	name   string
	kind   string
	values []string
}

func (r recordSet) summary(name string) *dnsRecordSummary {
	if r.cname != "" {
		return &dnsRecordSummary{name: name, kind: "CNAME", values: []string{r.cname}}
	}
	values := make([]string, 0, len(r.addresses))
	for _, addr := range r.addresses {
		values = append(values, addr.String())
	}
	return &dnsRecordSummary{name: name, kind: "A", values: values}
}

func writeDNSRecordSummary(w io.Writer, result changeResult) error {
	var report strings.Builder
	row := result.dnsRecord
	status := "写入未完成"
	switch {
	case result.State == "unchanged":
		status = "配置已一致"
	case result.State == "pending":
		status = "等待审批"
	case result.State == "complete" || result.State == "submitted" || len(result.Deployments) != 0:
		status = "已写入 BAM"
	}
	fmt.Fprintf(&report, "%s · %s\n  %s  %s\n", row.name, status, row.kind, strings.Join(row.values, "、"))
	if len(result.Views) > 1 {
		fmt.Fprintf(&report, "  目标视图  %d 个\n", len(result.Views))
	}
	appendDNSDeploymentSummary(&report, result.Deployments)
	return writeReport(w, &report)
}

func appendDNSDeploymentSummary(report *strings.Builder, rows []deploymentResult) {
	if len(rows) == 0 {
		return
	}
	completed, submitted, rejected, exceptions := 0, 0, 0, 0
	for _, row := range rows {
		if row.WaitUnconfirmed {
			exceptions++
			continue
		}
		if row.State == "rejected" {
			rejected++
			continue
		}
		switch deployment.State(row.State) { //nolint:exhaustive // Unknown and unsuccessful responses are shown individually.
		case deployment.StateCompleted:
			completed++
		case deployment.StatePending, deployment.StateQueued, deployment.StateRunning:
			submitted++
		default:
			exceptions++
		}
	}
	report.WriteString("DNS 部署")
	if completed != 0 {
		fmt.Fprintf(report, " · 已完成 %d 台", completed)
	}
	if submitted != 0 {
		fmt.Fprintf(report, " · 已提交 %d 台", submitted)
	}
	if rejected != 0 {
		fmt.Fprintf(report, " · 提交失败 %d 台", rejected)
	}
	if exceptions != 0 {
		fmt.Fprintf(report, " · 需核对 %d 台", exceptions)
	}
	report.WriteByte('\n')
	var tasks []string
	for _, row := range rows {
		if row.WaitUnconfirmed {
			writeDeploymentRow(report, row)
			continue
		}
		switch deployment.State(row.State) { //nolint:exhaustive // Only routine states are summarized above.
		case deployment.StateCompleted:
			continue
		case deployment.StatePending, deployment.StateQueued, deployment.StateRunning:
			target := deploymentTarget{ServerID: row.ServerID, ServerName: row.ServerName, ServerIP: row.ServerIP}
			tasks = append(tasks, fmt.Sprintf("%s %d", targetLabel(target), row.TaskID))
		default:
			writeDeploymentRow(report, row)
		}
	}
	if len(tasks) > 0 {
		fmt.Fprintf(report, "已提交任务  %s · 用 bam deploy status <任务ID> 查询\n", strings.Join(tasks, "、"))
	}
}
