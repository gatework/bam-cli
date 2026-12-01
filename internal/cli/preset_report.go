package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam/dns"
)

func (p preset) writeView(cmd *cobra.Command, o *options, api *session, zone dns.Zone, receipt presetReceipt, err error) error {
	if p.forward {
		return writeForwarding(cmd, api, zone, receipt.forwarding, err)
	}
	if receipt.domain != nil {
		return o.writeDomainReport(cmd, *receipt.domain)
	}
	return nil
}

func writeForwarding(cmd *cobra.Command, api *session, zone dns.Zone, summary forwardingSummary, err error) error {
	var report strings.Builder
	fmt.Fprintf(&report, "%s · ", consoleText(zone.AbsoluteName))
	if cmd.Flags().Changed("view") || cmd.Flags().Changed("view-group") {
		fmt.Fprintf(&report, "视图 %d · ", zone.View.ID)
	}
	if err != nil {
		report.WriteString("转发配置未查全\n")
		return writeReport(cmd.OutOrStdout(), &report)
	}
	fmt.Fprintln(&report, summary.label(api.settings.DNS.ForwarderGroups))
	summary.appendAddresses(&report)
	return writeReport(cmd.OutOrStdout(), &report)
}
