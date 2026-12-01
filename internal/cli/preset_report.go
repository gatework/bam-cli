package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

func (p preset) getReadable(cmd *cobra.Command, o *options, api *session, name string, views []int64) error {
	var failure error
	for _, view := range views {
		if err := p.describeView(cmd, o, api, name, view); err != nil {
			failure = errors.Join(failure, fmt.Errorf("视图 %d：%w", view, err))
		}
	}
	return failure
}

func (p preset) describeView(cmd *cobra.Command, o *options, api *session, name string, view int64) error {
	ctx := cmd.Context()
	zone, err := lookupZone(ctx, api.client, view, name)
	if err != nil {
		return err
	}
	if p.forward {
		return writeForwarding(cmd, api, zone)
	}
	items, err := collect(dns.New(api.client).Records(zone.ID).All(ctx, bam.ListOptions{}))
	if err != nil {
		return err
	}
	return o.listRecords(cmd, api, zone, items, name)
}

func writeForwarding(cmd *cobra.Command, api *session, zone dns.Zone) error {
	summary, err := api.zoneForwarding(cmd.Context(), zone)
	var report strings.Builder
	fmt.Fprintf(&report, "%s · ", consoleText(zone.AbsoluteName))
	if cmd.Flags().Changed("view") || cmd.Flags().Changed("view-group") {
		fmt.Fprintf(&report, "视图 %d · ", zone.View.ID)
	}
	if err != nil {
		report.WriteString("转发配置未查全\n")
		return errors.Join(writeReport(cmd.OutOrStdout(), &report), fmt.Errorf("读取 DNS 转发配置失败：%w", err))
	}
	fmt.Fprintln(&report, summary.label(api.settings.DNS.ForwarderGroups))
	summary.appendAddresses(&report)
	return writeReport(cmd.OutOrStdout(), &report)
}
