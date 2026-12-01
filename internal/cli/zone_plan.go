package cli

import (
	"context"
	"errors"
	"slices"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

func inspectZone(ctx context.Context, client *bam.Client, zone dns.Zone) (zoneInspection, error) {
	return inspectChildren(ctx, client, zone, map[int64]bool{})
}

func inspectChildren(ctx context.Context, client *bam.Client, zone dns.Zone, seen map[int64]bool) (zoneInspection, error) {
	data := zoneInspection{Zone: zone}
	if zone.ID <= 0 || seen[zone.ID] {
		return data, errors.New("DNS 区域层级包含无效或重复的 ID")
	}
	seen[zone.ID] = true
	dnsClient := dns.New(client)
	var err error
	data.Records, err = collect(dnsClient.Records(zone.ID).All(ctx, bam.ListOptions{}))
	if err != nil {
		return data, err
	}
	data.Roles, err = zoneRoles(ctx, client, zone.ID)
	if err != nil {
		return data, err
	}
	data.Options, err = collect(dnsClient.ZoneOptions(zone.ID).All(ctx, bam.ListOptions{}))
	if err != nil {
		return data, err
	}
	for child, err := range bam.ChildCollection[dns.Zone](client, "zones", zone.ID, "zones").All(ctx, bam.ListOptions{}) {
		if err != nil {
			return data, err
		}
		if child.View.ID != zone.View.ID {
			return data, errors.New("子区域属于其他 DNS 视图")
		}
		nested, err := inspectChildren(ctx, client, child, seen)
		if err != nil {
			return data, err
		}
		data.Children = append(data.Children, nested)
	}
	return data, nil
}

func planRoles(o *options, client *dns.Client, zone *dns.Zone, existing []zoneRole, desired []dns.RoleSpec, forward bool) ([]step, error) {
	if err := checkRoleShape(existing, forward); err != nil {
		return nil, err
	}
	// Keep exact matches first so inserting a new role does not move a retained one.
	remaining := slices.Clone(existing)
	var additions []dns.RoleSpec
	for _, spec := range desired {
		pos := slices.IndexFunc(remaining, func(role zoneRole) bool {
			return role.Type == spec.RoleType && role.Interfaces[0].ID == spec.Interfaces[0].ID
		})
		if pos >= 0 {
			remaining = slices.Delete(remaining, pos, pos+1)
		} else {
			additions = append(additions, spec)
		}
	}
	var steps []step
	for _, role := range remaining {
		if role.Type == dns.RolePrimary && hasRoleAtOtherInterface(additions, role) {
			continue
		}
		steps = append(steps, deleteStep("delete_zone_role", role.ID, func(ctx context.Context) error {
			return client.ZoneRoles(zone.ID).Delete(ctx, role.ID, o.writeOptions()...)
		}))
	}
	for _, spec := range additions {
		if index := slices.IndexFunc(remaining, func(role zoneRole) bool { return role.Type == dns.RolePrimary && spec.RoleType == dns.RolePrimary }); index >= 0 {
			id := remaining[index].ID
			steps = append(steps, step{Action: "update_zone_primary", ObjectID: id, Detail: spec, Apply: func(ctx context.Context) (any, error) {
				return client.ZoneRoles(zone.ID).Update(ctx, id, dns.RoleChanges{Interfaces: bam.Set(spec.Interfaces)}, o.writeOptions()...)
			}})
		} else {
			steps = append(steps, step{Action: "create_zone_role", Detail: spec, Apply: func(ctx context.Context) (any, error) {
				return client.ZoneRoles(zone.ID).Create(ctx, spec, o.writeOptions()...)
			}})
		}
	}
	return steps, nil
}

func hasRoleAtOtherInterface(specs []dns.RoleSpec, role zoneRole) bool {
	return slices.ContainsFunc(specs, func(spec dns.RoleSpec) bool { return spec.RoleType == role.Type })
}

func checkRoleShape(roles []zoneRole, forward bool) error {
	seen := make(map[int64]bool)
	primary, forwarding := 0, 0
	for _, role := range roles {
		if len(role.Interfaces) != 1 || role.Interfaces[0].ID <= 0 || seen[role.Interfaces[0].ID] ||
			role.Interfaces[0].Role != "" && role.Interfaces[0].Role != "SERVICE" {
			return errors.New("当前区域包含自定义角色关联，如需重建，请先用 --force --dry-run 查看影响范围")
		}
		seen[role.Interfaces[0].ID] = true
		switch role.Type { //nolint:exhaustive // Other role types belong to custom zones.
		case dns.RolePrimary:
			primary++
		case dns.RoleForwarding:
			forwarding++
		case dns.RoleSecondary:
		default:
			return errors.New("当前区域包含自定义角色，如需重建，请先用 --force --dry-run 查看影响范围")
		}
	}
	if primary > 1 || !forward && forwarding > 0 {
		return errors.New("当前区域角色与目标配置冲突，如需重建，请先用 --force --dry-run 查看影响范围")
	}
	return nil
}
