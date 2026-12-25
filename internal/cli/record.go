package cli

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

type recordInput struct {
	zone, owner, kind, data string
	target, ttl             int64
	priority, weight        int32
	port                    uint16
}

func (r *recordInput) flags(cmd *cobra.Command, adding bool) {
	flags := cmd.Flags()
	if adding {
		flags.StringVar(&r.kind, "type", "A", "DNS 记录类型")
	}
	flags.StringVar(&r.data, "data", "", "记录数据或 TXT 文本")
	flags.Int64Var(&r.target, "target-id", 0, "关联的 BAM 记录 ID")
	flags.Int64Var(&r.ttl, "ttl", 0, "TTL，单位为秒")
	flags.Int32Var(&r.priority, "priority", 0, "MX 或 SRV 优先级")
	flags.Int32Var(&r.weight, "weight", 0, "SRV 权重")
	flags.Uint16Var(&r.port, "port", 0, "SRV 端口")
}

func records(o *options) *cobra.Command {
	var input recordInput
	root := &cobra.Command{Use: "record", Short: "管理 DNS 区域中的记录"}
	o.dnsFlags(root, true, false)
	root.PersistentFlags().StringVar(&input.zone, "zone", "", "指定区域的完整域名")
	for _, action := range []string{"list", "get", "add", "update", "delete"} {
		use, argc := action+" <record-id>", 1
		if action == "list" {
			use, argc = action+" [域名]", 0
		}
		if action == "add" {
			use = action + " <fqdn>"
		}
		cmd := command(use, "查询或变更 DNS 记录", argc, o.dnsOperation("", func(cmd *cobra.Command, args []string, api *session, views selectedViews) error {
			return o.runRecordAction(cmd, api, views.ids[0], action, args, input)
		}))
		if action == "list" {
			cmd.Short = "按域名查询记录，或列出整个区域的记录"
			cmd.Args = func(cmd *cobra.Command, args []string) error {
				if len(args) <= 1 {
					return nil
				}
				return argsCount(1)(cmd, args)
			}
			cmd.Example = helpExamples(
				helpExample{"bam dns record list app.example.com", "查询域名配置"},
				helpExample{"bam dns record list --zone example.com", "列出区域记录"},
			)
			cmd.Flags().BoolVar(&o.detail, "detail", false, "显示 DNS 视图、区域 ID、记录 ID 和 TTL")
		}
		cmd.PreRunE = func(_ *cobra.Command, args []string) error {
			if action == "list" {
				return input.selectRecords(args)
			}
			return input.selectRecords(nil)
		}
		if action == "add" || action == "update" {
			input.flags(cmd, action == "add")
		}
		if action == "update" {
			cmd.MarkFlagsOneRequired("data", "target-id", "ttl", "priority", "weight", "port")
		}
		if action == "add" || action == "update" || action == "delete" {
			o.writeFlags(cmd)
		}
		root.AddCommand(cmd)
	}
	return root
}

func configureLookup(root *cobra.Command, o *options) {
	o.dnsFlags(root, false, true)
	root.Flags().BoolVar(&o.detail, "detail", false, "显示 DNS 视图、记录 TTL 或 IP 网段利用率")
	root.Flags().BoolVar(&o.clientMatches, "client-matches", false, "展开 DNS 视图的客户端匹配规则")
	root.Args = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return nil
		}
		if len(args) == 1 && !strings.Contains(args[0], ".") {
			return argsCount(0)(cmd, args)
		}
		return nil
	}
	root.RunE = func(cmd *cobra.Command, args []string) error {
		if o.example {
			if len(args) != 0 {
				return invalid("--example 请单独使用")
			}
			_, err := io.WriteString(cmd.OutOrStdout(), "\n示例\n"+cmd.Example+"\n")
			return err
		}
		if len(args) == 0 {
			return cmd.Help()
		}
		if len(args) == 1 {
			if ip, err := netip.ParseAddr(args[0]); err == nil && ip.Is4() {
				if cmd.Flags().Changed("view") || cmd.Flags().Changed("view-group") || o.clientMatches {
					return invalid("--view、--view-group 和 --client-matches 仅用于 DNS 域名查询")
				}
				return o.registeredAddress(cmd, args)
			}
		}
		if err := validateLookupNames(args); err != nil {
			return err
		}
		return o.dnsOperation(productionViews, func(cmd *cobra.Command, args []string, api *session, views selectedViews) error {
			report := *o
			report.recordLookupJSON = len(args) == 1 && !views.grouped && !o.clientMatches
			return report.lookupDomains(cmd, api, views.ids, args)
		})(cmd, args)
	}
}

func (o *options) runRecordAction(cmd *cobra.Command, api *session, view int64, action string, args []string, input recordInput) error {
	zone, err := input.lookupZone(cmd.Context(), api, view)
	if err != nil {
		return err
	}
	return o.recordAction(cmd, api, zone, action, args, input)
}

func (r *recordInput) selectRecords(args []string) error {
	if len(args) > 0 {
		name, err := domain(args[0], true)
		if err != nil {
			return err
		}
		r.owner = name
	}
	if r.zone == "" {
		if r.owner == "" {
			return invalid("请指定要查询的域名，或用 --zone 指定 DNS 区域")
		}
		return nil
	}
	name, err := domain(r.zone, false)
	if err != nil {
		return invalid("--zone 必须是有效的完整域名")
	}
	r.zone = name
	if r.owner != "" && r.owner != name && !strings.HasSuffix(r.owner, "."+name) {
		return invalid("要查询的域名必须属于 --zone 指定的区域")
	}
	return nil
}

func (r *recordInput) lookupZone(ctx context.Context, api *session, view int64) (dns.Zone, error) {
	if err := api.verifyView(ctx, view); err != nil {
		return dns.Zone{}, err
	}
	if r.zone != "" {
		return lookupZone(ctx, api.client, view, r.zone)
	}
	return containingZone(ctx, api.client, view, r.owner)
}

func containingZone(ctx context.Context, client *bam.Client, view int64, name string) (dns.Zone, error) {
	return findContainingZone(name, func(suffix string) (dns.Zone, error) { return lookupZone(ctx, client, view, suffix) })
}

func findContainingZone(name string, lookup func(string) (dns.Zone, error)) (dns.Zone, error) {
	for name != "" {
		zone, err := lookup(name)
		if !errors.Is(err, bam.ErrNotFound) {
			return zone, err
		}
		_, name, _ = strings.Cut(name, ".")
	}
	return dns.Zone{}, bam.ErrNotFound
}

func (o *options) recordAction(cmd *cobra.Command, api *session, zone dns.Zone, action string, args []string, input recordInput) error {
	ctx := cmd.Context()
	client := dns.New(api.client)
	records := client.Records(zone.ID)
	if action == "add" {
		return o.addRecord(cmd, api, zone, args[0], input)
	}
	if action == "list" {
		var options bam.ListOptions
		if input.owner != "" {
			options.Where = bam.Match("absoluteName", input.owner)
		}
		items, err := collect(records.All(ctx, options))
		if err != nil {
			return err
		}
		return o.listRecords(cmd, api, zone, items, input.owner)
	}
	id, err := idArg(args[0])
	if err != nil {
		return err
	}
	item, err := api.recordByID(ctx, zone, id)
	if err != nil {
		return err
	}
	switch action {
	case "get":
		doc, err := records.Document(ctx, id)
		if err != nil {
			return err
		}
		return emit(cmd, o, doc)
	case "delete":
		return o.applyDNS(cmd, api, deleteStep("delete_record", id, func(ctx context.Context) error { return api.deleteRecord(ctx, zone, item, o.writeOptions()) }))
	default:
		if err := api.verifyRecordTarget(ctx, zone.View.ID, input.target); err != nil {
			return err
		}
		changes, err := input.changes(cmd, item)
		if err != nil {
			return err
		}
		return o.applyDNS(cmd, api, step{Action: "update_record", ViewID: zone.View.ID, ObjectID: id, Apply: func(ctx context.Context) (any, error) {
			updated, err := api.updateRecord(ctx, zone, item, changes, o.writeOptions())
			if updated.ID == 0 {
				return nil, err
			}
			return map[string]any{"id": updated.ID}, err
		}})
	}
}

func (api *session) recordByID(ctx context.Context, zone dns.Zone, id int64) (dns.Record, error) {
	matches := func(item dns.Record) bool { return item.ID == id }
	items, err := api.zoneRecords(ctx, zone, bam.MatchID("id", id), matches)
	if err != nil {
		return dns.Record{}, err
	}
	return identify(items, matches)
}

func (o *options) addRecord(cmd *cobra.Command, api *session, zone dns.Zone, owner string, input recordInput) error {
	fqdn, err := domain(owner, true)
	if err != nil {
		return err
	}
	base := strings.ToLower(strings.TrimSuffix(zone.AbsoluteName, "."))
	if fqdn != base && !strings.HasSuffix(fqdn, "."+base) {
		return invalid("记录必须属于 --zone 指定的区域")
	}
	spec, err := input.spec(cmd, recordOwner(&zone, fqdn))
	if err != nil {
		return err
	}
	if err := api.verifyRecordTarget(cmd.Context(), zone.View.ID, input.target); err != nil {
		return err
	}
	return o.applyDNS(cmd, api, step{Action: "create_record", ViewID: zone.View.ID, Detail: spec, Apply: func(ctx context.Context) (any, error) {
		record, err := createDNSRecord(ctx, api.client, o, zone, fqdn, spec)
		if record.ID <= 0 {
			return nil, err
		}
		return map[string]any{"id": record.ID}, err
	}})
}

type recordTargetScope struct {
	bam.Resource
	Configuration bam.Reference `json:"configuration"`
	View          bam.Reference `json:"view"`
	AbsoluteName  string        `json:"absoluteName"`
	Links         parentLinks   `json:"_links"`
}

func (api *session) verifyRecordTarget(ctx context.Context, view, id int64) error {
	if id == 0 {
		return nil
	}
	target, err := bam.NewCollection[recordTargetScope](api.client, "resourceRecords").Get(ctx, id)
	if err != nil {
		return err
	}
	const outsideView = "关联记录不在选定的 Configuration 或视图中"
	if target.Configuration.ID != api.settings.BAM.ConfigurationID || target.View.ID != 0 && target.View.ID != view {
		return invalid(outsideView)
	}
	if target.Links.Up != nil {
		kind, zoneID, err := api.parentResource(target.Links.Up)
		if err != nil {
			return err
		}
		if kind != "zones" {
			return invalid(outsideView)
		}
		zone, err := bam.NewCollection[dns.Zone](api.client, "zones").Get(ctx, zoneID)
		if err != nil {
			return err
		}
		wantType := "Zone"
		if target.Type == string(dns.External) {
			wantType = "ExternalHostsZone"
		}
		wrongConfiguration := zone.Configuration.ID != 0 && zone.Configuration.ID != target.Configuration.ID
		if zone.Type != wantType || zone.View.ID != view || wrongConfiguration {
			return invalid(outsideView)
		}
		return nil
	}
	if target.View.ID == view {
		return nil
	}
	return api.findRecordTargetInView(ctx, view, target)
}

// A global record can omit both its view and parent link. Confirm its ID in
// the selected view's zone before using it in a write.
func (api *session) findRecordTargetInView(ctx context.Context, view int64, target recordTargetScope) error {
	client := dns.New(api.client)
	var zone dns.Zone
	var err error
	if target.Type == string(dns.External) {
		zone, err = client.ExternalHostsZone(ctx, view)
	} else {
		name := strings.ToLower(strings.TrimSuffix(target.AbsoluteName, "."))
		zone, err = containingZone(ctx, api.client, view, name)
	}
	if err != nil {
		return err
	}
	wrongView := zone.View.ID != 0 && zone.View.ID != view
	wrongConfiguration := zone.Configuration.ID != 0 && zone.Configuration.ID != target.Configuration.ID
	if zone.ID <= 0 || wrongView || wrongConfiguration {
		return invalid("关联记录的父区域不属于选定视图")
	}
	zone.View.ID = view
	row, err := api.recordByID(ctx, zone, target.ID)
	if err != nil {
		return err
	}
	if row.Type != target.Type || row.Configuration.ID != 0 && row.Configuration.ID != target.Configuration.ID {
		return invalid("关联记录与所选区域中的记录不符")
	}
	return nil
}

func (r *recordInput) spec(cmd *cobra.Command, name string) (dns.RecordSpec, error) {
	kind := strings.ToUpper(r.kind)
	if err := r.validate(cmd, kind); err != nil {
		return nil, err
	}
	var ttl *int64
	if cmd.Flags().Changed("ttl") {
		ttl = &r.ttl
	}
	target := dns.RecordTarget{ID: r.target}
	if slices.Contains([]string{"CNAME", "MX", "SRV"}, kind) && r.target <= 0 {
		return nil, invalid("关联记录需要通过 --target-id 指定目标记录 ID")
	}
	var spec dns.RecordSpec
	switch kind {
	case "CNAME":
		spec = dns.AliasRecordSpec{Name: name, TTL: ttl, LinkedRecord: target}
	case "MX":
		spec = dns.MXRecordSpec{Name: name, TTL: ttl, LinkedRecord: target, Priority: r.priority}
	case "SRV":
		spec = dns.SRVRecordSpec{Name: name, TTL: ttl, LinkedRecord: target, Priority: r.priority, Weight: r.weight, Port: r.port}
	case "TXT":
		spec = dns.TXTRecordSpec{Name: name, TTL: ttl, Text: r.data}
	default:
		if !slices.Contains(genericTypes, kind) {
			return nil, invalid("不支持该记录类型")
		}
		spec = dns.GenericRecordSpec{Name: name, TTL: ttl, RecordType: kind, RData: r.data}
	}
	if _, err := spec.MarshalJSON(); err != nil {
		return nil, usageError{err}
	}
	return spec, nil
}

var genericTypes = []string{"A", "AAAA", "A6", "AFSDB", "APL", "CAA", "CERT", "DHCID", "DNAME", "DS", "IPSECKEY", "ISDN", "KEY", "KX", "LOC", "MB", "MG", "MINFO", "MR", "NS", "NSAP", "PTR", "PX", "RP", "RT", "SINK", "SPF", "SSHFP", "TLSA", "WKS", "X25"}

func validateData(kind, data string) error {
	if strings.TrimSpace(data) == "" || strings.ContainsAny(data, "\r\n\x00") {
		return invalid("记录数据必须是非空的单行文本")
	}
	if kind == "A" || kind == "AAAA" {
		ip, err := netip.ParseAddr(data)
		if err != nil || (kind == "A") != ip.Is4() || ip.Zone() != "" || ip.Is4In6() {
			return invalid("IP 地址族与 DNS 记录类型不匹配")
		}
	}
	return nil
}

func (r *recordInput) validate(cmd *cobra.Command, kind string) error {
	switch {
	case r.ttl < 0 || r.ttl > 2147483647:
		return invalid("TTL 超出支持范围")
	case cmd.Flags().Changed("data"):
		if slices.Contains([]string{"CNAME", "MX", "SRV"}, kind) {
			return invalid("请用 --target-id 指定关联记录")
		}
		if err := validateData(kind, r.data); err != nil {
			return err
		}
	}
	if cmd.Flags().Changed("target-id") && (r.target <= 0 || !slices.Contains([]string{"CNAME", "MX", "SRV"}, kind)) {
		return invalid("--target-id 仅用于关联记录，且必须为正整数")
	}
	if cmd.Flags().Changed("priority") && (r.priority < 0 || kind != "MX" && kind != "SRV") {
		return invalid("--priority 仅适用于 MX 或 SRV 记录，且不能为负数")
	}
	if (cmd.Flags().Changed("port") || cmd.Flags().Changed("weight")) && (kind != "SRV" || r.weight < 0) {
		return invalid("--port 和 --weight 仅适用于 SRV 记录，且权重不能为负数")
	}
	return nil
}

func (r *recordInput) changes(cmd *cobra.Command, item dns.Record) (dns.RecordChanges, error) {
	kind := map[string]string{string(dns.Alias): "CNAME", string(dns.MX): "MX", string(dns.SRV): "SRV", string(dns.TXT): "TXT"}[item.Type]
	if data, ok := item.Details.(*dns.GenericDetails); ok {
		kind = data.RecordType
	}
	if err := r.validate(cmd, kind); err != nil {
		return nil, err
	}
	meta := dns.MetadataChanges{TTL: changed(cmd, "ttl", r.ttl)}
	data := changed(cmd, "data", r.data)
	target := changed(cmd, "target-id", dns.RecordTarget{ID: r.target})
	switch dns.RecordKind(item.Type) { //nolint:exhaustive // Other subtypes support only common metadata edits.
	case dns.Generic:
		return dns.GenericChanges{MetadataChanges: meta, RData: data}, nil
	case dns.TXT:
		return dns.TXTChanges{MetadataChanges: meta, Text: data}, nil
	case dns.Alias:
		return dns.AliasChanges{MetadataChanges: meta, LinkedRecord: target}, nil
	case dns.MX:
		return dns.MXChanges{MetadataChanges: meta, LinkedRecord: target, Priority: changed(cmd, "priority", r.priority)}, nil
	case dns.SRV:
		return dns.SRVChanges{MetadataChanges: meta, LinkedRecord: target, Priority: changed(cmd, "priority", r.priority), Weight: changed(cmd, "weight", r.weight), Port: changed(cmd, "port", r.port)}, nil
	default:
		if cmd.Flags().Changed("data") {
			return nil, invalid("此记录类型不支持修改记录数据")
		}
		return meta, nil
	}
}

func validateLookupNames(names []string) error {
	if len(names) == 0 {
		return invalid("请指定至少一个完整域名")
	}
	for _, name := range names {
		if ip, err := netip.ParseAddr(name); err == nil && ip.Is4() {
			return invalid("查询 IPv4 请使用 bam ip <IP地址>")
		}
		if _, err := domain(name, true); err != nil {
			return err
		}
	}
	return nil
}

func dnsLookupCommand(o *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "lookup <域名> [域名...]",
		Short: "查询各视图的域名记录和转发配置",
		Args:  func(_ *cobra.Command, args []string) error { return validateLookupNames(args) },
		RunE: o.dnsOperation(productionViews, func(cmd *cobra.Command, args []string, api *session, views selectedViews) error {
			return o.lookupDomains(cmd, api, views.ids, args)
		}),
	}
	o.dnsFlags(cmd, false, true)
	cmd.Flags().BoolVar(&o.detail, "detail", false, "显示视图、记录 ID 和 TTL")
	cmd.Flags().BoolVar(&o.clientMatches, "client-matches", false, "展开 DNS 视图的客户端匹配规则")
	cmd.Example = helpExamples(helpExample{"bam dns lookup app.example.com api.example.com", "查询多个域名的各视图配置"})
	return cmd
}
