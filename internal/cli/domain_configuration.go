package cli

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

// roleEndpoint retains service addresses returned by BAM's role/interface relationship.
type roleEndpoint struct {
	dns.RoleInterface
	ServiceIPv4 netip.Addr `json:"servicesIpv4Address"`
	ServiceIPv6 netip.Addr `json:"servicesIpv6Address"`
	Primary     netip.Addr `json:"primaryAddress"`
	Secondary   netip.Addr `json:"secondaryAddress"`
	Management  netip.Addr `json:"managementAddress"`
}

type forwardingSummary struct {
	configured bool
	addresses  []netip.Addr
}

func (api *session) zoneForwarding(ctx context.Context, zone dns.Zone) (forwardingSummary, error) {
	roles, err := dnsRoles(ctx, api.client, "zones", zone.ID)
	if err != nil {
		return forwardingSummary{}, err
	}
	return summarizeForwarding(roles, func(role int64, purpose string) ([]netip.Addr, error) {
		return roleAddresses(ctx, api.client, role, purpose)
	})
}

func (f forwardingSummary) label(groups map[string][]netip.Addr) string {
	if !f.configured {
		return "区域未设置转发"
	}
	return classifyForwarderAddresses(groups, f.addresses)
}

func (f forwardingSummary) appendAddresses(report *strings.Builder) {
	if len(f.addresses) == 0 {
		return
	}
	values := make([]string, 0, len(f.addresses))
	for _, addr := range f.addresses {
		values = append(values, addr.String())
	}
	fmt.Fprintf(report, "  转发服务器  %s\n", strings.Join(values, "、"))
}

func domainKind(forwarding forwardingSummary, groups map[string][]netip.Addr, hasRecords bool, err error) string {
	switch {
	case err != nil && hasRecords:
		return "本地记录，转发配置未查全"
	case err != nil:
		return "转发配置未查全"
	case forwarding.configured && hasRecords:
		return forwarding.label(groups) + "，另有本地记录"
	case forwarding.configured:
		return forwarding.label(groups)
	case hasRecords:
		return "本地记录"
	default:
		return "未找到该域名的直接记录或转发配置"
	}
}

func summarizeForwarding(roles []dns.Role, read func(int64, string) ([]netip.Addr, error)) (forwardingSummary, error) {
	var addresses []netip.Addr
	implicit := false
	for _, role := range roles {
		if role.RoleType != dns.RoleForwarding {
			continue
		}
		explicit, err := read(role.ID, "TARGET")
		if err != nil {
			return forwardingSummary{configured: true}, err
		}
		implicit = implicit || len(explicit) == 0
		addresses = append(addresses, explicit...)
	}
	if implicit {
		for _, role := range roles {
			if !isAuthoritative(role.RoleType) {
				continue
			}
			upstream, err := read(role.ID, "SERVICE")
			if err != nil {
				return forwardingSummary{configured: true}, err
			}
			addresses = append(addresses, upstream...)
		}
	}
	slices.SortFunc(addresses, netip.Addr.Compare)
	return forwardingSummary{
		configured: implicit || len(addresses) > 0,
		addresses:  slices.Compact(addresses),
	}, nil
}

func isAuthoritative(role dns.RoleType) bool {
	return role == dns.RolePrimary || role == dns.RoleSecondary ||
		role == dns.RoleHiddenPrimary || role == dns.RoleStealthSecondary
}

func roleAddresses(ctx context.Context, client *bam.Client, roleID int64, purpose string) ([]netip.Addr, error) {
	interfaces, err := collect(bam.ChildCollection[roleEndpoint](client, "deploymentRoles", roleID, "interfaces").All(ctx, bam.ListOptions{}))
	if err != nil {
		return nil, err
	}
	return endpointsForPurpose(interfaces, purpose), nil
}

func endpointsForPurpose(interfaces []roleEndpoint, purpose string) []netip.Addr {
	var addresses []netip.Addr
	for _, item := range interfaces {
		if item.Role == purpose || item.Role == "" && purpose == "SERVICE" {
			addresses = append(addresses, item.addresses()...)
		}
	}
	return addresses
}

func (r roleEndpoint) addresses() []netip.Addr {
	var result []netip.Addr
	for _, address := range []netip.Addr{r.ServiceIPv4, r.ServiceIPv6, r.Primary, r.Secondary} {
		if address.IsValid() && !address.IsUnspecified() {
			result = append(result, address.Unmap())
		}
	}
	if len(result) == 0 && r.Management.IsValid() && !r.Management.IsUnspecified() {
		return []netip.Addr{r.Management.Unmap()}
	}
	return result
}

func classifyForwarderAddresses(groups map[string][]netip.Addr, addresses []netip.Addr) string {
	if len(addresses) == 0 {
		return "已配置转发，BAM 未返回转发服务器地址"
	}
	local, global := false, false
	for _, address := range addresses {
		switch {
		case groupContains(groups["local"], address):
			local = true
		case groupContains(groups["global"], address):
			global = true
		default:
			return "自定义转发"
		}
	}
	switch {
	case local && global:
		return "混合转发"
	case local:
		return "国内转发"
	default:
		return "国际转发"
	}
}

func groupContains(group []netip.Addr, address netip.Addr) bool {
	return slices.ContainsFunc(group, func(candidate netip.Addr) bool { return candidate.Unmap() == address.Unmap() })
}
