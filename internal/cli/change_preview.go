package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam/dhcp"
	"github.com/gatework/bam/dns"
)

// Each planner describes its own before/after values using the reads that
// produced the steps. Deployment is shared across direct and batch reports.
type changePreview interface {
	appendPreview(out *strings.Builder, steps []step, detail bool)
}

func (o *options) previewFlag(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&o.detail, "detail", false, "展开前后值、执行步骤和资源 ID")
}

func (result changeResult) appendScope(out *strings.Builder) {
	if result.Environment != "" {
		fmt.Fprintf(out, "环境  %s · %s · 配置 %d\n", consoleText(result.Environment), consoleText(result.Server), result.Configuration)
	}
}

func appendBatchScope(out *strings.Builder, rows []domainTaskResult) {
	for _, row := range rows {
		if change, ok := row.Result.(changeResult); ok && change.State == "planned" {
			change.appendScope(out)
			return
		}
	}
}

func (o *options) writePreview(w io.Writer, result changeResult) error {
	var report strings.Builder
	result.appendScope(&report)
	result.preview.appendPreview(&report, result.Steps, o.detail)
	if !o.deploy && len(result.Steps) > 0 {
		report.WriteString(previewWithoutDeployment)
	} else {
		appendDeploymentTargets(&report, result.Targets)
	}
	return writeReport(w, &report)
}

const previewWithoutDeployment = "执行时仅写入 BAM，部署完成后才会在 BDDS 上生效。\n"

func appendPreviewSteps(out *strings.Builder, steps []step) {
	for _, s := range steps {
		fmt.Fprintf(out, "    %s", actionLabel(s.Action))
		if s.ObjectID > 0 {
			fmt.Fprintf(out, "（ID %d）", s.ObjectID)
		}
		switch spec := s.Detail.(type) {
		case dns.GenericRecordSpec:
			fmt.Fprintf(out, " · %s %s", spec.RecordType, consoleText(spec.RData))
		case dns.RoleSpec:
			fmt.Fprintf(out, " · %s", previewRole(spec.RoleType, spec.Interfaces))
		case dhcp.ClientOptionSpec:
			fmt.Fprintf(out, " · Option %d", spec.Code)
		case poolRoleBinding:
			fmt.Fprintf(out, " · %s", spec.describe())
		}
		out.WriteByte('\n')
	}
}
