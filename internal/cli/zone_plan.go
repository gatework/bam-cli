package cli

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam/dns"
)

func (api *session) inspectZone(ctx context.Context, zone dns.Zone) (zoneInspection, error) {
	return api.inspectChildren(ctx, zone, map[int64]bool{})
}

func (api *session) inspectChildren(ctx context.Context, zone dns.Zone, seen map[int64]bool) (zoneInspection, error) {
	data := zoneInspection{Zone: zone}
	if zone.ID <= 0 || seen[zone.ID] {
		return data, errors.New("DNS 区域层级包含无效或重复的 ID")
	}
	seen[zone.ID] = true
	var err error
	data.Records, err = api.zoneRecords(ctx, zone, bam.Filter{}, func(dns.Record) bool { return true })
	if err != nil {
		return data, err
	}
	for _, record := range data.Records {
		if err := api.removalLinks(ctx, record); err != nil {
			return data, err
		}
	}
	data.Roles, err = api.zoneRoles(ctx, zone)
	if err != nil {
		return data, err
	}
	scope := forwardingScope{Kind: "zones", ID: zone.ID}
	options := bam.ChildCollection[dnsOptionDocument](api.client, scope.Kind, scope.ID, "deploymentOptions")
	for option, err := range options.All(ctx, bam.ListOptions{Where: bam.Match("type", "DNSOption")}) {
		if err != nil {
			return data, err
		}
		if option.Type != "DNSOption" {
			continue
		}
		source, err := option.source(api, scope, zone.View.ID)
		if err != nil {
			return data, err
		}
		if source == scope {
			data.Options = append(data.Options, option.Option)
		}
	}
	for child, err := range bam.ChildCollection[dns.Zone](api.client, "zones", zone.ID, "zones").All(ctx, bam.ListOptions{}) {
		if err != nil {
			return data, err
		}
		if err := api.checkZoneScope(child, zone.View.ID); err != nil {
			return data, err
		}
		if child.View.ID != zone.View.ID {
			return data, errors.New("子区域属于其他 DNS 视图")
		}
		nested, err := api.inspectChildren(ctx, child, seen)
		if err != nil {
			return data, err
		}
		data.Children = append(data.Children, nested)
	}
	return data, nil
}

func (api *session) planRoles(o *options, zone *dns.Zone, existing []zoneRole, desired []dns.RoleSpec) []step {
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
		steps = append(steps, deleteStep("delete_zone_role", role.ID, role, func(ctx context.Context) error {
			return api.deleteZoneRole(ctx, *zone, role, o.writeOptions())
		}))
	}
	for _, spec := range additions {
		if index := slices.IndexFunc(remaining, func(role zoneRole) bool { return role.Type == dns.RolePrimary && spec.RoleType == dns.RolePrimary }); index >= 0 {
			role := remaining[index]
			steps = append(steps, step{Action: "update_zone_primary", ObjectID: role.ID, Detail: spec, Apply: func(ctx context.Context) (any, error) {
				return api.updateZoneRole(ctx, *zone, role, spec, o.writeOptions())
			}})
		} else {
			steps = append(steps, step{Action: "create_zone_role", Detail: spec, Apply: func(ctx context.Context) (any, error) {
				return api.createZoneRole(ctx, *zone, spec, o.writeOptions())
			}})
		}
	}
	return steps
}

func (api *session) checkZoneIdentity(current, selected dns.Zone) error {
	if current.Type != "Zone" || current.ID != selected.ID || current.View.ID != selected.View.ID ||
		current.Configuration.ID != 0 && current.Configuration.ID != api.settings.BAM.ConfigurationID ||
		selected.AbsoluteName != "" && !sameName(current.AbsoluteName, selected.AbsoluteName) {
		return fmt.Errorf("区域 ID %d 的当前归属或名称与视图 %d、域名 %q 不符", selected.ID, selected.View.ID, selected.AbsoluteName)
	}
	return nil
}

// BAM addresses existing zones globally, including during a forced rebuild.
func (api *session) deleteZone(ctx context.Context, expected zoneInspection, options []bam.WriteOption) error {
	zone := expected.Zone
	zones := bam.NewCollection[dns.Zone](api.client, "zones")
	current, err := zones.Get(ctx, zone.ID)
	if err == nil {
		err = api.checkZoneIdentity(current, zone)
	}
	if err == nil {
		var actual zoneInspection
		actual, err = api.inspectZone(ctx, zone)
		if err == nil && !reflect.DeepEqual(actual, expected) {
			err = errors.New("区域内的资源已变化，请重新预览删除范围")
		}
	}
	if err != nil {
		return workflow.VerificationError{BeforeWrite: true, Err: err}
	}
	return zones.Delete(ctx, zone.ID, options...)
}

func (api *session) updateZone(ctx context.Context, zone dns.Zone, changes dns.ZoneChanges, options []bam.WriteOption) (dns.Zone, error) {
	zones := bam.NewCollection[dns.Zone](api.client, "zones")
	expected := zone
	name, rename := changes.Name.Value()
	var ready bool
	updated, err := zones.Update(ctx, zone.ID, func(doc bam.Document) error {
		var current dns.Zone
		if err := doc.Decode(&current); err != nil {
			return err
		}
		if err := api.checkZoneIdentity(current, zone); err != nil {
			return err
		}
		if err := changes.Apply(doc); err != nil {
			return err
		}
		if rename {
			// A zone's relative name may span several labels.
			fqdn := strings.ToLower(strings.TrimSuffix(current.AbsoluteName, "."))
			relative := strings.ToLower(strings.TrimSuffix(current.Name, "."))
			expected.AbsoluteName = ""
			if relative == fqdn {
				expected.AbsoluteName = name
			} else if suffix, ok := strings.CutPrefix(fqdn, relative+"."); ok {
				expected.AbsoluteName = name + "." + suffix
			}
		}
		ready = true
		return nil
	}, options...)
	if err != nil && !ready {
		return updated, workflow.VerificationError{BeforeWrite: true, Err: err}
	}
	if err == nil {
		err = api.checkZoneIdentity(updated, expected)
		if err == nil && rename && !sameName(updated.Name, name) {
			err = fmt.Errorf("区域 ID %d 的名称与请求的 %q 不符", zone.ID, name)
		}
	}
	return updated, err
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
			return errors.New("当前区域包含自定义角色关联，如需重建，请先用 --force 查看影响范围")
		}
		seen[role.Interfaces[0].ID] = true
		switch role.Type { //nolint:exhaustive // Other role types belong to custom zones.
		case dns.RolePrimary:
			primary++
		case dns.RoleForwarding:
			forwarding++
		case dns.RoleSecondary:
		default:
			return errors.New("当前区域包含自定义角色，如需重建，请先用 --force 查看影响范围")
		}
	}
	if primary > 1 || !forward && forwarding > 0 {
		return errors.New("当前区域角色与目标配置冲突，如需重建，请先用 --force 查看影响范围")
	}
	return nil
}
