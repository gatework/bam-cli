package cli

import (
	"context"
	"fmt"
	"slices"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam/dns"
)

type zoneRoleDocument struct {
	dns.Role
	Links      parentLinks         `json:"_links"`
	Interfaces []dns.RoleInterface `json:"interfaces"`
	Embedded   struct {
		Interfaces []dns.RoleInterface `json:"interfaces"`
	} `json:"_embedded"`
}

func (r zoneRoleDocument) checkZone(api *session, zone dns.Zone) error {
	if r.ID <= 0 || r.Type != "DNSDeploymentRole" || r.View.ID != 0 && r.View.ID != zone.View.ID ||
		!api.belongsToParent(r.Configuration.ID, r.Links, "zones", zone.ID) {
		return fmt.Errorf("DNS 角色 ID %d 的归属与区域 ID %d、视图 %d 不符", r.ID, zone.ID, zone.View.ID)
	}
	return nil
}

func (r zoneRoleDocument) checkAssignment(api *session, zone dns.Zone, kind dns.RoleType, interfaces []dns.RoleInterface) error {
	if err := r.checkZone(api, zone); err != nil {
		return err
	}
	if r.RoleType != "" && r.RoleType != kind {
		return fmt.Errorf("区域 ID %d 的 DNS 角色 ID %d 为 %q，与计划角色 %q 不符", zone.ID, r.ID, r.RoleType, kind)
	}
	for _, refs := range [][]dns.RoleInterface{r.Interfaces, r.Embedded.Interfaces} {
		if refs != nil && !slices.EqualFunc(refs, interfaces, func(got, want dns.RoleInterface) bool {
			return got.ID == want.ID && (got.Type == "" || got.Type == want.Type) &&
				(got.Role == "" || got.Role == want.Role || want.Role == "" && got.Role == "SERVICE")
		}) {
			return fmt.Errorf("区域 ID %d 的 DNS 角色 ID %d 关联的接口与计划不符", zone.ID, r.ID)
		}
	}
	return nil
}

func (api *session) zoneRoles(ctx context.Context, zone dns.Zone) ([]zoneRole, error) {
	// BAM 9.6 accepts mixed deployment role types on this endpoint without a type filter.
	roles := bam.ChildCollection[zoneRoleDocument](api.client, "zones", zone.ID, "deploymentRoles")
	client := dns.New(api.client)
	var out []zoneRole
	for role, err := range roles.All(ctx, bam.ListOptions{}) {
		if err != nil {
			return nil, err
		}
		if role.Type != "DNSDeploymentRole" {
			continue
		}
		if err := role.checkZone(api, zone); err != nil {
			return nil, err
		}
		refs, err := collect(client.RoleInterfaces(role.ID).All(ctx, bam.ListOptions{}))
		if err != nil {
			return nil, err
		}
		out = append(out, zoneRole{ID: role.ID, Type: role.RoleType, Interfaces: refs})
	}
	return out, nil
}

// Global role mutations use the same complete document BAM returns immediately before the write.
func (api *session) zoneRoleForWrite(ctx context.Context, zone dns.Zone, role zoneRole) (bam.Document, error) {
	doc, err := bam.NewCollection[zoneRoleDocument](api.client, "deploymentRoles").Document(ctx, role.ID)
	if err == nil {
		var current zoneRoleDocument
		if err = doc.Decode(&current); err == nil {
			err = current.checkAssignment(api, zone, role.Type, role.Interfaces)
		}
	}
	if err != nil {
		return nil, workflow.VerificationError{BeforeWrite: true, Err: err}
	}
	return doc, nil
}

func (api *session) deleteZoneRole(ctx context.Context, zone dns.Zone, role zoneRole, options []bam.WriteOption) error {
	if _, err := api.zoneRoleForWrite(ctx, zone, role); err != nil {
		return err
	}
	return bam.NewCollection[zoneRoleDocument](api.client, "deploymentRoles").Delete(ctx, role.ID, options...)
}

func (api *session) updateZoneRole(ctx context.Context, zone dns.Zone, role zoneRole, spec dns.RoleSpec, options []bam.WriteOption) (dns.Role, error) {
	doc, err := api.zoneRoleForWrite(ctx, zone, role)
	if err != nil {
		return dns.Role{}, err
	}
	changes := dns.RoleChanges{Interfaces: bam.Set(spec.Interfaces)}
	if err := changes.Apply(doc); err != nil {
		return dns.Role{}, workflow.VerificationError{BeforeWrite: true, Err: err}
	}
	updated, err := bam.NewCollection[zoneRoleDocument](api.client, "deploymentRoles").Replace(ctx, role.ID, doc, options...)
	if err == nil {
		err = updated.checkAssignment(api, zone, spec.RoleType, spec.Interfaces)
	}
	return updated.Role, err
}

func (api *session) createZoneRole(ctx context.Context, zone dns.Zone, spec dns.RoleSpec, options []bam.WriteOption) (dns.Role, error) {
	roles := bam.ChildCollection[zoneRoleDocument](api.client, "zones", zone.ID, "deploymentRoles")
	created, err := roles.Create(ctx, spec, options...)
	if err == nil {
		err = created.checkAssignment(api, zone, spec.RoleType, spec.Interfaces)
	}
	return created.Role, err
}
