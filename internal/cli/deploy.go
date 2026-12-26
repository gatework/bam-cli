package cli

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/gatework/bam-cli/internal/workflow"

	"github.com/gatework/bam"
	"github.com/gatework/bam/deployment"
	"github.com/gatework/bam/dns"
	"github.com/gatework/bam/dns/responsepolicy"
	"github.com/gatework/bam/ipam"
)

type deploymentTarget = workflow.Target
type deploymentResult = workflow.Deployment

func targetLabel(target deploymentTarget) string {
	if target.ServerName != "" {
		return consoleText(target.ServerName)
	}
	if target.ServerIP != "" {
		return target.ServerIP
	}
	return fmt.Sprintf("BAM 目标 ID %d", target.ServerID)
}

func (api *session) interfaceByID(ctx context.Context, id int64) (deployment.Interface, error) {
	if api.forward != nil {
		if v, ok := api.forward.interfaces[id]; ok {
			return v, nil
		}
	}
	v, err := api.readInterfaceByID(ctx, id)
	if api.forward != nil && err == nil {
		api.forward.interfaces[id] = v
	}
	return v, err
}

func (api *session) readInterfaceByID(ctx context.Context, id int64) (deployment.Interface, error) {
	entry, err := deployment.New(api.client).GlobalInterfaces().Get(ctx, id)
	if err != nil {
		return entry, err
	}
	if entry.ID != id || entry.Server.ID <= 0 || entry.Configuration.ID != 0 && entry.Configuration.ID != api.settings.BAM.ConfigurationID {
		return entry, errors.New("接口不属于配置指定的 BAM Configuration")
	}
	if entry.Configuration.ID == 0 {
		// Some interface payloads identify scope only through the owning server.
		owner, err := bam.NewCollection[deployment.Server](api.client, "servers").Get(ctx, entry.Server.ID)
		if err != nil {
			return entry, err
		}
		if owner.ID != entry.Server.ID || owner.Configuration.ID != api.settings.BAM.ConfigurationID {
			return entry, errors.New("接口所属服务器不在配置指定的 BAM Configuration 中")
		}
	}
	return entry, nil
}

func (api *session) resolverInterfaces(ctx context.Context) ([]deployment.Interface, error) {
	if api.forward != nil {
		if v := api.forward.resolvers; v != nil {
			return v, nil
		}
	}
	v, err := api.readResolverInterfaces(ctx)
	if api.forward != nil && err == nil {
		api.forward.resolvers = v
	}
	return v, err
}

func (api *session) readResolverInterfaces(ctx context.Context) ([]deployment.Interface, error) {
	view := api.settings.DNS.DefaultView
	if view <= 0 {
		return nil, invalid("请设置 dns.default_view 以发现部署服务器")
	}
	if err := api.verifyView(ctx, view); err != nil {
		return nil, err
	}
	client := dns.New(api.client)
	seen := map[int64]bool{}
	var result []deployment.Interface
	roles, err := dnsRoles(ctx, api.client, "views", view)
	if err != nil {
		return nil, err
	}
	for _, role := range roles {
		if role.RoleType != dns.RoleForwarding {
			continue
		}
		for entry, err := range client.RoleInterfaces(role.ID).All(ctx, bam.ListOptions{}) {
			if err != nil {
				return nil, err
			}
			if entry.Role != "" && entry.Role != "SERVICE" {
				continue
			}
			if seen[entry.ID] {
				continue
			}
			item, err := api.interfaceByID(ctx, entry.ID)
			if err != nil {
				return nil, err
			}
			seen[entry.ID] = true
			result = append(result, item)
		}
	}
	if len(result) == 0 {
		return nil, errors.New("默认视图中没有托管的 DNS 解析接口")
	}
	return result, nil
}

func (api *session) deploymentTargets(ctx context.Context, selected []int64, interfaces []deployment.Interface) ([]deploymentTarget, error) {
	client := deployment.New(api.client)
	if len(selected) == 0 {
		return nil, errors.New("没有选定部署服务器")
	}
	ids := slices.Clone(selected)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	addresses := managementAddresses(interfaces, len(ids))
	targets := make([]deploymentTarget, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return nil, invalid("部署服务器 ID 必须是正整数")
		}
		server, err := client.GlobalServers().Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if server.ID != id || server.Configuration.ID != api.settings.BAM.ConfigurationID {
			return nil, errors.New("部署服务器不属于配置指定的 BAM Configuration")
		}
		targets = append(targets, targetForServer(server, addresses[id]))
	}
	return targets, nil
}

// A server can expose the same management IP through several interfaces.
// A present but invalid value means the server supplied conflicting addresses.
func managementAddresses(interfaces []deployment.Interface, serverCount int) map[int64]netip.Addr {
	addresses := make(map[int64]netip.Addr, min(len(interfaces), serverCount))
	for _, entry := range interfaces {
		addr := entry.ManagementAddress.Unmap()
		if !addr.IsValid() || addr.IsUnspecified() {
			continue
		}
		id := entry.Server.ID
		if prev, ok := addresses[id]; ok && prev != addr {
			addr = netip.Addr{}
		}
		addresses[id] = addr
	}
	return addresses
}

func targetForServer(server deployment.Server, addr netip.Addr) deploymentTarget {
	target := deploymentTarget{ServerID: server.ID, ServerName: strings.TrimSpace(server.Name)}
	if addr = addr.Unmap(); addr.IsValid() && !addr.IsUnspecified() {
		target.ServerIP = addr.String()
	}
	return target
}

func (api *session) dnsDeploymentTargets(ctx context.Context) ([]deploymentTarget, error) {
	if api.forward != nil && api.forward.targets != nil {
		return api.forward.targets, nil
	}
	interfaces, err := api.resolverInterfaces(ctx)
	if err != nil {
		return nil, err
	}
	targets, err := api.interfaceDeploymentTargets(ctx, interfaces)
	if err == nil && api.forward != nil {
		api.forward.targets = targets
	}
	return targets, err
}

func (api *session) interfaceDeploymentTargets(ctx context.Context, interfaces []deployment.Interface) ([]deploymentTarget, error) {
	ids := make([]int64, 0, len(interfaces))
	for _, entry := range interfaces {
		ids = append(ids, entry.Server.ID)
	}
	return api.deploymentTargets(ctx, ids, interfaces)
}

func (api *session) deploy(ctx context.Context, service deployment.Service, servers []deploymentTarget, wait bool, options []bam.WriteOption) ([]deploymentResult, error) {
	return workflow.Deploy(ctx, deployment.New(api.client), service, servers, wait, options)
}

func (api *session) checkReferences(ctx context.Context) error {
	d := api.settings.DNS
	if len(d.PrimaryInterfaces) > 0 || len(d.ForwardProfiles) > 0 {
		resolvers, err := api.resolverRoleInterfaces(ctx)
		if err != nil {
			return err
		}
		for _, id := range d.PrimaryInterfaces {
			if !slices.ContainsFunc(resolvers, func(entry dns.RoleInterface) bool { return entry.ID == id }) {
				return errors.New("所配主接口不在托管的 DNS 解析接口列表中")
			}
		}
		for _, profile := range d.ForwardProfiles {
			if _, err := api.forwardInterfaces(ctx, profile, resolvers); err != nil {
				return err
			}
		}
	}
	if d.ResponsePolicyID > 0 {
		if _, err := api.policy(ctx, d.ResponsePolicyID); err != nil {
			return err
		}
	}
	for _, id := range api.settings.IPAM.ProtectedNetworkIDs {
		network, err := ipam.New(api.client).GlobalNetworks().Get(ctx, id)
		if err != nil {
			return err
		}
		if network.ID != id || network.Configuration.ID != api.settings.BAM.ConfigurationID {
			return errors.New("受保护网段不属于配置指定的 BAM Configuration")
		}
	}
	return nil
}

func (api *session) policy(ctx context.Context, id int64) (responsepolicy.Items, error) {
	client := responsepolicy.New(api.client)
	policy, err := client.GlobalPolicies().Get(ctx, id)
	if err != nil {
		return responsepolicy.Items{}, err
	}
	if policy.ID != id || policy.Configuration.ID != api.settings.BAM.ConfigurationID {
		return responsepolicy.Items{}, errors.New("响应策略不属于配置指定的 BAM Configuration")
	}
	if policy.Action != responsepolicy.Blocklist && policy.Action != responsepolicy.Blackhole {
		return responsepolicy.Items{}, errors.New("黑名单需要 BLOCKLIST 或 BLACKHOLE 响应策略")
	}
	return client.Items(id), nil
}
