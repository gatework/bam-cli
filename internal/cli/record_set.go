package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/gatework/bam-cli/internal/workflow"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
	"github.com/gatework/bam/ipam"
)

type recordSet struct {
	addresses                   []netip.Addr
	cname                       string
	replace, external, override bool
	ttl                         *int64
	preview                     *recordViewPreview
}

func dnsSetCommand(o *options) *cobra.Command {
	var input recordSet
	var ttl int64
	cmd := &cobra.Command{Use: "dns <域名> [IPv4...]", Short: "设置多值 A 记录或 CNAME"}
	cmd.Args = func(_ *cobra.Command, args []string) error {
		if len(args) == 0 {
			return invalid("请指定要设置的域名及 IPv4 地址或 --cname")
		}
		_, err := domain(args[0], true)
		return err
	}
	cmd.PreRunE = func(cmd *cobra.Command, args []string) error {
		if cmd.Flags().Changed("cname") && input.cname == "" {
			return invalid("CNAME 目标不能为空")
		}
		if cmd.Flags().Changed("ttl") {
			input.ttl = &ttl
		}
		_, err := input.validated(strings.ToLower(strings.TrimSuffix(args[0], ".")), args[1:])
		return err
	}
	cmd.RunE = o.dnsOperation(productionViews, func(cmd *cobra.Command, args []string, api *session, views selectedViews) error {
		return input.run(cmd, o, api, views.ids, args[0], args[1:])
	})
	flags := cmd.Flags()
	flags.StringVar(&input.cname, "cname", "", "CNAME 的完整目标域名")
	flags.BoolVar(&input.replace, "replace", false, "以输入值替换同名 IPv4 地址集合")
	flags.BoolVar(&input.external, "external", false, "目标是外部域名")
	flags.BoolVar(&input.override, "override", false, "在同名独立区域配置强解析")
	flags.Int64Var(&ttl, "ttl", 0, "显式设置 TTL 秒数")
	o.dnsFlags(cmd, false, true)
	o.writeFlags(cmd)
	o.previewFlag(cmd)
	cmd.Example = helpExamples(
		helpExample{"bam dns app.example.com 192.0.2.20 192.0.2.21", "补充两个 A 值"},
		helpExample{"bam dns alias.example.com --cname app.example.com", "设置 CNAME"},
	)
	return cmd
}

func (r recordSet) run(cmd *cobra.Command, o *options, api *session, views []int64, raw string, addresses []string) error {
	name, err := domain(raw, true)
	if err != nil {
		return err
	}
	r, err = r.validated(name, addresses)
	if err != nil {
		return err
	}
	taskOptions := *o
	taskOptions.dnsRecord = r.summary(name)
	var preview *recordPreview
	if o.dryRun && !o.json {
		preview = &recordPreview{record: taskOptions.dnsRecord, replace: r.replace, explicitTTL: r.ttl != nil}
		taskOptions.preview = preview
	}
	o = &taskOptions
	if r.override {
		return (preset{views: views, record: &r, preview: preview}).set(cmd, o, api, name)
	}
	ctx := cmd.Context()
	o.dnsViews = views
	steps, err := workflow.PreflightViews(ctx, views, false, func(_ int, view int64) ([]step, error) {
		verified, err := api.viewByID(ctx, view)
		if err != nil {
			return nil, fmt.Errorf("视图 %d：%w", view, err)
		}
		r.preview = preview.addView(verified)
		changes, err := r.planView(ctx, api, o, view, name)
		if err != nil {
			return nil, fmt.Errorf("视图 %d：%w", view, err)
		}
		return changes, nil
	})
	if err != nil {
		return err
	}
	return o.applyDNS(cmd, api, steps...)
}

func (r recordSet) validated(name string, addresses []string) (recordSet, error) {
	if r.ttl != nil && (*r.ttl < 0 || *r.ttl > 2147483647) {
		return r, invalid("TTL 超出支持范围")
	}
	if r.cname != "" {
		if len(addresses) != 0 || r.replace || r.override {
			return r, invalid("CNAME 不能与地址、--replace 或 --override 同时使用")
		}
		target, err := domain(r.cname, false)
		if err != nil || sameName(target, name) {
			return r, invalid("CNAME 目标必须是另一个有效的完整域名")
		}
		r.cname = target
		return r, nil
	}
	if len(addresses) == 0 || r.external {
		return r, invalid("请提供 IPv4 地址，或用 --cname 指定目标")
	}
	for _, raw := range addresses {
		addr, err := ipv4(raw)
		if err != nil {
			return r, err
		}
		if !slices.Contains(r.addresses, addr) {
			r.addresses = append(r.addresses, addr)
		}
	}
	return r, nil
}

func (r recordSet) planView(ctx context.Context, api *session, o *options, view int64, name string) ([]step, error) {
	zone, err := containingZone(ctx, api.client, view, name)
	if err != nil {
		return nil, err
	}
	roles, err := dnsRoles(ctx, api.client, "zones", zone.ID)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(roles, func(role dns.Role) bool { return role.RoleType == dns.RoleForwarding }) {
		return r.planUnderForwarding(ctx, api, o, zone, name)
	}
	rows, err := ownerRecords(ctx, api, zone, name)
	if err != nil {
		return nil, err
	}
	if r.cname != "" {
		return r.planAlias(ctx, api, o, zone, name, rows)
	}
	return r.planA(ctx, api, o, &zone, name, rows)
}

func (r recordSet) planUnderForwarding(ctx context.Context, api *session, o *options, parent dns.Zone, name string) ([]step, error) {
	if r.cname != "" {
		return nil, invalid("域名所在区域配置了转发，CNAME 需写入权威区域")
	}
	if sameName(name, parent.AbsoluteName) {
		return nil, invalid("该域名本身已有转发配置，请先核对当前设置")
	}
	rows, err := ownerRecords(ctx, api, parent, name)
	if err != nil {
		return nil, err
	}
	if len(rows) != 0 {
		return nil, invalid("上级转发区域中已有该域名的记录，请先核对当前设置")
	}
	interfaces, err := api.resolverRoleInterfaces(ctx)
	if err != nil {
		return nil, err
	}
	r.override = true
	return (preset{record: &r, createOnly: true}).planManagedZone(ctx, api, o, parent.View.ID, name, interfaces)
}

func ownerRecords(ctx context.Context, api *session, zone dns.Zone, name string) ([]dns.Record, error) {
	filter := bam.Match("absoluteName", name)
	if zone.Type == "ExternalHostsZone" {
		filter = bam.Or(filter, bam.Match("name", name))
	}
	return api.zoneRecords(ctx, zone, filter, func(row dns.Record) bool { return sameName(recordAbsoluteName(row), name) })
}

func aRecords(rows []dns.Record) ([]dns.Record, *dns.Record, error) {
	var generic []dns.Record
	var host *dns.Record
	for _, row := range rows {
		switch data := row.Details.(type) {
		case *dns.AliasDetails:
			return nil, nil, invalid("同名 CNAME 已存在")
		case *dns.HostDetails:
			if host != nil {
				return nil, nil, bam.ErrAmbiguous
			}
			host = &row
		case *dns.GenericDetails:
			if data.RecordType == "A" {
				generic = append(generic, row)
			}
		}
	}
	if host != nil && len(generic) != 0 {
		return nil, nil, invalid("同名 A 同时存在 Host 和 Generic 记录，请先核对 BAM 配置")
	}
	return generic, host, nil
}

func (r recordSet) planA(ctx context.Context, api *session, o *options, zone *dns.Zone, name string, rows []dns.Record) ([]step, error) {
	r.preview.inZone(*zone)
	generic, host, err := aRecords(rows)
	if err != nil {
		return nil, err
	}
	if host != nil {
		if r.override {
			return nil, invalid("强解析区域存在同名 Host 记录")
		}
		return r.planHost(ctx, api, o, zone, name, host)
	}
	if len(generic) != 0 || r.override {
		return r.planGenericA(api, o, zone, name, generic)
	}
	managed, err := managedAddresses(ctx, api, r.addresses)
	if err != nil {
		return nil, err
	}
	if !managed {
		return r.planGenericA(api, o, zone, name, nil)
	}
	spec := dns.HostRecordSpec{Name: recordOwner(zone, name), TTL: r.ttl, Addresses: r.addresses}
	if r.preview != nil {
		r.preview.host(0, nil, r.addresses, nil, r.ttl)
	}
	return []step{createRecordStep(api, o, zone, name, spec)}, nil
}

func managedAddresses(ctx context.Context, api *session, addresses []netip.Addr) (bool, error) {
	for _, addr := range addresses {
		item, err := api.address(ctx, addr)
		if errors.Is(err, bam.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		switch item.State { //nolint:exhaustive // Only assigned host addresses can be linked.
		case ipam.StateStatic, ipam.StateReserved, ipam.StateDHCPReserved, ipam.StateDHCPAllocated, ipam.StateDHCPLeased:
		default:
			return false, nil
		}
	}
	return true, nil
}

func (r recordSet) planHost(ctx context.Context, api *session, o *options, zone *dns.Zone, name string, host *dns.Record) ([]step, error) {
	client := dns.New(api.client)
	linked, err := collect(client.Addresses(host.ID).All(ctx, bam.ListOptions{}))
	if err != nil {
		return nil, err
	}
	var existing, wanted, added []netip.Addr
	for _, value := range linked {
		if !value.Address.IsValid() {
			return nil, errors.New("BAM 返回无效的 Host 关联地址")
		}
		existing = append(existing, value.Address)
		if !r.replace || !value.Address.Is4() || slices.Contains(r.addresses, value.Address) {
			wanted = append(wanted, value.Address)
		}
	}
	for _, addr := range r.addresses {
		if !slices.Contains(existing, addr) {
			added = append(added, addr)
			wanted = append(wanted, addr)
		}
	}
	managed, err := managedAddresses(ctx, api, added)
	if err != nil {
		return nil, err
	}
	if !managed {
		return nil, invalid("新增值尚未在 BAM 分配，无法追加到已有 Host 记录")
	}
	metadata := r.ttlChange(host.TTL)
	if metadata.TTL.IsSet() && slices.ContainsFunc(existing, func(addr netip.Addr) bool { return addr.Is6() }) {
		return nil, invalid("该 Host 还包含 AAAA 地址，修改 TTL 会影响其 IPv6 记录")
	}
	var changes dns.HostChanges
	changes.MetadataChanges = metadata
	if !slices.Equal(existing, wanted) {
		changes.Addresses = bam.Set(wanted)
	}
	if r.preview != nil {
		r.preview.host(host.ID, existing, wanted, host.TTL, r.effectiveTTL(host.TTL))
		if details, ok := host.Details.(*dns.HostDetails); ok && details != nil && details.ReverseRecord && changes.Addresses.IsSet() {
			r.preview.effects = append(r.preview.effects, "此 Host 已启用反向记录（PTR），将修改地址关联")
		}
	}
	if !changes.Addresses.IsSet() && !metadata.TTL.IsSet() {
		return nil, nil
	}
	return []step{updateRecordStep(api, o, zone, name, *host, wanted, changes)}, nil
}

func (r recordSet) planGenericA(api *session, o *options, zone *dns.Zone, name string, rows []dns.Record) ([]step, error) {
	ttl := r.ttl
	if ttl == nil && len(rows) > 0 {
		ttl = rows[0].TTL
		for _, row := range rows[1:] {
			if !equalTTL(ttl, row.TTL) {
				return nil, invalid("现有 A 值的 TTL 不一致，请显式指定 --ttl")
			}
		}
	}
	seen := make(map[netip.Addr]bool, len(rows))
	var steps, removals []step
	for _, row := range rows {
		data, ok := row.Details.(*dns.GenericDetails)
		if !ok {
			return nil, errors.New("BAM 返回了意外的记录类型")
		}
		addr, err := ipv4(data.RData)
		if err != nil || row.ID <= 0 {
			return nil, errors.New("BAM 返回无效的 A 记录")
		}
		if r.preview != nil {
			r.preview.before = r.preview.before.with(addr.String(), row.TTL, row.ID)
		}
		if r.replace && !slices.Contains(r.addresses, addr) || seen[addr] {
			removals = append(removals, deleteStep("delete_record", row.ID, func(ctx context.Context) error {
				return api.deleteRecord(ctx, *zone, row, o.writeOptions())
			}))
			continue
		}
		seen[addr] = true
		if r.preview != nil {
			r.preview.after = r.preview.after.with(addr.String(), ttl, row.ID)
		}
		if change := r.ttlChange(row.TTL); change.TTL.IsSet() {
			steps = append(steps, updateRecordStep(api, o, zone, name, row, addr, change))
		}
	}
	for _, addr := range r.addresses {
		if !seen[addr] {
			spec := dns.GenericRecordSpec{Name: recordOwner(zone, name), RecordType: "A", RData: addr.String(), TTL: ttl}
			steps = append(steps, createRecordStep(api, o, zone, name, spec))
			if r.preview != nil {
				r.preview.after = r.preview.after.with(addr.String(), ttl, 0)
			}
		}
	}
	return append(steps, removals...), nil
}

func recordOwner(zone *dns.Zone, name string) string {
	if sameName(name, zone.AbsoluteName) {
		return zone.Name
	}
	return strings.TrimSuffix(name, "."+strings.ToLower(strings.TrimSuffix(zone.AbsoluteName, ".")))
}

func recordWriteOptions(o *options, zone *dns.Zone, name string) []bam.WriteOption {
	if sameName(name, zone.AbsoluteName) {
		return optionsWith(o, dns.WithSameNameAsZone(true))
	}
	return o.writeOptions()
}

func createRecordStep(api *session, o *options, zone *dns.Zone, name string, spec dns.RecordSpec) step {
	return step{Action: "create_record", Detail: spec, Apply: func(ctx context.Context) (any, error) {
		return createDNSRecord(ctx, api.client, o, *zone, name, spec)
	}}
}

func createDNSRecord(ctx context.Context, client *bam.Client, o *options, zone dns.Zone, name string, spec dns.RecordSpec) (dns.Record, error) {
	options := recordWriteOptions(o, &zone, name)
	if _, ok := spec.(dns.HostRecordSpec); ok {
		options = append(options, bam.WriteHeader("x-bcn-auto-create-network", "false"))
	}
	if !sameName(zone.AbsoluteName, name) {
		record, err := dns.New(client).Records(zone.ID).Create(ctx, spec, options...)
		return verifyCreatedRecord(record, name, err)
	}
	raw, err := spec.MarshalJSON()
	if err != nil {
		return dns.Record{}, err
	}
	// A relative name takes precedence on BAM 9.6. Use the explicit absolute
	// owner alongside the apex header, matching the appliance's record model.
	var document bam.Document
	if err := json.Unmarshal(raw, &document); err != nil {
		return dns.Record{}, fmt.Errorf("读取 DNS 记录参数失败：%w", err)
	}
	delete(document, "name")
	if err := document.Set("absoluteName", name); err != nil {
		return dns.Record{}, err
	}
	var kind string
	if err := json.Unmarshal(document["type"], &kind); err != nil {
		return dns.Record{}, fmt.Errorf("读取 DNS 记录类型失败：%w", err)
	}
	records := bam.ChildCollection[dns.Record](client, "zones", zone.ID, "resourceRecords")
	record, err := records.Create(ctx, document, options...)
	if err == nil && record.Type != kind {
		return record, fmt.Errorf("BAM 返回的记录类型 %q 与请求的 %q 不符，请核对记录 ID %d", record.Type, kind, record.ID)
	}
	return verifyCreatedRecord(record, name, err)
}

func verifyCreatedRecord(record dns.Record, name string, err error) (dns.Record, error) {
	owner := recordAbsoluteName(record)
	if err == nil && (record.ID <= 0 || !sameName(owner, name)) {
		err = fmt.Errorf("BAM 返回的记录名 %q 与请求的 %q 不符，请核对记录 ID %d", owner, name, record.ID)
	}
	return record, err
}

func recordAbsoluteName(record dns.Record) string {
	if record.AbsoluteName == "" && record.Type == string(dns.External) {
		return record.Name
	}
	return record.AbsoluteName
}

func updateRecordStep(api *session, o *options, zone *dns.Zone, name string, record dns.Record, detail any, changes dns.RecordChanges) step {
	return step{Action: "update_record", ObjectID: record.ID, Detail: detail, Apply: func(ctx context.Context) (any, error) {
		options := recordWriteOptions(o, zone, name)
		if _, ok := changes.(dns.HostChanges); ok {
			options = append(options, bam.WriteHeader("x-bcn-auto-create-network", "false"))
		}
		return api.updateRecord(ctx, *zone, record, changes, options)
	}}
}

func (r recordSet) ttlChange(existing *int64) dns.MetadataChanges {
	if r.ttl != nil && !equalTTL(r.ttl, existing) {
		return dns.MetadataChanges{TTL: bam.Set(*r.ttl)}
	}
	return dns.MetadataChanges{}
}

func (r recordSet) effectiveTTL(existing *int64) *int64 {
	if r.ttl != nil {
		return r.ttl
	}
	return existing
}

func equalTTL(a, b *int64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
