package cli

import (
	"context"
	"io"
	"strings"

	"github.com/spf13/cobra"

	op "github.com/gatework/netops/v2/operator"
)

// OperatorCommands returns a fresh command tree for operation discovery.
func OperatorCommands() *cobra.Command { return newRoot(&options{}) }

// RunOperation executes a validated linked invocation with caller-owned output.
func RunOperation(ctx context.Context, args []string, out, errOut io.Writer) int {
	return runWithInput(ctx, args, out, errOut, strings.NewReader(""), true)
}

func addressRoute() op.Route {
	return op.Route{Path: "ip", Operands: "target", Flags: "detail"}
}

func dnsLookupRoute() op.Route {
	return op.Route{Path: "dns.lookup", Operands: "target", Tail: "targets", Flags: "detail view view-group client-matches"}
}

func refreshRoute(route op.Route) op.Route {
	route.Action, route.Effect = "refresh", "collect"
	return route
}

// snapshotRoutes is the common list of cacheable native commands, linked
// queries and their scope flags. Address registration has its own storage.
func snapshotRoutes() []op.Route {
	return []op.Route{
		{Path: "ipam.address.list", Flags: "mac", Required: "mac"},
		{Path: "ipam.network.get", Operands: "network"},
		{Path: "ipam.network.list"},
		{Path: "dhcp.range.get", Operands: "id", Flags: "network"},
		{Path: "dhcp.range.list", Flags: "network", Required: "network"},
		{Path: "dhcp.reservation.get", Operands: "ip"},
		{Path: "dhcp.reservation.list", Flags: "network", Required: "network"},
		{Path: "dns.blacklist.get", Operands: "domain", Flags: "policy-id"},
		{Path: "dns.blacklist.list", Flags: "policy-id"},
		{Path: "dns-forward.get", Operands: "domain", Flags: "view view-group"},
		{Path: "dns.override.get", Operands: "domain", Flags: "view view-group"},
		{Path: "dns.zone.get", Operands: "domain", Flags: "view"},
		{Path: "dns.zone.list", Flags: "view"},
		{Path: "dns.record.get", Operands: "id", Flags: "view zone", Required: "zone"},
		{Path: "dns.record.list", Tail: "targets", Flags: "view zone detail"},
		{Path: "deploy.status", Operands: "task"},
		{Path: "dhcp-pool", Operands: "network"},
		dnsLookupRoute(),
		{Path: "bdds", Flags: "detail"},
	}
}

// QueryRoutes declares native and linked BAM query and refresh forms.
// netops binds --offline to read routes. A refresh uses the native online
// default, and neither transport accepts a caller-selected mode.
func QueryRoutes() []op.Route {
	linked := []op.Route{
		{Path: "config.show", Effect: "read"},
		{Path: "config.check", Effect: "read"},
		{Path: "host.status", Effect: "read", Operands: "execution_id"},
		{Path: "ipam.address.get", Effect: "read", Operands: "target", Flags: "detail"},
	}
	routes := append(snapshotRoutes(), addressRoute())
	for _, route := range routes {
		route.Effect = "read"
		linked = append(linked, route, refreshRoute(route))
	}
	return linked
}
