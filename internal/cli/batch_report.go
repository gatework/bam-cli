package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/gatework/bam-cli/internal/cache"
)

func taskAction(action string) string {
	switch action {
	case "forward":
		return "配置转发"
	case "record":
		return "配置 DNS 记录"
	case "flush":
		return "刷新缓存"
	default:
		return "任务"
	}
}

func (o *options) writeBatchReport(w io.Writer, results []domainTaskResult, done, failed, pending int) error {
	labels := map[string]string{
		"planned": "预检完成", "complete": "已完成", "unchanged": "配置一致",
		"failed": "失败", "invalid": "参数有误", "partial": "部分完成",
		"unconfirmed": "结果未确认", "rejected": "已拒绝", "pending": "等待审批",
		"not_started": "未执行", "submitted": "已提交部署",
	}
	var report strings.Builder
	groups := map[int]bool{}
	writes := make(plannedRecordWrites)
	var previewWrites bool
	for _, row := range results {
		change, _ := row.Result.(changeResult)
		var prior int
		if o.dryRun {
			prior = writes.previous(row, change)
			if change.DeploymentBlocked {
				row.Error = "前序任务预检未完成，合并部署已暂停。"
			}
		}
		if change.preview != nil {
			fmt.Fprintf(&report, "%d. ", row.Task)
			if prior > 0 {
				fmt.Fprintf(&report, "单项预览 · 与第 %d 项涉及相同域名和视图，执行到本项时会重新读取 BAM。\n   ", prior)
			}
			change.preview.appendPreview(&report, change.Steps, o.detail)
			if row.Error != "" {
				fmt.Fprintf(&report, "   %s\n", row.Error)
			}
			previewWrites = previewWrites || len(change.Steps) != 0
		} else if err := row.appendStatus(&report, labels[row.State]); err != nil {
			return err
		}
		row.appendDeployment(&report, change, groups)
	}
	if previewWrites && o.noDeploy {
		report.WriteString("DNS 变更" + previewWithoutDeployment)
	}
	fmt.Fprintf(&report, "\n共 %d 项 · 成功 %d · 未成功 %d · 未执行 %d\n", len(results), done, failed, pending)
	_, err := io.WriteString(w, report.String())
	if err != nil {
		return fmt.Errorf("写入批量任务结果失败：%w", err)
	}
	return nil
}

type recordScope struct {
	name string
	view int64
}

type plannedRecordWrites map[recordScope]int

// Each task reads BAM independently during dry-run. Identify the last earlier
// write that could change the before-values shown for this task.
func (writes plannedRecordWrites) previous(row domainTaskResult, result changeResult) int {
	var prior int
	for _, view := range result.Views {
		prior = max(prior, writes[recordScope{row.Name, view}])
	}
	for _, s := range result.Steps {
		writes[recordScope{row.Name, s.ViewID}] = row.Task
	}
	return prior
}

func (row domainTaskResult) appendStatus(report *strings.Builder, status string) error {
	fmt.Fprintf(report, "%d. %s · %s · %s\n", row.Task, row.Name, taskAction(row.Action), status)
	if row.CNAMEFrom != "" {
		fmt.Fprintf(report, "   CNAME 来源  %s\n", row.CNAMEFrom)
	}
	if row.Error != "" {
		fmt.Fprintf(report, "   %s\n", row.Error)
	}
	switch result := row.Result.(type) {
	case changeResult:
		appendBatchSteps(report, result.Steps)
	case []cache.Result:
		return writeCacheRows(report, result)
	}
	return nil
}

func appendBatchSteps(report *strings.Builder, steps []step) {
	for _, item := range steps {
		fmt.Fprintf(report, "   %s · %s%s", changeStepLabel(item.State), actionLabel(item.Action), stepScope(item))
		if item.WorkflowID > 0 {
			fmt.Fprintf(report, " · 工作流 %d", item.WorkflowID)
		}
		if old, ok := item.Detail.(zoneInspection); ok && item.State == "planned" {
			report.WriteByte('\n')
			appendRemovalImpact(report, []zoneInspection{old})
			continue
		} else if ok {
			fmt.Fprintf(report, " · 含 %d 个直属子区域、%d 条记录、%d 个角色、%d 条选项", len(old.Children), len(old.Records), len(old.Roles), len(old.Options))
		}
		report.WriteByte('\n')
		if item.State == "planned" {
			if _, ok := item.Detail.(zoneInspection); !ok {
				appendDetails(report, item)
			}
		}
	}
}

func (row domainTaskResult) appendDeployment(report *strings.Builder, result changeResult, groups map[int]bool) {
	if row.previewTargets != nil {
		appendDeploymentTargets(report, row.previewTargets)
		return
	}
	if result.DeploymentGroup > 0 {
		if groups[result.DeploymentGroup] {
			return
		}
		groups[result.DeploymentGroup] = true
	}
	if result.State == "planned" {
		appendDeploymentTargets(report, result.Targets)
	}
	appendDNSDeploymentSummary(report, result.Deployments)
}
