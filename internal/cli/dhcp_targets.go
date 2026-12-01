package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gatework/bam"
	"github.com/gatework/bam/deployment"
	"github.com/gatework/bam/dhcp"
	"github.com/gatework/bam/ipam"
)

// A new network inherits from the block selected by its creation plan.
type dhcpScope struct {
	cidr       string
	collection string
	id         int64
}

func networkScope(network ipam.Network) dhcpScope {
	return dhcpScope{cidr: network.Range, collection: "networks", id: network.ID}
}

type dhcpTargetError struct {
	cidr string
	err  error
}

func (e dhcpTargetError) Error() string {
	return fmt.Sprintf("无法确定网段 %s 的 DHCP 部署节点：%s", e.cidr, displayError(e.err))
}

func (e dhcpTargetError) Unwrap() error { return e.err }

var errNoDHCPRole = errors.New("网段及其上级地址块均未配置 DHCP 部署角色")

type dhcpRoleMembers struct {
	interfaces []deployment.Interface
	primary    int64
}

func (api *session) dhcpDeploymentTargets(ctx context.Context, scope dhcpScope) ([]deploymentTarget, error) {
	_, targets, err := api.effectiveDHCPRole(ctx, scope)
	return targets, err
}

func (api *session) effectiveDHCPRole(ctx context.Context, scope dhcpScope) (dhcpRoleMembers, []deploymentTarget, error) {
	members, err := api.dhcpInterfaces(ctx, scope)
	var targets []deploymentTarget
	if err == nil {
		targets, err = api.interfaceDeploymentTargets(ctx, members.interfaces)
	}
	if err != nil {
		return dhcpRoleMembers{}, nil, dhcpTargetError{cidr: scope.cidr, err: err}
	}
	return members, targets, nil
}

// The starting resource has already been verified by the network or block lookup.
// Read its HAL parent only when the local collection has no DHCP role.
func (api *session) dhcpInterfaces(ctx context.Context, scope dhcpScope) (dhcpRoleMembers, error) {
	if scope.collection == "blocks" && scope.id == 0 {
		// planBlock will create the block directly under the selected configuration.
		return dhcpRoleMembers{}, errNoDHCPRole
	}
	members, err := api.localDHCPInterfaces(ctx, scope.collection, scope.id)
	if err != nil || len(members.interfaces) != 0 {
		return members, err
	}
	owner, err := bam.NewCollection[dhcpRoleOwner](api.client, scope.collection).Get(ctx, scope.id)
	if err != nil {
		return dhcpRoleMembers{}, err
	}
	kind := "IPv4Network"
	if scope.collection == "blocks" {
		kind = "IPv4Block"
	}
	if !owner.matches(scope.id, kind, api.settings.BAM.ConfigurationID, scope.cidr) {
		return dhcpRoleMembers{}, errors.New("BAM 角色所属资源与选定网段不符")
	}
	seen := map[int64]bool{scope.id: true}
	for {
		owner, err = api.parentDHCPBlock(ctx, owner)
		if err != nil {
			return dhcpRoleMembers{}, err
		}
		if seen[owner.ID] {
			return dhcpRoleMembers{}, errors.New("BAM 返回的地址块父级关系存在循环")
		}
		seen[owner.ID] = true
		members, err = api.localDHCPInterfaces(ctx, "blocks", owner.ID)
		if err != nil || len(members.interfaces) != 0 {
			return members, err
		}
	}
}

type dhcpRoleOwner struct {
	bam.Resource
	Range         string        `json:"range"`
	Configuration bam.Reference `json:"configuration"`
	Links         parentLinks   `json:"_links"`
}

type dhcpRoleDocument struct {
	dhcp.Role
	Links parentLinks `json:"_links"`
}

func (r dhcpRoleOwner) matches(id int64, kind string, configuration int64, childRange string) bool {
	if r.ID != id || r.Type != kind || r.Configuration.ID != configuration {
		return false
	}
	if kind == "IPv4Network" {
		return r.Range == childRange
	}
	return containsIPv4Range(r.Range, childRange)
}

func (api *session) parentDHCPBlock(ctx context.Context, child dhcpRoleOwner) (dhcpRoleOwner, error) {
	kind, id, err := api.parentResource(child.Links.Up)
	if err != nil {
		return dhcpRoleOwner{}, err
	}
	if kind == "configurations" && id == api.settings.BAM.ConfigurationID {
		return dhcpRoleOwner{}, errNoDHCPRole
	}
	if kind != "blocks" {
		return dhcpRoleOwner{}, errors.New("父资源不属于当前 BAM 配置的地址块层级")
	}
	block, err := bam.NewCollection[dhcpRoleOwner](api.client, "blocks").Get(ctx, id)
	if err != nil {
		return block, err
	}
	if !block.matches(id, "IPv4Block", api.settings.BAM.ConfigurationID, child.Range) {
		return block, fmt.Errorf("上级地址块 %d 与当前配置不符或未覆盖下级范围 %s", id, child.Range)
	}
	return block, nil
}

func (api *session) localDHCPInterfaces(ctx context.Context, collection string, id int64) (dhcpRoleMembers, error) {
	// BAM 9.6 child collections can contain several role types. Read all pages.
	roles := bam.ChildCollection[dhcpRoleDocument](api.client, collection, id, "deploymentRoles")
	var members dhcpRoleMembers
	for role, err := range roles.All(ctx, bam.ListOptions{}) {
		if err != nil {
			return dhcpRoleMembers{}, err
		}
		switch role.Type {
		case "DNSDeploymentRole", "TFTPDeploymentRole":
			continue
		case "DHCPDeploymentRole":
		default:
			return dhcpRoleMembers{}, errors.New("BAM 返回了无法识别的部署角色")
		}
		if role.ID <= 0 {
			return dhcpRoleMembers{}, errors.New("BAM 返回的 DHCP 角色 ID 无效")
		}
		if !api.belongsToParent(role.Configuration.ID, role.Links, collection, id) {
			return dhcpRoleMembers{}, fmt.Errorf("DHCP 角色 %d 的归属与所查配置、网段或地址块不符", role.ID)
		}
		switch role.RoleType {
		case dhcp.RoleNone:
			return dhcpRoleMembers{}, fmt.Errorf("DHCP 角色 %d 显式设为 NONE", role.ID)
		case dhcp.RolePrimary:
			nodes, err := api.dhcpRoleInterfaces(ctx, role.ID)
			if err != nil {
				return dhcpRoleMembers{}, err
			}
			if len(members.interfaces) == 0 {
				members.primary = nodes.primary
			} else {
				// More than one local role does not identify a unique assignment.
				members.primary = 0
			}
			members.interfaces = append(members.interfaces, nodes.interfaces...)
		default:
			return dhcpRoleMembers{}, fmt.Errorf("DHCP 角色 %d 的类型无法确认", role.ID)
		}
	}
	return members, nil
}

func (api *session) dhcpRoleInterfaces(ctx context.Context, id int64) (dhcpRoleMembers, error) {
	var members dhcpRoleMembers
	primary := map[int64]bool{}
	var secondary []int64
	var unmarked bool
	refs := bam.ChildCollection[dhcpInterfaceRef](api.client, "deploymentRoles", id, "interfaces")
	for ref, err := range refs.All(ctx, bam.ListOptions{}) {
		if err != nil {
			return dhcpRoleMembers{}, err
		}
		entry, err := api.interfaceByID(ctx, ref.ID)
		if err != nil {
			return dhcpRoleMembers{}, err
		}
		if ref.Type != "" && ref.Type != entry.Type {
			return dhcpRoleMembers{}, fmt.Errorf("DHCP 角色 %d 引用的接口 %d 类型不符", id, ref.ID)
		}
		if ref.Server.ID != 0 && ref.Server.ID != entry.Server.ID ||
			ref.Configuration.ID != 0 && ref.Configuration.ID != api.settings.BAM.ConfigurationID {
			return dhcpRoleMembers{}, fmt.Errorf("DHCP 角色 %d 引用的接口 %d 归属与服务器或当前配置不符", id, ref.ID)
		}
		switch ref.DeploymentRoleInterfaceType {
		case "":
			unmarked = true
		case "PRIMARY":
			primary[entry.Server.ID] = true
		case "SECONDARY":
			secondary = append(secondary, entry.Server.ID)
		default:
			return dhcpRoleMembers{}, fmt.Errorf("DHCP 角色 %d 的接口职责无法确认", id)
		}
		members.interfaces = append(members.interfaces, entry)
	}
	if len(members.interfaces) == 0 || len(secondary) > 0 && (len(primary) == 0 || unmarked) {
		return dhcpRoleMembers{}, fmt.Errorf("DHCP 角色 %d 未明确给出主节点接口", id)
	}
	for _, server := range secondary {
		if primary[server] {
			return dhcpRoleMembers{}, fmt.Errorf("DHCP 角色 %d 的主备接口属于同一台服务器 %d", id, server)
		}
	}
	// A standalone PRIMARY role can have an unmarked interface. A role
	// spanning servers needs an explicit primary to match a selected BDDS.
	first := members.interfaces[0].Server.ID
	if !slices.ContainsFunc(members.interfaces, func(iface deployment.Interface) bool { return iface.Server.ID != first }) {
		members.primary = first
	} else if len(primary) == 1 && !unmarked {
		for server := range primary {
			members.primary = server
		}
	}
	return members, nil
}
