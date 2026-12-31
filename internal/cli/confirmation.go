package cli

import (
	"errors"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"

	"github.com/gatework/bam-cli/internal/cache"
	"github.com/gatework/bam-cli/internal/report"
	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam/dns"
	ncli "github.com/gatework/netops/v2/cli"
	nterm "github.com/gatework/netops/v2/term"
)

var errPlanChanged = errors.New("任务与预览不符，请重新核对清单")

func (o *options) review(cmd *cobra.Command, api *session, result *changeResult) error {
	destructive := workflow.Destructive(result.Steps)
	if !destructive && !o.deferDeployment && o.confirm == "" && len(result.Views) < 2 {
		return nil
	}
	opts := map[string]string{}
	cmd.Flags().Visit(func(f *pflag.Flag) {
		switch f.Name {
		case "apply", "wait", "confirm", "config", "environment", "json", "format", "quiet", "timeout", "no-input", "detail", "file":
			return
		}
		opts[f.Name] = f.Value.String()
	})
	steps := slices.Clone(result.Steps)
	for i := range steps {
		switch before := steps[i].Before.(type) {
		case dns.Record:
			steps[i].Before = reviewRecord(before)
		case zoneInspection:
			steps[i].Before = reviewZone(before)
		}
	}
	plan := workflow.Review{Environment: api.settings.Environment, Service: api.settings.BAM.URL, ConfigurationID: api.settings.BAM.ConfigurationID,
		Command: cmd.CommandPath(), Arguments: cmd.Flags().Args(), Options: opts, Views: result.Views, Targets: result.Targets, Steps: steps}
	digest, err := plan.Digest()
	if err != nil {
		return err
	}
	result.fingerprint = digest
	if destructive {
		result.PlanDigest = digest
	}
	if !o.apply {
		return nil
	}
	if o.deferDeployment {
		if digest != o.expectedPlan {
			return errPlanChanged
		}
		return nil
	}
	return o.authorize(cmd, result.PlanDigest, []changeResult{*result})
}

func (o *options) authorize(cmd *cobra.Command, digest string, plans []changeResult) error {
	if digest == "" && o.confirm == "" {
		return nil
	}
	if o.confirm != "" {
		if o.confirm != digest {
			return errors.New("变更摘要与当前状态不符，请重新预览")
		}
		return nil
	}
	in, ok := cmd.InOrStdin().(*os.File)
	errOut, tty := cmd.ErrOrStderr().(*os.File)
	if o.noInput || !ok || !tty || !term.IsTerminal(int(in.Fd())) || !term.IsTerminal(int(errOut.Fd())) {
		return ncli.WithIssue(invalid("包含删除或替换，请先预览，再用 --apply --confirm <完整摘要> 执行"), "confirm", "required")
	}
	var summary strings.Builder
	for _, plan := range plans {
		if plan.PlanDigest == "" {
			continue
		}
		plan.State = "planned"
		plan.Steps = slices.Clone(plan.Steps)
		for i := range plan.Steps {
			plan.Steps[i].State = "planned"
		}
		if err := writeChangeReport(&summary, plan); err != nil {
			return err
		}
	}
	prompt := nterm.Prompt{In: in, Out: errOut, Interactive: true}
	summary.WriteString("此操作将删除或替换已有数据，确认执行请输入摘要前 8 位")
	return prompt.ConfirmContext(cmd.Context(), summary.String(), digest[:8], false)
}

func (o *options) previewHint(cmd *cobra.Command, digest string) error {
	if o.json || o.apply || o.task != nil {
		return nil
	}
	_, err := io.WriteString(cmd.OutOrStdout(), report.Preview(digest, o.deploy))
	return err
}

func (o *options) batchPreviewHint(cmd *cobra.Command, rows []domainTaskResult, digest string) error {
	for _, row := range rows {
		if row.State == "planned" {
			return o.previewHint(cmd, digest)
		}
	}
	return nil
}

func (o *options) reviewBatch(cmd *cobra.Command, tasks []domainTask, rows []domainTaskResult) (string, error) {
	plans := make([]changeResult, len(rows))
	fingerprints := make([]string, len(rows))
	var destructive bool
	for i, row := range rows {
		if plan, ok := row.Result.(changeResult); ok {
			plans[i] = plan
			fingerprints[i] = plan.fingerprint
			destructive = destructive || plan.PlanDigest != ""
		} else if hosts, ok := row.Result.([]cache.Result); ok {
			// Default SSH hosts and their HA roles are resolved outside the manifest.
			var err error
			fingerprints[i], err = workflow.Digest(hosts)
			if err != nil {
				return "", err
			}
		}
	}
	digest := ""
	if destructive {
		var err error
		digest, err = workflow.Digest(struct {
			Tasks []domainTask
			Plans []string
		}{tasks, fingerprints})
		if err != nil {
			return "", err
		}
		for i := range rows {
			rows[i].PlanDigest = digest
		}
	}
	if o.apply {
		return digest, o.authorize(cmd, digest, plans)
	}
	return digest, nil
}

// Record.Details and HostDetails.Addresses are omitted by the SDK's projection.
// Include them in the private comparison token without printing them.
func reviewRecord(record dns.Record) any {
	var addresses []dns.Address
	if host, ok := record.Details.(*dns.HostDetails); ok {
		addresses = host.Addresses
	}
	return struct {
		Record    dns.Record
		Details   dns.RecordDetails
		Addresses []dns.Address
	}{record, record.Details, addresses}
}

func reviewZone(zone zoneInspection) any {
	var records []any
	for _, r := range zone.Records {
		records = append(records, reviewRecord(r))
	}
	for _, child := range zone.Children {
		records = append(records, reviewZone(child))
	}
	return struct {
		Zone    dns.Zone
		Roles   []zoneRole
		Options []dns.Option
		Records []any
	}{zone.Zone, zone.Roles, zone.Options, records}
}
