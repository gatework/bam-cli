package operator

import (
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	op "github.com/gatework/netops/v2/operator"
)

// Positional input names follow the BAM entity and native CLI grammar.
func humanInputs(item op.Operation, root *cobra.Command) op.Operation {
	path := strings.TrimPrefix(item.ID, "bam.")
	cmd, _, err := root.Find(strings.Split(path, "."))
	if err != nil {
		return item
	}
	var parts []op.HandoffOperand
	one := func(name string) { parts = []op.HandoffOperand{{Name: name}} }
	switch path {
	case "receipt":
		parts = []op.HandoffOperand{{Name: "execution-id", Optional: true}}
	case "deploy":
		parts = []op.HandoffOperand{{Name: "service", Values: []string{"dns", "dhcp"}}}
	case "deploy.wait":
		one("task")
	case "dhcp-pool.add", "dhcp-pool.update", "dhcp.range.add", "ipam.network.add", "ipam.network.delete", "ipam.network.update":
		one("cidr")
	case "dhcp.range.delete", "dhcp.range.update":
		one("range-id")
	case "dhcp.reservation.add", "dhcp.reservation.delete", "dhcp.reservation.fix", "dhcp.reservation.update":
		one("ip")
	case "host":
		parts = []op.HandoffOperand{{Name: "domain"}, {Name: "target"}}
	case "host.resume":
		one("execution-id")
	case "ip-assign":
		parts = []op.HandoffOperand{{Name: "ip"}, {Name: "mac", Optional: true}}
	case "dns":
		parts = []op.HandoffOperand{{Name: "domain", InsteadOf: "file"}, {Name: "values", Multiple: true, InsteadOf: "file"}}
	case "dns.blacklist.add", "dns.blacklist.delete", "dns.blacklist.update", "dns.override.set", "dns.record.add", "dns.zone.add", "dns.zone.delete", "dns.zone.update":
		one("domain")
	case "dns-flush", "dns-forward":
		parts = []op.HandoffOperand{{Name: "domains", Multiple: true, InsteadOf: "file"}}
	case "dns.record.delete", "dns.record.update":
		one("record-id")
	}
	return item.WithHandoffInputs(cmd, parts, previewFlag)
}

// Adding a native flag must not implicitly expose an input or give a
// generated command authority to execute or confirm a change.
func previewFlag(f *pflag.Flag) bool {
	switch f.Name {
	case "environment", "detail", "file", "view", "view-group", "network", "zone", "policy-id",
		"ptr", "replace", "external", "override", "force", "profile", "follow-cname", "no-follow-cname",
		"type", "data", "target-id", "ttl", "priority", "weight", "port", "deployment-enabled",
		"mac", "name", "gateway", "block-id", "dns", "start", "end", "range-id",
		"server", "server-id", "host-timeout", "deploy":
		return true
	}
	return false
}
