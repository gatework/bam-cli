package operator

import (
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	op "github.com/gatework/netops/operator"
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
	case "batch":
		one("file")
	case "deploy", "deploy.submit":
		parts = []op.HandoffOperand{{Name: "service", Optional: path == "deploy", Values: []string{"dns", "dhcp"}}}
	case "deploy.wait":
		one("task")
	case "dhcp-pool.add", "dhcp-pool.update", "dhcp.range.add", "ipam.network.add", "ipam.network.delete", "ipam.network.update":
		one("cidr")
	case "dhcp.range.delete", "dhcp.range.update":
		one("range-id")
	case "dhcp.reservation.add", "dhcp.reservation.delete", "dhcp.reservation.fix", "dhcp.reservation.update":
		one("ip")
	case "host.add":
		one("domain")
	case "host.resume":
		one("execution-id")
	case "ip-assign":
		parts = []op.HandoffOperand{{Name: "ip"}, {Name: "mac", Optional: true}}
	case "dns":
		parts = []op.HandoffOperand{{Name: "domain"}, {Name: "addresses", Optional: true, Multiple: true}}
	case "dns.blacklist.add", "dns.blacklist.delete", "dns.blacklist.update", "dns.override.set", "dns.record.add", "dns.zone.add", "dns.zone.delete", "dns.zone.update":
		one("domain")
	case "dns.cache.flush", "dns.forward.set", "flush", "forward":
		parts = []op.HandoffOperand{{Name: "domains", Multiple: true, InsteadOf: "file"}}
	case "dns.record.delete", "dns.record.update":
		one("record-id")
	}
	return item.WithHandoffInputs(cmd, parts, func(f *pflag.Flag) bool {
		switch f.Name {
		case "help", "config", "env-file", "json", "format", "quiet", "live", "version", "example":
			return false
		default:
			return true
		}
	})
}
