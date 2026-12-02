package cli

import (
	"context"
	"errors"
	"slices"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

func (r recordSet) planAlias(ctx context.Context, api *session, o *options, zone dns.Zone, name string, rows []dns.Record) ([]step, error) {
	if sameName(name, zone.AbsoluteName) {
		return nil, invalid("CNAME 不能设置在区域顶点")
	}
	var old *dns.Record
	for _, row := range rows {
		if row.Type != string(dns.Alias) || old != nil {
			return nil, invalid("同名记录已存在，无法设置 CNAME")
		}
		old = &row
	}
	target, steps, err := r.aliasTarget(ctx, api, o, zone.View.ID)
	if err != nil {
		return nil, err
	}
	if r.preview != nil {
		r.preview.inZone(zone)
		r.preview.targetID = target.ID
		if len(steps) != 0 {
			r.preview.effects = append(r.preview.effects, "新建外部 Host  "+r.cname)
		}
	}
	if old == nil {
		r.preview.alias(nil, dns.RecordTarget{}, r.cname, r.ttl, false)
		detail := dns.AliasRecordSpec{Name: recordOwner(&zone, name), LinkedRecord: *target, TTL: r.ttl}
		return append(steps, step{Action: "create_record", Detail: detail, Apply: func(ctx context.Context) (any, error) {
			spec := detail
			spec.LinkedRecord = *target
			return createDNSRecord(ctx, api.client, o, zone, name, spec)
		}}), nil
	}
	linked, ok := old.Details.(*dns.AliasDetails)
	if !ok {
		return nil, errors.New("BAM 未返回 CNAME 关联信息")
	}
	changeTTL := r.ttlChange(old.TTL)
	sameTarget := len(steps) == 0 && (linked.LinkedRecord.ID > 0 && linked.LinkedRecord.ID == target.ID ||
		linked.LinkedRecord.ID == 0 && sameName(linked.LinkedRecord.AbsoluteName, r.cname))
	r.preview.alias(old, linked.LinkedRecord, r.cname, r.effectiveTTL(old.TTL), sameTarget)
	if sameTarget && !changeTTL.TTL.IsSet() {
		return nil, nil
	}
	return append(steps, step{Action: "update_record", ObjectID: old.ID, Detail: r.cname, Apply: func(ctx context.Context) (any, error) {
		changes := dns.AliasChanges{MetadataChanges: changeTTL}
		if !sameTarget {
			changes.LinkedRecord = bam.Set(*target)
		}
		return api.updateRecord(ctx, zone, *old, changes, o.writeOptions())
	}}), nil
}

func (r recordSet) aliasTarget(ctx context.Context, api *session, o *options, view int64) (*dns.RecordTarget, []step, error) {
	client := dns.New(api.client)
	zone, err := containingZone(ctx, api.client, view, r.cname)
	if err != nil && !errors.Is(err, bam.ErrNotFound) {
		return nil, nil, err
	}
	if err == nil {
		rows, err := ownerRecords(ctx, api, zone, r.cname)
		if err != nil {
			return nil, nil, err
		}
		host, err := identify(rows, func(row dns.Record) bool { return row.Type == string(dns.Host) && row.ID > 0 })
		if err == nil && !r.external {
			return &dns.RecordTarget{ID: host.ID}, nil, nil
		}
		if len(rows) > 0 {
			return nil, nil, invalid("目标已存在于当前视图，请指定唯一可关联的 Host 记录")
		}
	}
	if !r.external {
		return nil, nil, invalid("当前视图未找到目标 Host，外部域名请加 --external")
	}
	external, err := client.ExternalHostsZone(ctx, view)
	if err != nil {
		return nil, nil, err
	}
	if external.ID <= 0 || external.View.ID != 0 && external.View.ID != view ||
		external.Configuration.ID != 0 && external.Configuration.ID != api.settings.BAM.ConfigurationID {
		return nil, nil, errors.New("外部 Host 区域不属于当前视图")
	}
	external.View.ID = view
	rows, err := ownerRecords(ctx, api, external, r.cname)
	if err != nil {
		return nil, nil, err
	}
	if len(rows) > 0 {
		row, err := identify(rows, func(row dns.Record) bool { return row.Type == string(dns.External) && row.ID > 0 })
		if err != nil || slices.ContainsFunc(rows, func(row dns.Record) bool { return row.ID != rows[0].ID }) {
			return nil, nil, invalid("外部 Host 目标不唯一或无效")
		}
		return &dns.RecordTarget{ID: row.ID, Type: dns.External}, nil, nil
	}
	target := dns.ExternalTarget(r.cname)
	spec := dns.ExternalHostRecordSpec{Name: r.cname}
	steps := []step{{Action: "create_external_host", Detail: spec, Apply: func(ctx context.Context) (any, error) {
		row, err := client.Records(external.ID).Create(ctx, spec, o.writeOptions()...)
		row, err = verifyCreatedRecord(row, r.cname, err)
		if err == nil {
			target = dns.RecordTarget{ID: row.ID, Type: dns.External}
		}
		return row, err
	}}}
	return &target, steps, nil
}
