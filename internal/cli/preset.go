package cli

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam/dns"
)

type preset struct {
	views               []int64
	forward, replace    bool
	profile, kind, data string
	record              *recordSet
	preview             *recordPreview
	createOnly          bool
}

type zoneRole struct {
	ID         int64               `json:"id"`
	Type       dns.RoleType        `json:"type"`
	Interfaces []dns.RoleInterface `json:"interfaces"`
}

type zoneInspection struct {
	Zone     dns.Zone         `json:"zone"`
	Children []zoneInspection `json:"children,omitempty"`
	Records  []dns.Record     `json:"records,omitempty"`
	Roles    []zoneRole       `json:"roles,omitempty"`
	Options  []dns.Option     `json:"options,omitempty"`
}

func presets(o *options, forward bool) *cobra.Command {
	p := preset{forward: forward, kind: "A"}
	name := "override"
	if forward {
		name = "forward"
	}
	root := &cobra.Command{Use: name, Short: "管理 DNS 强解析或转发配置"}
	o.dnsFlags(root, true, true)
	root.AddCommand(command("get <fqdn>", "逐视图查询配置", 1, o.dnsOperation("", func(cmd *cobra.Command, args []string, api *session, views selectedViews) error {
		p.views = views.ids
		return p.get(cmd, o, api, args[0])
	})))
	var set *cobra.Command
	if forward {
		set = forwardSetCommand(o, &p, "set")
	} else {
		set = command("set <fqdn>", "将配置应用到所选视图", 1, o.dnsOperation("", func(cmd *cobra.Command, args []string, api *session, views selectedViews) error {
			p.views = views.ids
			return p.set(cmd, o, api, args[0])
		}))
		flags := set.Flags()
		flags.BoolVar(&p.replace, "replace-zone", false, "删除并重建精确匹配的整个 DNS 区域")
		flags.BoolVar(&p.replace, "force", false, "删除精确匹配的 DNS 区域及其内容，再重建强解析")
		flags.StringVar(&p.kind, "type", "A", "Generic 记录类型")
		flags.StringVar(&p.data, "data", "", "记录数据")
		_ = set.MarkFlagRequired("data")
		o.writeFlags(set)
	}
	root.AddCommand(set)
	return root
}

func (p preset) get(cmd *cobra.Command, o *options, api *session, raw string) error {
	ctx := cmd.Context()
	name, views, err := p.targets(ctx, api, raw)
	if err != nil {
		return err
	}
	report := make([]map[string]any, 0, len(views))
	var failure error
	for _, view := range views {
		row := map[string]any{"view_id": view}
		zone, err := lookupZone(ctx, api.client, view, name)
		if err == nil {
			var receipt presetReceipt
			receipt, err = p.readZone(ctx, api, zone, name)
			row["zone"] = zone
			if receipt.rolesRead {
				row["roles"] = receipt.roles
			}
			if err == nil && p.forward {
				row["profile"] = api.classifyForward(receipt.roles)
			} else if err == nil {
				row["records"] = receipt.records
			}
			if !o.json {
				err = errors.Join(p.writeView(cmd, o, api, zone, receipt, err), err)
			}
		}
		if err != nil {
			row["state"] = "failed"
			if errors.Is(err, bam.ErrNotFound) {
				row["state"] = "not_found"
			}
			failure = errors.Join(failure, fmt.Errorf("视图 %d：%w", view, err))
		}
		report = append(report, row)
	}
	if o.json {
		return errors.Join(emit(cmd, o, report), failure)
	}
	return failure
}

type presetReceipt struct {
	roles      []zoneRole
	records    []bam.Document
	forwarding forwardingSummary
	domain     *domainLookup
	rolesRead  bool
}

func (p preset) readZone(ctx context.Context, api *session, zone dns.Zone, name string) (presetReceipt, error) {
	var receipt presetReceipt
	roles, err := dnsRoles(ctx, api.client, "zones", zone.ID)
	if err != nil {
		return receipt, err
	}
	endpoints := make(map[int64][]roleEndpoint, len(roles))
	for _, role := range roles {
		interfaces, err := collect(bam.ChildCollection[roleEndpoint](api.client, "deploymentRoles", role.ID, "interfaces").All(ctx, bam.ListOptions{}))
		if err != nil {
			return receipt, err
		}
		endpoints[role.ID] = interfaces
		refs := make([]dns.RoleInterface, len(interfaces))
		for i := range interfaces {
			refs[i] = interfaces[i].RoleInterface
		}
		receipt.roles = append(receipt.roles, zoneRole{ID: role.ID, Type: role.RoleType, Interfaces: refs})
	}
	receipt.rolesRead = true
	receipt.forwarding, err = summarizeForwarding(roles, func(id int64, purpose string) ([]netip.Addr, error) {
		return endpointsForPurpose(endpoints[id], purpose), nil
	})
	if err != nil {
		return receipt, err
	}
	if p.forward {
		return receipt, nil
	}
	records := dns.New(api.client).Records(zone.ID)
	items, err := collect(records.All(ctx, bam.ListOptions{}))
	if err != nil {
		return receipt, err
	}
	rows := matchRecords(items, name)
	domain, err := api.readDomainRecords(ctx, zone, name, rows, receipt.forwarding, nil)
	receipt.domain = &domain
	if err != nil {
		return receipt, err
	}
	for _, item := range rows {
		doc, err := records.Document(ctx, item.ID)
		if err != nil {
			return receipt, err
		}
		receipt.records = append(receipt.records, doc)
	}
	return receipt, nil
}

func (api *session) classifyForward(roles []zoneRole) string {
	var primary, secondary []int64
	forwarding := false
	for _, role := range roles {
		for _, ref := range role.Interfaces {
			switch role.Type { //nolint:exhaustive // Other role types are classified as custom.
			case dns.RolePrimary:
				primary = append(primary, ref.ID)
			case dns.RoleSecondary:
				secondary = append(secondary, ref.ID)
			case dns.RoleForwarding:
				forwarding = true
			default:
				return "custom"
			}
		}
	}
	if !forwarding || len(primary) != 1 {
		return "custom"
	}
	slices.Sort(secondary)
	match := ""
	for name, spec := range api.settings.DNS.ForwardProfiles {
		expected := slices.Clone(spec.Secondaries)
		slices.Sort(expected)
		if spec.Primary == primary[0] && slices.Equal(expected, secondary) {
			if match != "" {
				return "custom"
			}
			match = name
		}
	}
	if match == "" {
		return "custom"
	}
	return match
}

func (p preset) targets(ctx context.Context, api *session, raw string) (string, []int64, error) {
	name, err := domain(raw, false)
	if err != nil {
		return "", nil, err
	}
	for _, id := range p.views {
		view, err := api.viewByID(ctx, id)
		if err != nil {
			return "", nil, fmt.Errorf("视图 %d：%w", id, err)
		}
		p.preview.addView(view)
	}
	return name, p.views, nil
}

func (p preset) set(cmd *cobra.Command, o *options, api *session, raw string) error {
	ctx := cmd.Context()
	p.kind = strings.ToUpper(p.kind)
	if !p.forward && p.record == nil {
		if !slices.Contains(genericTypes, p.kind) {
			return invalid("强解析要求使用 Generic 记录类型")
		}
		if err := validateData(p.kind, p.data); err != nil {
			return err
		}
	}
	name, views, err := p.targets(ctx, api, raw)
	if err != nil {
		return err
	}
	interfaces, err := api.resolverRoleInterfaces(ctx)
	if err != nil {
		return err
	}
	taskOptions := *o
	taskOptions.dnsViews = views
	o = &taskOptions
	var forwardRoles []dns.RoleSpec
	if p.forward {
		forwardRoles, err = p.desiredRoles(ctx, api, 0, interfaces)
		if err != nil {
			return err
		}
	}
	o.parallelViews = p.forward
	client := dns.New(api.client)
	steps, err := workflow.PreflightViews(ctx, views, api.forward != nil && p.forward, func(i int, view int64) ([]step, error) {
		desired := forwardRoles
		if !p.forward {
			var err error
			desired, err = p.desiredRoles(ctx, api, view, interfaces)
			if err != nil {
				return nil, fmt.Errorf("视图 %d：%w", view, err)
			}
		}
		scoped := p
		if p.preview != nil && p.record != nil {
			record := *p.record
			record.preview = p.preview.views[i]
			scoped.record = &record
		}
		changes, err := scoped.planView(ctx, o, api, client, view, name, desired, interfaces)
		if err != nil {
			if api.forward != nil && p.forward {
				return nil, fmt.Errorf("视图 %s：%w", api.forward.label(view), err)
			}
			return nil, fmt.Errorf("视图 %d：%w", view, err)
		}
		return changes, nil
	})
	if err != nil {
		return err
	}
	return o.applyDNS(cmd, api, steps...)
}

func (api *session) resolverRoleInterfaces(ctx context.Context) ([]dns.RoleInterface, error) {
	identified, err := api.resolverInterfaces(ctx)
	if err != nil {
		return nil, err
	}
	interfaces := make([]dns.RoleInterface, 0, len(identified))
	for _, entry := range identified {
		interfaces = append(interfaces, dns.RoleInterface{ID: entry.ID, Type: entry.Type, Role: "SERVICE"})
	}
	return interfaces, nil
}

func (p preset) planManagedZone(ctx context.Context, api *session, o *options, view int64, name string, interfaces []dns.RoleInterface) ([]step, error) {
	desired, err := p.desiredRoles(ctx, api, view, interfaces)
	if err != nil {
		return nil, err
	}
	return p.planView(ctx, o, api, dns.New(api.client), view, name, desired, interfaces)
}

func (p preset) desiredRoles(ctx context.Context, api *session, view int64, resolvers []dns.RoleInterface) ([]dns.RoleSpec, error) {
	primary := api.settings.DNS.PrimaryInterfaces[view]
	if !p.forward {
		if !slices.ContainsFunc(resolvers, func(r dns.RoleInterface) bool { return r.ID == primary }) {
			return nil, invalid("请为该视图配置一个托管的主解析接口")
		}
		return roleSpecs(resolvers, primary, dns.RoleSecondary), nil
	}
	profile, ok := api.settings.DNS.ForwardProfiles[p.profile]
	if !ok {
		return nil, invalid("找不到指定的转发方案，请核对 --profile 和配置中的 dns.forward_profiles")
	}
	refs, err := api.forwardInterfaces(ctx, profile, resolvers)
	if err != nil {
		return nil, err
	}
	specs := roleSpecs(refs, profile.Primary, dns.RoleSecondary)
	for _, ref := range resolvers {
		specs = append(specs, dns.RoleSpec{RoleType: dns.RoleForwarding, Interfaces: []dns.RoleInterface{ref}})
	}
	return specs, nil
}

func (api *session) forwardInterfaces(ctx context.Context, profile config.ForwardProfile, resolvers []dns.RoleInterface) ([]dns.RoleInterface, error) {
	refs := make([]dns.RoleInterface, 0, 1+len(profile.Secondaries))
	for _, id := range append([]int64{profile.Primary}, profile.Secondaries...) {
		if slices.ContainsFunc(resolvers, func(r dns.RoleInterface) bool { return r.ID == id }) {
			return nil, invalid("转发目标接口不能与解析接口相同")
		}
		entry, err := api.interfaceByID(ctx, id)
		if err != nil {
			return nil, err
		}
		refs = append(refs, dns.RoleInterface{ID: id, Type: entry.Type, Role: "SERVICE"})
	}
	return refs, nil
}

func roleSpecs(refs []dns.RoleInterface, primary int64, other dns.RoleType) []dns.RoleSpec {
	out := make([]dns.RoleSpec, 0, len(refs))
	for _, ref := range refs {
		if ref.ID == primary {
			out = append(out, dns.RoleSpec{RoleType: dns.RolePrimary, Interfaces: []dns.RoleInterface{ref}})
		}
	}
	for _, ref := range refs {
		if ref.ID != primary {
			out = append(out, dns.RoleSpec{RoleType: other, Interfaces: []dns.RoleInterface{ref}})
		}
	}
	return out
}

func (p preset) planView(ctx context.Context, o *options, api *session, client *dns.Client, view int64, name string, desired []dns.RoleSpec, resolvers []dns.RoleInterface) ([]step, error) {
	combined := api.forward != nil && !p.replace
	zone, parentZone, err := locatePresetZone(ctx, api, view, name, combined)
	exists := err == nil
	if err != nil && !errors.Is(err, bam.ErrNotFound) {
		return nil, err
	}
	if exists && p.createOnly {
		return nil, invalid("该域名已有独立区域，请重新查询后再操作")
	}
	var steps []step
	if exists && p.replace {
		inspection, err := inspectZone(ctx, api.client, zone)
		if err != nil {
			return nil, err
		}
		id := zone.ID
		remove := deleteStep("delete_zone", id, func(ctx context.Context) error {
			return client.GlobalZones().Delete(ctx, id, o.writeOptions()...)
		})
		remove.Detail = inspection
		steps = append(steps, remove)
		exists = false
	}
	var roles []zoneRole
	if exists {
		roles, err = zoneRoles(ctx, api.client, zone.ID)
		if err != nil {
			return nil, err
		}
		if err := p.checkExistingRoles(api, roles, desired, resolvers); err != nil {
			return nil, err
		}
	} else {
		parent, spec, err := presetZoneParent(ctx, api, view, name, combined, parentZone)
		if err != nil {
			return nil, err
		}
		zone = dns.Zone{Name: name, AbsoluteName: name}
		steps = append(steps, step{Action: "create_zone", Detail: name, Apply: func(ctx context.Context) (any, error) {
			zone, err = parent.Create(ctx, spec, optionsWith(o, dns.WithMultiLabelZoneNames(true))...)
			if err == nil && (zone.ID <= 0 || zone.View.ID != view || zone.Name == "" || !sameName(zone.AbsoluteName, name)) {
				err = errors.New("BAM 返回的新建区域名称或视图与预期不符")
			}
			return zone, err
		}})
	}
	roleSteps, err := planRoles(o, client, &zone, roles, desired, p.forward)
	if err != nil {
		return nil, err
	}
	steps = append(steps, roleSteps...)
	if p.record != nil && p.record.preview != nil {
		p.record.preview.zoneEffects(zone, !exists, roles, roleSteps)
	}
	if !p.forward {
		recordSteps, err := p.planExistingOrNewRecords(ctx, api, o, &zone, name, exists)
		if err != nil {
			return nil, err
		}
		steps = append(steps, recordSteps...)
	}
	for i := range steps {
		steps[i].ViewID = view
	}
	return steps, nil
}

func (p preset) planExistingOrNewRecords(ctx context.Context, api *session, o *options, zone *dns.Zone, name string, exists bool) ([]step, error) {
	var records []dns.Record
	if exists {
		var err error
		records, err = collect(dns.New(api.client).Records(zone.ID).All(ctx, bam.ListOptions{}))
		if err != nil {
			return nil, err
		}
	}
	return p.planPresetRecords(ctx, api, o, zone, name, records)
}

func (p preset) planPresetRecords(ctx context.Context, api *session, o *options, zone *dns.Zone, name string, records []dns.Record) ([]step, error) {
	if p.record == nil {
		return p.planApex(o, api, zone, name, records)
	}
	scoped := slices.DeleteFunc(records, func(row dns.Record) bool { return !sameName(row.AbsoluteName, name) })
	return p.record.planA(ctx, api, o, zone, name, scoped)
}

func (p preset) checkExistingRoles(api *session, roles []zoneRole, desired []dns.RoleSpec, resolvers []dns.RoleInterface) error {
	if err := checkRoleShape(roles, p.forward); err != nil {
		return err
	}
	if rolesFit(roles, desired) {
		return nil
	}
	if p.forward {
		if profile, ok := api.settings.DNS.ForwardProfiles[api.classifyForward(roles)]; ok {
			original := []dns.RoleSpec{{RoleType: dns.RolePrimary, Interfaces: []dns.RoleInterface{{ID: profile.Primary}}}}
			for _, id := range profile.Secondaries {
				original = append(original, dns.RoleSpec{RoleType: dns.RoleSecondary, Interfaces: []dns.RoleInterface{{ID: id}}})
			}
			for _, ref := range resolvers {
				original = append(original, dns.RoleSpec{RoleType: dns.RoleForwarding, Interfaces: []dns.RoleInterface{ref}})
			}
			if rolesFit(roles, original) {
				return nil
			}
		}
	}
	return errors.New("现有角色与配置拓扑不符，如需重建，请先用 --force --dry-run 查看影响范围")
}

func rolesFit(roles []zoneRole, specs []dns.RoleSpec) bool {
	for _, role := range roles {
		if !slices.ContainsFunc(specs, func(spec dns.RoleSpec) bool {
			return role.Type == spec.RoleType && role.Interfaces[0].ID == spec.Interfaces[0].ID
		}) {
			return false
		}
	}
	return true
}

// Child deployment-role collections on BAM 9.6 reject type filters.
func dnsRoles(ctx context.Context, client *bam.Client, parent string, id int64) ([]dns.Role, error) {
	roles, err := collect(bam.ChildCollection[dns.Role](client, parent, id, "deploymentRoles").All(ctx, bam.ListOptions{}))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(roles, func(role dns.Role) bool { return role.Type != "DNSDeploymentRole" }), nil
}

func zoneRoles(ctx context.Context, client *bam.Client, id int64) ([]zoneRole, error) {
	roles, err := dnsRoles(ctx, client, "zones", id)
	if err != nil {
		return nil, err
	}
	dnsClient := dns.New(client)
	var out []zoneRole
	for _, role := range roles {
		refs, err := collect(dnsClient.RoleInterfaces(role.ID).All(ctx, bam.ListOptions{}))
		if err != nil {
			return nil, err
		}
		out = append(out, zoneRole{ID: role.ID, Type: role.RoleType, Interfaces: refs})
	}
	return out, nil
}

func sameName(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, "."), strings.TrimSuffix(b, "."))
}

func (p preset) planApex(o *options, api *session, zone *dns.Zone, name string, records []dns.Record) ([]step, error) {
	var matches []dns.Record
	for _, record := range records {
		if !sameName(record.AbsoluteName, name) {
			continue
		}
		if record.Type == string(dns.Alias) || record.Type == string(dns.Host) && (p.kind == "A" || p.kind == "AAAA") {
			return nil, errors.New("区域顶点已有冲突记录，如需重建，请先用 --force --dry-run 查看影响范围")
		}
		data, ok := record.Details.(*dns.GenericDetails)
		if ok && data.RecordType == p.kind {
			matches = append(matches, record)
		}
	}
	if len(matches) > 1 {
		return nil, bam.ErrAmbiguous
	}
	if len(matches) == 1 {
		record := matches[0]
		if details, ok := record.Details.(*dns.GenericDetails); ok && details.RData == p.data {
			return nil, nil
		}
		changes := dns.GenericChanges{RData: bam.Set(p.data)}
		return []step{{Action: "update_apex_record", ObjectID: record.ID, Detail: p.data, Apply: func(ctx context.Context) (any, error) {
			updated, err := dns.New(api.client).Records(zone.ID).Update(ctx, record.ID, changes, optionsWith(o, dns.WithSameNameAsZone(true))...)
			return updated.ID, err
		}}}, nil
	}
	return []step{{Action: "create_apex_record", Detail: map[string]string{"type": p.kind, "data": p.data}, Apply: func(ctx context.Context) (any, error) {
		record, err := createDNSRecord(ctx, api.client, o, *zone, name, dns.GenericRecordSpec{Name: zone.Name, RecordType: p.kind, RData: p.data})
		return record.ID, err
	}}}, nil
}

func locatePresetZone(ctx context.Context, api *session, view int64, name string, combined bool) (dns.Zone, dns.Zone, error) {
	var zone dns.Zone
	var err error
	var parentZone dns.Zone

	if combined {
		q := domainQuery{api: api, zones: map[zoneKey][]dns.Zone{}}
		zone, err = q.containingZone(ctx, view, name)
		if err == nil && !sameName(zone.AbsoluteName, name) {
			parentZone = zone
			err = bam.ErrNotFound
		}
	} else {
		zone, err = lookupZone(ctx, api.client, view, name)
	}
	return zone, parentZone, err
}

func presetZoneParent(ctx context.Context, api *session, view int64, name string, combined bool, parentZone dns.Zone) (dns.Zones, dns.ZoneSpec, error) {
	if !combined {
		return newZone(ctx, api.client, view, name)
	}
	client := dns.New(api.client)
	parent := client.Zones(view)
	if parentZone.ID > 0 {
		parent = client.Subzones(parentZone.ID)
	}
	enabled := true
	return parent, dns.ZoneSpec{AbsoluteName: name, DeploymentEnabled: &enabled}, nil
}
