package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam/dns"
)

type recordMembership struct {
	ReverseRecord *bool         `json:"reverseRecord"`
	View          bam.Reference `json:"view"`
	Links         parentLinks   `json:"_links"`
}

type zoneRecordDocument struct {
	dns.Record
	recordMembership
}

func (r *zoneRecordDocument) UnmarshalJSON(data []byte) error {
	if err := r.Record.UnmarshalJSON(data); err != nil {
		return err
	}
	return json.Unmarshal(data, &r.recordMembership)
}

func (r zoneRecordDocument) checkZone(api *session, zone dns.Zone) error {
	name := strings.ToLower(strings.TrimSuffix(recordAbsoluteName(r.Record), "."))
	suffix := strings.ToLower(strings.TrimSuffix(zone.AbsoluteName, "."))
	if r.ID <= 0 || r.View.ID != 0 && zone.View.ID != 0 && r.View.ID != zone.View.ID ||
		!api.belongsToParent(r.Configuration.ID, r.Links, "zones", zone.ID) ||
		zone.Type != "ExternalHostsZone" && name != "" && name != suffix && !strings.HasSuffix(name, "."+suffix) {
		return fmt.Errorf("DNS 记录 ID %d 的归属与区域 ID %d、视图 %d 不符", r.ID, zone.ID, zone.View.ID)
	}
	return nil
}

func (r zoneRecordDocument) checkRecord(api *session, zone dns.Zone, expected dns.Record) error {
	if err := r.checkZone(api, zone); err != nil {
		return err
	}
	owner := recordAbsoluteName(expected)
	if r.ID != expected.ID || r.Type != expected.Type {
		return fmt.Errorf("DNS 记录 ID %d 的标识或类型与所选记录不符", expected.ID)
	}
	if owner != "" && !sameName(recordAbsoluteName(r.Record), owner) {
		return fmt.Errorf("BAM 返回的记录名 %q 与请求的 %q 不符，请核对记录 ID %d", recordAbsoluteName(r.Record), owner, r.ID)
	}
	if want, ok := expected.Details.(*dns.GenericDetails); ok {
		got, ok := r.Details.(*dns.GenericDetails)
		if !ok || got.RecordType != want.RecordType {
			return fmt.Errorf("DNS 记录 ID %d 与所选的 Generic %s 类型不符", expected.ID, want.RecordType)
		}
	}
	return nil
}

func (api *session) zoneRecords(ctx context.Context, zone dns.Zone, filter bam.Filter, matches func(dns.Record) bool) ([]dns.Record, error) {
	records := bam.ChildCollection[zoneRecordDocument](api.client, "zones", zone.ID, "resourceRecords")
	selected := []dns.Record{}
	for item, err := range records.All(ctx, bam.ListOptions{Where: filter}) {
		if err != nil {
			return nil, err
		}
		if matches(item.Record) {
			if err := item.checkZone(api, zone); err != nil {
				return nil, err
			}
			selected = append(selected, item.Record)
		}
	}
	return selected, nil
}

// A Host projection can omit part or all of its address relationships.
// Capture the full association set both for approval and just before deletion.
func (api *session) removalLinks(ctx context.Context, record dns.Record) error {
	host, ok := record.Details.(*dns.HostDetails)
	if !ok {
		return nil
	}
	links, err := collect(dns.New(api.client).Addresses(record.ID).All(ctx, bam.ListOptions{}))
	if err != nil {
		return err
	}
	slices.SortFunc(links, func(a, b dns.Address) int { return cmp.Compare(a.ID, b.ID) })
	for i, link := range links {
		if link.ID <= 0 || i > 0 && link.ID == links[i-1].ID || !link.Address.IsValid() {
			return fmt.Errorf("无法确认 Host 记录 ID %d 的地址关联，请先核对", record.ID)
		}
	}
	host.Addresses = links
	return nil
}

func (api *session) deleteRecord(ctx context.Context, zone dns.Zone, record dns.Record, opts []bam.WriteOption) error {
	records := bam.NewCollection[zoneRecordDocument](api.client, "resourceRecords")
	current, err := records.Get(ctx, record.ID)
	if err == nil {
		err = current.checkRecord(api, zone, record)
	}
	if err == nil {
		err = api.removalLinks(ctx, current.Record)
	}
	if err == nil && (!equalTTL(record.TTL, current.TTL) || !reflect.DeepEqual(record.Details, current.Details)) {
		err = errors.New("DNS 记录内容已变化，请重新预览")
	}
	if err != nil {
		return workflow.VerificationError{BeforeWrite: true, Err: err}
	}
	return records.Delete(ctx, record.ID, opts...)
}

func (api *session) updateRecord(ctx context.Context, zone dns.Zone, record dns.Record, changes dns.RecordChanges, opts []bam.WriteOption) (dns.Record, error) {
	records := bam.NewCollection[zoneRecordDocument](api.client, "resourceRecords")
	var expected dns.Record
	var ready bool
	updated, err := records.Update(ctx, record.ID, func(doc bam.Document) error {
		var current zoneRecordDocument
		if err := doc.Decode(&current); err != nil {
			return err
		}
		if err := current.checkRecord(api, zone, record); err != nil {
			return err
		}
		if _, unknown := current.Details.(*dns.UnknownDetails); unknown {
			return fmt.Errorf("BAM 不支持更新 DNS 记录类型 %q", current.Type)
		}
		if !equalTTL(record.TTL, current.TTL) || current.Type != string(dns.Host) && !reflect.DeepEqual(record.Details, current.Details) {
			return errors.New("DNS 记录内容已变化，请重新预览")
		}
		if err := changes.Apply(doc); err != nil {
			return err
		}
		if current.Type == string(dns.Host) {
			if err := api.preserveHostLinks(ctx, doc, record, changes); err != nil {
				return err
			}
		}
		if err := doc.Decode(&expected); err != nil {
			return err
		}
		ready = true
		return nil
	}, opts...)
	if err != nil && !ready {
		return dns.Record{}, workflow.VerificationError{BeforeWrite: true, Err: err}
	}
	if err == nil {
		err = updated.checkWrite(api, zone, expected)
	}
	return updated.Record, err
}

// Host PUTs must carry the existing PTR setting and every address relationship.
// The full record document may omit those relationships even when the host has addresses.
func (api *session) preserveHostLinks(ctx context.Context, doc bam.Document, record dns.Record, changes dns.RecordChanges) error {
	if raw := string(doc["reverseRecord"]); raw != "true" && raw != "false" {
		return errors.New("BAM 未返回 Host 的反向记录设置")
	}
	if host, ok := changes.(dns.HostChanges); ok && host.Addresses.IsSet() {
		expected, ok := record.Details.(*dns.HostDetails)
		current, err := collect(dns.New(api.client).Addresses(record.ID).All(ctx, bam.ListOptions{}))
		if err != nil {
			return err
		}
		if !ok || !slices.Equal(current, expected.Addresses) || expected.ReverseRecord != (string(doc["reverseRecord"]) == "true") {
			return errors.New("主机地址或反向记录设置已变化，请重新预览")
		}
		return nil
	}
	type addressRef struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	}
	var addresses []addressRef
	for address, err := range dns.New(api.client).Addresses(record.ID).All(ctx, bam.ListOptions{}) {
		if err != nil {
			return err
		}
		if address.ID <= 0 || address.Type != "IPv4Address" && address.Type != "IPv6Address" {
			return errors.New("BAM 返回无效的 Host 地址关联")
		}
		addresses = append(addresses, addressRef{ID: address.ID, Type: address.Type})
	}
	if len(addresses) == 0 {
		return errors.New("BAM 未返回 Host 的地址关联")
	}
	return doc.Set("addresses", addresses)
}
