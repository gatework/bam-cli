package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam/deployment"
	"github.com/gatework/bam/dns"
)

type hostScope struct {
	kind string
	id   int64
}

type hostRole struct {
	kind  dns.RoleType
	iface deployment.Interface
}

// Targets combines independently resolved forward and reverse responsibilities.
func (s *hostService) Targets(ctx context.Context, r workflow.HostRun) ([]int64, error) {
	var entries []deployment.Interface
	for _, v := range r.Records {
		scopes, err := s.forwardScopes(ctx, v, r.Request.Name)
		if err != nil {
			return nil, err
		}
		forward, err := s.authorities(ctx, v.ViewID, scopes)
		if err != nil {
			return nil, fmt.Errorf("视图 %d 的区域 %d：%w", v.ViewID, v.ZoneID, err)
		}
		entries = append(entries, forward...)
		if v.PTR {
			rev, err := s.reverseScopes(ctx)
			if err != nil {
				return nil, err
			}
			reverse, err := s.authorities(ctx, v.ViewID, rev)
			if err != nil {
				return nil, fmt.Errorf("视图 %d 的反向区域：%w", v.ViewID, err)
			}
			entries = append(entries, reverse...)
		}
	}
	targets, err := s.api.interfaceDeploymentTargets(ctx, entries)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(targets))
	for i, t := range targets {
		ids[i] = t.ServerID
	}
	return ids, nil
}

func (s *hostService) forwardScopes(ctx context.Context, v workflow.HostView, name string) ([]hostScope, error) {
	type zoneOwner struct {
		dns.Zone
		Links parentLinks `json:"_links"`
	}
	var scopes []hostScope
	id := v.ZoneID
	seen := map[int64]bool{}
	for !seen[id] && len(scopes) < 128 {
		seen[id] = true
		z, err := bam.NewCollection[zoneOwner](s.api.client, "zones").Get(ctx, id)
		if err != nil {
			return nil, err
		}
		suffix := strings.ToLower(strings.TrimSuffix(z.AbsoluteName, "."))
		if z.Type != "Zone" || !z.DeploymentEnabled || z.View.ID != v.ViewID || suffix == "" ||
			z.Configuration.ID != 0 && z.Configuration.ID != s.api.settings.BAM.ConfigurationID ||
			!(len(scopes) == 0 && name == suffix || strings.HasSuffix(name, "."+suffix)) {
			return nil, errors.New("DNS 区域未启用部署或父区域归属不符")
		}
		scopes = append(scopes, hostScope{"zones", id})
		kind, parent, err := s.api.parentResource(z.Links.Up)
		if err != nil {
			return nil, err
		}
		if kind == "views" && parent == v.ViewID {
			return append(scopes, hostScope{"views", parent}), nil
		}
		if kind != "zones" {
			return nil, errors.New("无法确认 DNS 区域的上级归属")
		}
		id, name = parent, suffix
	}
	return nil, errors.New("区域层级循环或超过上限")
}

func (s *hostService) reverseScopes(ctx context.Context) ([]hostScope, error) {
	owner, err := bam.NewCollection[dhcpRoleOwner](s.api.client, "networks").Get(ctx, s.network.ID)
	if err != nil {
		return nil, err
	}
	if !owner.matches(s.network.ID, "IPv4Network", s.api.settings.BAM.ConfigurationID, s.network.Range) {
		return nil, errors.New("反向区域网段归属不符")
	}
	scopes := []hostScope{{"networks", owner.ID}}
	seen := map[int64]bool{owner.ID: true}
	for len(scopes) < 128 {
		owner, err = s.api.parentDHCPBlock(ctx, owner)
		if errors.Is(err, errNoDHCPRole) {
			return scopes, nil
		}
		if err != nil {
			return nil, err
		}
		if seen[owner.ID] {
			break
		}
		seen[owner.ID] = true
		scopes = append(scopes, hostScope{"blocks", owner.ID})
	}
	return nil, errors.New("反向区域层级循环或超过上限")
}

// A nearer role masks the same server's inherited role, including NONE.
func (s *hostService) authorities(ctx context.Context, view int64, scopes []hostScope) ([]deployment.Interface, error) {
	seen := map[int64]bool{}
	var result []deployment.Interface
	for _, scope := range scopes {
		roles, err := s.localRoles(ctx, view, scope)
		if err != nil {
			return nil, err
		}
		for id, role := range roles {
			if seen[id] {
				continue
			}
			seen[id] = true
			switch role.kind {
			case dns.RolePrimary, dns.RoleHiddenPrimary, dns.RoleSecondary, dns.RoleStealthSecondary:
				result = append(result, role.iface)
			case dns.RoleNone, dns.RoleForwarding, dns.RoleRecursive, dns.RoleStub:
			default:
				return nil, errors.New("无法确认 DNS 角色类型")
			}
		}
	}
	if len(result) == 0 {
		return nil, errors.New("没有可确认的权威 DNS 部署目标")
	}
	return result, nil
}

func (s *hostService) localRoles(ctx context.Context, view int64, scope hostScope) (map[int64]hostRole, error) {
	roles := bam.ChildCollection[zoneRoleDocument](s.api.client, scope.kind, scope.id, "deploymentRoles")
	result := make(map[int64]hostRole)
	for role, err := range roles.All(ctx, bam.ListOptions{}) {
		if err != nil {
			return nil, err
		}
		if role.Type == "DHCPDeploymentRole" || role.Type == "TFTPDeploymentRole" {
			continue
		}
		if role.Type != "DNSDeploymentRole" || role.ID <= 0 || !s.api.belongsToParent(role.Configuration.ID, role.Links, scope.kind, scope.id) {
			return nil, errors.New("DNS 部署角色归属不符")
		}
		if scope.kind == "networks" || scope.kind == "blocks" {
			if role.View.ID <= 0 {
				return nil, errors.New("反向角色缺少视图")
			}
			if role.View.ID != view {
				continue
			}
		} else if role.View.ID != 0 && role.View.ID != view {
			return nil, errors.New("DNS 角色不属于当前视图")
		}
		if err = s.roleServers(ctx, result, role.Role); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (s *hostService) roleServers(ctx context.Context, roles map[int64]hostRole, role dns.Role) error {
	found := false
	for ref, err := range dns.New(s.api.client).RoleInterfaces(role.ID).All(ctx, bam.ListOptions{}) {
		if err != nil {
			return err
		}
		if ref.Role == "ZONE_TRANSFER" || ref.Role == "TARGET" {
			continue
		}
		if ref.ID <= 0 || ref.Role != "" && ref.Role != "SERVICE" {
			return errors.New("未知 DNS 接口角色")
		}
		entry, err := s.api.interfaceByID(ctx, ref.ID)
		if err != nil {
			return err
		}
		if ref.Type != "" && ref.Type != entry.Type {
			return errors.New("DNS 接口类型不符")
		}
		if prev, ok := roles[entry.Server.ID]; ok && prev.kind != role.RoleType {
			return errors.New("同级 DNS 角色冲突")
		}
		roles[entry.Server.ID] = hostRole{role.RoleType, entry}
		found = true
	}
	if !found {
		return errors.New("DNS 角色缺少可验证的服务接口")
	}
	return nil
}
