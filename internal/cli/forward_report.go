package cli

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

type forwardOutput struct {
	terminalProgress
	profile  string
	metadata *forwardMetadata
}

func newForwardOutput(cmd *cobra.Command, o *options, profile string) *forwardOutput {
	f := &forwardOutput{terminalProgress: newTerminalProgress(cmd, o.quiet), profile: "国内转发"}
	if profile == "global" {
		f.profile = "国际转发"
	}
	return f
}

func (f *forwardOutput) report(cmd *cobra.Command, rows []domainTaskResult, detail bool, failure error) error {
	var b strings.Builder
	appendBatchScope(&b, rows)
	var deployments []deploymentResult
	unchanged := !slices.ContainsFunc(rows, func(r domainTaskResult) bool { return r.State != "unchanged" })
	for _, row := range rows {
		result, _ := row.Result.(changeResult)
		f.appendRow(&b, row, result, detail, len(rows), unchanged)
		if len(result.Deployments) > 0 {
			deployments = result.Deployments
		}
	}
	if detail {
		for _, d := range deployments {
			writeDeploymentRow(&b, d)
		}
	} else if len(deployments) > 0 {
		appendForwardDeployments(&b, deployments)
	}
	if err := writeReport(cmd.OutOrStdout(), &b); err != nil {
		return errors.Join(err, failure)
	}
	if failure != nil {
		return reportedResultError{failure}
	}
	return nil
}

func appendForwardDeployments(b *strings.Builder, rows []deploymentResult) {
	var ids, exceptions []string
	submitted, completed := 0, 0
	for _, d := range rows {
		if d.TaskID > 0 {
			ids = append(ids, strconv.FormatInt(d.TaskID, 10))
		}
		switch {
		case !d.WaitUnconfirmed && d.State == "COMPLETED":
			completed++
		case !d.WaitUnconfirmed && (d.State == "QUEUED" || d.State == "RUNNING" || d.State == "PENDING"):
			submitted++
		default:
			var line strings.Builder
			writeDeploymentRow(&line, d)
			exceptions = append(exceptions, strings.TrimSpace(line.String()))
		}
	}
	b.WriteString("  DNS 部署")
	if submitted > 0 {
		fmt.Fprintf(b, "  已提交 %d/%d 台", submitted, len(rows))
	}
	if completed > 0 {
		fmt.Fprintf(b, "  已完成 %d/%d 台", completed, len(rows))
	}
	for _, line := range exceptions {
		fmt.Fprintf(b, " · %s", line)
	}
	b.WriteByte('\n')
	if len(ids) > 0 {
		fmt.Fprintf(b, "  部署任务  %s\n", strings.Join(ids, "、"))
	}
}

func (f *forwardOutput) appendRow(b *strings.Builder, row domainTaskResult, result changeResult, detail bool, count int, unchanged bool) {
	scope := fmt.Sprintf("（%d 个视图）", len(result.Views))
	state := map[string]string{"unchanged": "配置已一致", "planned": "变更预览，尚未执行", "complete": "已写入 BAM", "submitted": "已写入 BAM", "not_started": "未执行", "partial": "写入部分完成", "invalid": "参数有误", "pending": "等待审批", "unconfirmed": "结果未确认", "rejected": "写入被拒绝", "failed": "失败"}[row.State]
	if row.State == "partial" && (result.DeploymentGroup > 0 || len(result.Deployments) > 0) {
		state = "已写入 BAM"
	}
	if row.State == "unchanged" {
		scope = ""
		if row.CNAMEFrom == "" && unchanged {
			scope = " · 本次未提交部署"
		}
	}
	if len(result.Views) == 0 || row.State == "planned" {
		scope = ""
	}
	if row.CNAMEFrom != "" {
		fmt.Fprintf(b, "  CNAME  %s · %s%s", row.Name, state, scope)
		if count > 2 {
			fmt.Fprintf(b, "（来自 %s）", row.CNAMEFrom)
		}
		b.WriteByte('\n')
	} else {
		fmt.Fprintf(b, "%s · %s · %s%s\n", row.Name, f.profile, state, scope)
	}
	if row.Error != "" {
		fmt.Fprintf(b, "  %s\n", row.Error)
	}
	if row.State == "planned" {
		f.appendForwardPreview(b, result)
	}
	f.appendSteps(b, result, detail)
	if row.State == "planned" && !result.DeploymentBlocked {
		appendDeploymentTargets(b, result.Targets)
	}
}
func (f *forwardOutput) appendSteps(b *strings.Builder, result changeResult, detail bool) {
	if detail {
		var labels []string
		for _, id := range result.Views {
			labels = append(labels, f.metadata.label(id))
		}
		if len(labels) > 0 {
			fmt.Fprintf(b, "  视图  %s\n", strings.Join(labels, "、"))
		}
	}
	for _, s := range result.Steps {
		if !detail && (s.State == "complete" || s.State == "planned" || s.State == "not_started") {
			continue
		}
		fmt.Fprintf(b, "  %s · %s · %s", f.metadata.label(s.ViewID), actionLabel(s.Action), changeStepLabel(s.State))
		if s.WorkflowID > 0 {
			fmt.Fprintf(b, " · 工作流 %d", s.WorkflowID)
		}
		if z, ok := s.Detail.(zoneInspection); ok {
			appendInspectionDetail(b, z)
		}
		b.WriteByte('\n')
	}
}
