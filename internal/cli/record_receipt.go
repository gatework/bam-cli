package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

// Keep the validated SDK payload and decode ownership links alongside the
// record. A replacement must not remove the old value on a mismatched POST.
func (api *session) createDNSRecord(ctx context.Context, o *options, zone dns.Zone, name string, spec dns.RecordSpec) (dns.Record, error) {
	raw, err := spec.MarshalJSON()
	if err != nil {
		return dns.Record{}, err
	}
	var expected dns.Record
	if err := json.Unmarshal(raw, &expected); err != nil {
		return dns.Record{}, err
	}
	expected.AbsoluteName = name
	options := recordWriteOptions(o, &zone, name)
	if _, ok := spec.(dns.HostRecordSpec); ok {
		options = append(options, bam.WriteHeader("x-bcn-auto-create-network", "false"))
	}
	if sameName(zone.AbsoluteName, name) {
		// A relative name takes precedence on BAM 9.6, even with the apex header.
		var doc bam.Document
		if err := json.Unmarshal(raw, &doc); err != nil {
			return dns.Record{}, err
		}
		delete(doc, "name")
		if err := doc.Set("absoluteName", name); err != nil {
			return dns.Record{}, err
		}
		raw, err = json.Marshal(doc)
		if err != nil {
			return dns.Record{}, err
		}
	}
	records := bam.ChildCollection[zoneRecordDocument](api.client, "zones", zone.ID, "resourceRecords")
	created, err := records.Create(ctx, json.RawMessage(raw), options...)
	if err == nil {
		expected.ID = created.ID
		err = created.checkWrite(api, zone, expected)
	}
	return created.Record, err
}

func (r zoneRecordDocument) checkWrite(api *session, zone dns.Zone, expected dns.Record) error {
	if err := r.checkRecord(api, zone, expected); err != nil {
		return err
	}
	if expected.TTL != nil && !equalTTL(expected.TTL, r.TTL) {
		return fmt.Errorf("BAM 返回的 DNS 记录 ID %d 的 TTL 与请求不符，请核对该记录", r.ID)
	}
	if !r.matchesData(expected) {
		return fmt.Errorf("BAM 返回的 DNS 记录 ID %d 的内容与请求不符，请核对该记录", r.ID)
	}
	return nil
}

func (r zoneRecordDocument) matchesData(expected dns.Record) bool {
	switch want := expected.Details.(type) {
	case *dns.GenericDetails:
		got, ok := r.Details.(*dns.GenericDetails)
		return ok && sameRData(*got, *want)
	case *dns.AliasDetails:
		got, ok := r.Details.(*dns.AliasDetails)
		return ok && sameLink(got.LinkedRecord, want.LinkedRecord)
	case *dns.MXDetails:
		got, ok := r.Details.(*dns.MXDetails)
		return ok && got.Priority == want.Priority && sameLink(got.LinkedRecord, want.LinkedRecord)
	case *dns.SRVDetails:
		got, ok := r.Details.(*dns.SRVDetails)
		return ok && got.Priority == want.Priority && got.Weight == want.Weight && got.Port == want.Port && sameLink(got.LinkedRecord, want.LinkedRecord)
	case *dns.TXTDetails:
		got, ok := r.Details.(*dns.TXTDetails)
		return ok && got.Text == want.Text
	case *dns.HostDetails:
		// Embedded addresses are optional and may be paginated independently.
		return r.ReverseRecord == nil || *r.ReverseRecord == want.ReverseRecord
	default:
		return true
	}
}

func sameLink(got, want dns.RecordTarget) bool {
	if want.Type != "" && got.Type != "" && want.Type != got.Type {
		return false
	}
	if want.ID > 0 {
		return got.ID == want.ID
	}
	return want.AbsoluteName != "" && sameName(got.AbsoluteName, want.AbsoluteName)
}

func sameRData(got, want dns.GenericDetails) bool {
	if got.RecordType != want.RecordType {
		return false
	}
	switch want.RecordType {
	case "A", "AAAA":
		received, err := netip.ParseAddr(got.RData)
		requested, parseErr := netip.ParseAddr(want.RData)
		return err == nil && parseErr == nil && received == requested
	case "NS", "DNAME", "PTR":
		return sameName(got.RData, want.RData)
	default:
		return got.RData == want.RData
	}
}
