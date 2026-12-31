package operator

import native "github.com/gatework/netops/v2/operator"

// Keep the reviewed grants independent of command discovery. New operations
// stay private until their side effects and resource scope have been reviewed.
func managedAccess(ops []native.Operation) []native.Operation {
	return native.DeclareAccess(ops, []native.AccessGroup{
		{Effect: "collect+plan", Permission: "collect+plan", Scope: "environment", Names: "change.plan"},
		{Effect: "verify", Permission: "verify", Scope: "receipt", Names: "change.verify"},
		{Effect: "read", Permission: "sensitive_read", Scope: "environment", Names: "change.show config.check config.show host.status"},
		{Effect: "read", Permission: "read", Scope: "environment", Names: `
			patrol review bdds deploy.status dhcp-pool
			dhcp.range.get dhcp.range.list dhcp.reservation.get dhcp.reservation.list
			dns.blacklist.get dns.blacklist.list dns-forward.get dns.lookup dns.override.get
			dns.record.get dns.record.list dns.zone.get dns.zone.list
			ip ipam.address.get ipam.address.list ipam.network.get ipam.network.list
		`},
		{Effect: "collect", Permission: "online_read", Scope: "environment", Names: `
			bdds.refresh deploy.status.refresh dhcp-pool.refresh
			dhcp.range.get.refresh dhcp.range.list.refresh
			dhcp.reservation.get.refresh dhcp.reservation.list.refresh
			dns.blacklist.get.refresh dns.blacklist.list.refresh
			dns-forward.get.refresh dns.lookup.refresh dns.override.get.refresh
			dns.record.get.refresh dns.record.list.refresh dns.zone.get.refresh dns.zone.list.refresh
			ip.refresh ipam.address.list.refresh ipam.network.get.refresh ipam.network.list.refresh
		`},
		{Effect: "operator_cli", Permission: "operator_cli", Scope: "environment", Names: `
			change.apply batch receipt deploy deploy.wait dhcp-pool.add dhcp-pool.update
			dhcp.range.add dhcp.range.delete dhcp.range.update
			dhcp.reservation.add dhcp.reservation.delete dhcp.reservation.fix dhcp.reservation.update
			dns dns.blacklist.add dns.blacklist.delete dns.blacklist.update dns.override.set
			dns.record.add dns.record.delete dns.record.update dns.zone.add dns.zone.delete dns.zone.update
			dns-flush dns-forward host host.resume ip-assign
			ipam.network.add ipam.network.delete ipam.network.update
		`},
	})
}
