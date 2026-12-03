// Package operator exposes the bam-cli operator tasks to linked clients.
package operator

import (
	"slices"

	domain "github.com/gatework/bam-cli/internal/cli"
	op "github.com/gatework/netops/operator"
)

// Operations returns the executable tasks and human-operated routes.
func Operations() []op.Operation {
	routes := []op.Route{
		{Path: "ipam.address.get", Effect: "read", Operands: "target"},
		{Path: "ipam.address.list", Effect: "collect", Flags: "mac", Required: "mac"},
		{Path: "ipam.network.get", Effect: "collect", Operands: "network"},
		{Path: "ipam.network.list", Effect: "collect"},
		{Path: "dhcp.range.get", Effect: "collect", Operands: "id", Flags: "network"},
		{Path: "dhcp.range.list", Effect: "collect", Flags: "network", Required: "network"},
		{Path: "dhcp.reservation.get", Effect: "collect", Operands: "ip"},
		{Path: "dhcp.reservation.list", Effect: "collect", Flags: "network", Required: "network"},
		{Path: "dns.blacklist.get", Effect: "collect", Operands: "domain", Flags: "policy-id"},
		{Path: "dns.blacklist.list", Effect: "collect", Flags: "policy-id"},
		{Path: "dns.forward.get", Effect: "collect", Operands: "domain", Flags: "view view-group"},
		{Path: "dns.override.get", Effect: "collect", Operands: "domain", Flags: "view view-group"},
		{Path: "dns.zone.get", Effect: "collect", Operands: "domain", Flags: "view"},
		{Path: "dns.zone.list", Effect: "collect", Flags: "view"},
		{Path: "dns.record.get", Effect: "collect", Operands: "id", Flags: "view zone"},
		{Path: "dns.record.list", Effect: "collect", Flags: "view zone"},
		{Path: "deploy.status", Effect: "collect", Operands: "task"},
		{Path: "dhcp-pool.show", Effect: "collect", Operands: "network", Flags: "detail"},
		{Path: "dhcp-pool", Effect: "collect", Operands: "network", Flags: "detail"},
		{Path: "config.show", Effect: "read"},
		{Path: "config.check", Effect: "read"},
		{Path: "ip", Effect: "collect", Action: "refresh", Operands: "target", Flags: "detail", Fixed: []string{"--live"}},
		{Path: "ip", Effect: "read", Operands: "target", Flags: "detail"},
		{Path: "dns.lookup", Effect: "collect", Operands: "target", Flags: "detail"},
		{Path: "bdds", Effect: "collect"},
		{Path: "", Effect: "collect", Action: "lookup", Operands: "target", Flags: "detail"},
	}
	var linked []op.Route
	for _, route := range routes {
		if route.Effect == "collect" && route.Path != "ip" {
			read := route
			read.Effect = "read"
			linked = append(linked, read)
			if route.Action != "" {
				route.Action += "."
			}
			route.Action += "refresh"
			route.Fixed = append(slices.Clone(route.Fixed), "--live")
		}
		linked = append(linked, route)
	}
	return op.Catalog(domain.OperatorCommands(), domain.RunOperation, linked)
}
