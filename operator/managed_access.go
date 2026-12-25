package operator

import native "github.com/gatework/netops/operator"

// managedAccess records the reviewed side effects and supported resource bounds.
func managedAccess(ops []native.Operation) []native.Operation {
	return native.DeclareAccess(ops, []native.AccessGroup{
		{Effect: "collect+plan", Permission: "collect+plan", Scope: "environment", Names: "change.plan"},
		{Effect: "verify", Permission: "verify", Scope: "receipt", Names: "change.verify"},
		{Effect: "collect", Permission: "online_read", Scope: "environment", Names: "lookup.refresh bdds.refresh deploy.status.refresh dhcp.range.get.refresh dhcp.range.list.refresh dhcp.reservation.get.refresh dhcp.reservation.list.refresh dhcp-pool.refresh dhcp-pool.show.refresh dns.blacklist.get.refresh dns.blacklist.list.refresh dns.forward.get.refresh dns.lookup.refresh dns.override.get.refresh dns.record.get.refresh dns.record.list.refresh dns.zone.get.refresh dns.zone.list.refresh ip.refresh ipam.address.list.refresh ipam.network.get.refresh ipam.network.list.refresh"},
		{Effect: "operator_cli", Permission: "operator_cli", Scope: "environment", Names: "change.apply batch deploy deploy.submit deploy.wait dhcp.range.add dhcp.range.delete dhcp.range.update dhcp.reservation.add dhcp.reservation.delete dhcp.reservation.fix dhcp.reservation.update dhcp-pool.add dhcp-pool.update dns dns.blacklist.add dns.blacklist.delete dns.blacklist.update dns.cache.flush dns.forward.set dns.override.set dns.record.add dns.record.delete dns.record.update dns.zone.add dns.zone.delete dns.zone.update flush forward host.add host.resume ip-assign ipam.network.add ipam.network.delete ipam.network.update"},
		{Effect: "read", Permission: "read", Scope: "environment", Names: "lookup bdds deploy.status dhcp.range.get dhcp.range.list dhcp.reservation.get dhcp.reservation.list dhcp-pool dhcp-pool.show dns.blacklist.get dns.blacklist.list dns.forward.get dns.lookup dns.override.get dns.record.get dns.record.list dns.zone.get dns.zone.list ip ipam.address.get ipam.address.list ipam.network.get ipam.network.list"},
		{Effect: "read", Permission: "sensitive_read", Scope: "environment", Names: "change.show config.check config.show"},
	})
}
