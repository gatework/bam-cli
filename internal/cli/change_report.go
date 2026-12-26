package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/gatework/bam/deployment"
	"github.com/gatework/bam/dhcp"
	"github.com/gatework/bam/ipam"
)

func stepScope(item step) string {
	var scope strings.Builder
	if item.ViewID > 0 {
		fmt.Fprintf(&scope, "，视图 %d", item.ViewID)
	}
	if item.ParentZoneID > 0 {
		fmt.Fprintf(&scope, "，父区域 %d", item.ParentZoneID)
	}
	if item.ZoneID > 0 {
		fmt.Fprintf(&scope, "，区域 %d", item.ZoneID)
	}
	if item.TargetID > 0 {
		fmt.Fprintf(&scope, "，关联目标 %d", item.TargetID)
	}
	if item.ObjectID > 0 {
		fmt.Fprintf(&scope, "，对象 %d", item.ObjectID)
	}
	return scope.String()
}

func writeChangeReport(w io.Writer, result changeResult) error {
	if result.dnsRecord != nil && result.State != "planned" {
		return writeDNSRecordSummary(w, result)
	}
	if result.Binding != nil {
		return writeAddressLookup(w, *result.Binding)
	}
	if isFixedBinding(result.Steps) && result.Steps[0].State == "complete" {
		if addr, ok := result.Steps[0].Result.(ipam.Address); ok && addr.Address.IsValid() {
			return writeFixedBinding(w, addr, result)
		}
	}
	var report strings.Builder
	if result.State == "planned" {
		result.appendScope(&report)
	}
	label := map[string]string{
		"unchanged": "配置已符合预期", "planned": "变更预览", "complete": "变更已完成",
		"pending": "变更待处理", "not_started": "变更未执行", "partial": "变更部分完成", "rejected": "变更已被拒绝",
		"unconfirmed": "变更结果未确认", "submitted": "配置已变更，部署任务已提交",
	}[result.State]
	if result.State == "partial" && len(result.Deployments) != 0 {
		label = "BAM 配置已写入，部署未全部成功"
	}
	fmt.Fprintln(&report, label)
	for _, item := range result.Steps {
		fmt.Fprintf(&report, "  %s  %s%s", changeStepLabel(item.State), actionLabel(item.Action), stepScope(item))
		if item.WorkflowID > 0 {
			fmt.Fprintf(&report, "，工作流 %d", item.WorkflowID)
		}
		report.WriteByte('\n')
		if old, ok := item.Detail.(zoneInspection); ok && item.State == "planned" {
			appendRemovalImpact(&report, []zoneInspection{old})
		} else {
			appendDetails(&report, item)
		}
	}
	if result.State == "planned" {
		appendDeploymentTargets(&report, result.Targets)
	}
	for _, row := range result.Deployments {
		writeDeploymentRow(&report, row)
	}
	return writeReport(w, &report)
}

func appendPoolRoleRecovery(report *strings.Builder, steps []step) {
	var newNetwork bool
	var advice string
	var flags []string
	for _, item := range steps {
		switch item.Action {
		case "create_network":
			newNetwork = item.State == "complete"
		case "create_dhcp_role":
			switch item.State {
			case "not_started":
				advice = "DHCP 主角色尚未提交。请用原命令重新预览"
			case "pending", "rejected", "unconfirmed":
				advice = "请先确认 DHCP 角色的审批或写入状态，再用原命令重新预览"
			}
		}
		option, ok := item.Detail.(dhcp.ClientOptionSpec)
		if !newNetwork || advice == "" || !ok || item.State != "not_started" {
			continue
		}
		var addresses []string
		if err := option.Value.Decode(&addresses); err != nil || len(addresses) == 0 {
			continue
		}
		switch option.Code {
		case 3:
			flags = append(flags, "--gateway", addresses[0])
		case 6:
			flags = append(flags, "--dns", strings.Join(addresses, ","))
		}
	}
	if len(flags) != 0 {
		fmt.Fprintf(report, "网段已创建。%s，显式指定以下参数。\n  %s\n", advice, strings.Join(flags, " "))
	}
}

func writeFixedBinding(w io.Writer, addr ipam.Address, result changeResult) error {
	var report strings.Builder
	fmt.Fprintf(&report, "%s 已固化", addr.Address)
	if addr.MACAddress != nil && addr.MACAddress.Address.IsValid() {
		fmt.Fprintf(&report, " · MAC %s", strings.ReplaceAll(addr.MACAddress.Address.String(), "-", ":"))
	}
	report.WriteByte('\n')
	for _, row := range result.Deployments {
		if len(result.Deployments) == 1 && result.State != "partial" && row.TaskID > 0 &&
			row.ServerName == "" && row.ServerIP == "" && !row.WaitUnconfirmed && row.State != string(deployment.StateCompletedWithWarnings) {
			fmt.Fprintf(&report, "DHCP 部署%s · 任务 %d\n", deploymentState(row.State), row.TaskID)
		} else {
			report.WriteString("DHCP 部署 · ")
			writeDeploymentRow(&report, row)
		}
	}
	return writeReport(w, &report)
}

func changeStepLabel(state string) string {
	return map[string]string{
		"planned": "待执行", "complete": "已完成", "pending": "待处理",
		"rejected": "已拒绝", "unconfirmed": "结果未确认", "not_started": "未执行",
	}[state]
}

func appendDetails(report *strings.Builder, item step) {
	data := item.Result
	if data == nil {
		data = item.Detail
	}
	if address, ok := data.(ipam.Address); ok && address.Address.IsValid() {
		fmt.Fprintf(report, "    %s · %s", address.Address, allocationLabel(address.State))
		if address.MACAddress != nil && address.MACAddress.Address.IsValid() {
			fmt.Fprintf(report, " · MAC %s", strings.ReplaceAll(address.MACAddress.Address.String(), "-", ":"))
		}
		report.WriteByte('\n')
		return
	}
	if data != nil {
		raw, err := json.MarshalIndent(data, "    ", "  ")
		if err == nil {
			fmt.Fprintf(report, "    %s\n", raw)
		}
	}
}

func writeDeployments(w io.Writer, rows []deploymentResult) error {
	var report strings.Builder
	for _, row := range rows {
		writeDeploymentRow(&report, row)
	}
	return writeReport(w, &report)
}

func deployStatusCommand(executable, configPath string, taskID int64) string {
	if filepath.Base(executable) != "bam" {
		executable = "bam"
	}
	// Keep printed commands on one line and quote paths as literal shell arguments.
	if strings.ContainsFunc(executable, unicode.IsControl) || strings.ContainsFunc(configPath, unicode.IsControl) {
		return ""
	}
	quote := func(s string) string {
		const simple = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./-"
		if strings.Trim(s, simple) == "" {
			return s
		}
		return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
	}
	command := fmt.Sprintf("%s deploy status %d", quote(executable), taskID)
	if configPath != "" {
		command += " --config " + quote(configPath)
	}
	return command
}

func writeDeploymentRow(report *strings.Builder, row deploymentResult) {
	appendDeployment(report, row, "")
}

func appendDeployment(report *strings.Builder, row deploymentResult, configPath string) {
	target := deploymentTarget{ServerID: row.ServerID, ServerName: row.ServerName, ServerIP: row.ServerIP}
	status := deploymentState(row.State)
	switch {
	case row.WaitUnconfirmed:
		status = "尚未确认部署终态"
	case row.State == "rejected":
		status = "BAM 拒绝提交部署"
	case row.State == "unconfirmed":
		status = "提交结果未确认，请先核对该节点的部署历史"
	}
	fmt.Fprintf(report, "%s · %s", targetLabel(target), status)
	if row.TaskID > 0 {
		fmt.Fprintf(report, " · 任务 %d", row.TaskID)
		if row.WaitUnconfirmed || row.State == "unconfirmed" {
			if cmd := deployStatusCommand(os.Args[0], configPath, row.TaskID); cmd != "" {
				fmt.Fprintf(report, " · %s", cmd)
			}
		}
	}
	if row.WorkflowID > 0 {
		fmt.Fprintf(report, "，工作流 %d", row.WorkflowID)
	}
	if row.Message != "" && (row.State == "unconfirmed" || row.State == string(deployment.StateFailed) || row.State == string(deployment.StateCompletedWithWarnings)) {
		fmt.Fprintf(report, "，%s", consoleText(row.Message))
	}
	report.WriteByte('\n')
}

func appendDeploymentTargets(report *strings.Builder, targets []deploymentTarget) {
	if len(targets) == 0 {
		return
	}
	labels := make([]string, 0, len(targets))
	for _, target := range targets {
		labels = append(labels, targetLabel(target))
	}
	fmt.Fprintf(report, "拟部署节点  %s\n", strings.Join(labels, "、"))
}

func writeDeploymentTask(w io.Writer, task deployment.Task) error {
	var report strings.Builder
	fmt.Fprintf(&report, "部署任务 %d  %s\n", task.ID, deploymentState(string(task.State)))
	if task.Service != "" {
		fmt.Fprintf(&report, "服务  %s\n", task.Service)
	}
	if task.ID > 0 {
		fmt.Fprintf(&report, "进度  %d%%\n", task.PercentComplete)
	}
	if task.Message != "" {
		fmt.Fprintf(&report, "说明  %s\n", consoleText(task.Message))
	}
	return writeReport(w, &report)
}

func writeReport(w io.Writer, report *strings.Builder) error {
	_, err := io.WriteString(w, report.String())
	if err != nil {
		return fmt.Errorf("写入操作结果失败：%w", err)
	}
	return nil
}
