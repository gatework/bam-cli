package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/gatework/bam-cli/internal/workflow"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam/deployment"
	"github.com/gatework/bam/dhcp"
)

type poolPlan struct {
	networkPlan
	before  poolStatus
	targets []deploymentTarget
}

func (p *poolPlan) apply(cmd *cobra.Command, o *options, api *session) error {
	return o.applyChange(cmd, api, deployment.DHCPv4, func(ctx context.Context) ([]deploymentTarget, error) {
		if p.targets != nil {
			return p.targets, nil
		}
		targets, err := api.dhcpDeploymentTargets(ctx, p.scope)
		if errors.Is(err, errNoDHCPRole) {
			return nil, fmt.Errorf("%w。未写入 BAM。请用 bam bdds 查看设备，再用 --server 指定 DHCP 主服务器，或用 --no-deploy 仅写入 BAM", err)
		}
		return targets, err
	}, p.steps)
}

func (p *poolPlan) bindServer(ctx context.Context, api *session, o *options, selector string) error {
	server, err := api.selectPoolServer(ctx, selector)
	if err != nil {
		return err
	}
	members, targets, err := api.effectiveDHCPRole(ctx, p.scope)
	switch {
	case err == nil:
		if members.primary == 0 {
			return fmt.Errorf("网段 %s 的 DHCP 角色未明确唯一的主服务器，无法确认所选 BDDS %s。未写入 BAM", p.scope.cidr, consoleText(selector))
		}
		if members.primary != server.ID {
			var nodes []string
			for _, target := range targets {
				nodes = append(nodes, targetLabel(target))
			}
			return fmt.Errorf("网段 %s 的现有 DHCP 角色由 %s 负责，所选 BDDS %s 与当前主节点不符。未写入 BAM",
				p.scope.cidr, strings.Join(nodes, "、"), consoleText(selector))
		}
		if !server.matchesAssignedInterface(members.interfaces) {
			return fmt.Errorf("网段 %s 的 DHCP 主服务器 %s 使用其他接口，请用 bam bdds --detail 核对所选接口 %s",
				p.scope.cidr, consoleText(server.Name), consoleText(selector))
		}
		p.targets = targets
		return nil
	case !errors.Is(err, errNoDHCPRole):
		return err
	}
	listed, err := server.roleInterface()
	if err != nil {
		return err
	}
	iface, err := server.currentInterface(ctx, api, listed.ID)
	if err != nil {
		return err
	}
	selected := targetForServer(server.Server, iface.ManagementAddress)
	binding := poolRoleBinding{
		deploymentTarget: selected, NetworkCIDR: p.scope.cidr, NetworkID: p.network.ID,
		RoleType: dhcp.RolePrimary, InterfaceName: iface.Name,
		Interfaces: [1]dhcp.RoleInterface{{ID: iface.ID, Type: iface.Type, DeploymentRoleInterfaceType: "PRIMARY"}},
	}
	network := p.network
	p.steps = append(p.steps, step{Action: "create_dhcp_role", Detail: binding, Apply: func(ctx context.Context) (any, error) {
		return binding.create(ctx, api, network.ID, server, o.writeOptions()...)
	}})
	p.targets = []deploymentTarget{selected}
	return nil
}

// A pool command selects one BDDS. Show its identity alongside the role
// specification, including in previews that explicitly skip deployment.
type poolRoleBinding struct {
	deploymentTarget
	NetworkCIDR   string                `json:"network_cidr"`
	NetworkID     int64                 `json:"network_id,omitempty"`
	RoleType      dhcp.RoleType         `json:"roleType"`
	Interfaces    [1]dhcp.RoleInterface `json:"interfaces"`
	InterfaceName string                `json:"interface_name,omitempty"`
}

func (b poolRoleBinding) describe() string {
	name := consoleText(b.InterfaceName)
	if name != "" {
		name += " "
	}
	return fmt.Sprintf("%s · BDDS %s · 接口 %sID %d", b.RoleType, targetLabel(b.deploymentTarget), name, b.Interfaces[0].ID)
}

type createdPoolRole struct {
	dhcpRoleDocument
	Interfaces []dhcpInterfaceRef `json:"interfaces"`
	Embedded   struct {
		Interfaces []dhcpInterfaceRef `json:"interfaces"`
	} `json:"_embedded"`
}

type dhcpInterfaceRef struct {
	dhcp.RoleInterface
	Server        bam.Reference `json:"server"`
	Configuration bam.Reference `json:"configuration"`
}

func (b poolRoleBinding) create(ctx context.Context, api *session, networkID int64, server poolServerChoice, options ...bam.WriteOption) (any, error) {
	scope := dhcpScope{cidr: b.NetworkCIDR, collection: "networks", id: networkID}
	_, err := api.dhcpInterfaces(ctx, scope)
	switch {
	case err == nil:
		err = errors.New("已有生效的 DHCP 角色")
	case errors.Is(err, errNoDHCPRole):
		_, err = server.currentInterface(ctx, api, b.Interfaces[0].ID)
	}
	if err != nil {
		return nil, workflow.VerificationError{
			BeforeWrite: true,
			Err:         fmt.Errorf("网段 %s 的 DHCP 角色未提交，请重新预览（--dry-run）：%w", b.NetworkCIDR, err),
		}
	}
	// Keep the HAL owner and interface fields that the typed Role projection omits.
	roles := bam.ChildCollection[createdPoolRole](api.client, "networks", networkID, "deploymentRoles")
	role, err := roles.Create(ctx, dhcp.RoleSpec{RoleType: b.RoleType, Interfaces: b.Interfaces[:]}, options...)
	if err != nil {
		return nil, err
	}
	if role.Type != "DHCPDeploymentRole" || role.RoleType != b.RoleType ||
		!api.belongsToParent(role.Configuration.ID, role.Links, "networks", networkID) {
		return role.Role, fmt.Errorf("BAM 返回的角色 ID %d 与网段 ID %d 或 DHCP 主角色不符，请核对该角色", role.ID, networkID)
	}
	if err := b.checkInterfaces(ctx, api, role); err != nil {
		return role.Role, workflow.VerificationError{Err: fmt.Errorf("BAM 已返回 DHCP 角色 ID %d，核对接口 ID %d 失败：%w", role.ID, b.Interfaces[0].ID, err)}
	}
	return role.Role, nil
}

func (b poolRoleBinding) checkInterfaces(ctx context.Context, api *session, role createdPoolRole) error {
	configurationID := api.settings.BAM.ConfigurationID
	for _, refs := range [][]dhcpInterfaceRef{role.Interfaces, role.Embedded.Interfaces} {
		if refs == nil {
			continue
		}
		if err := b.checkBoundInterface(refs, configurationID); err != nil {
			return err
		}
	}
	// BAM can echo the creation payload. Read the interface assignment saved on the role.
	interfaces := bam.ChildCollection[dhcpInterfaceRef](api.client, "deploymentRoles", role.ID, "interfaces")
	stored, err := collect(interfaces.All(ctx, bam.ListOptions{}))
	if err != nil {
		return err
	}
	return b.checkBoundInterface(stored, configurationID)
}

func (b poolRoleBinding) checkBoundInterface(refs []dhcpInterfaceRef, configurationID int64) error {
	if len(refs) != 1 {
		return errors.New("BAM 返回的接口数量与计划不符")
	}
	ref, expected := refs[0], b.Interfaces[0]
	if ref.ID != expected.ID || ref.Type != expected.Type ||
		ref.DeploymentRoleInterfaceType != "" && ref.DeploymentRoleInterfaceType != "PRIMARY" ||
		ref.Server.ID != 0 && ref.Server.ID != b.ServerID ||
		ref.Configuration.ID != 0 && ref.Configuration.ID != configurationID {
		return fmt.Errorf("BAM 返回的接口与所选 BDDS %s 的主接口不符", targetLabel(b.deploymentTarget))
	}
	return nil
}
