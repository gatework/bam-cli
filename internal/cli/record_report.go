package cli

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam/dns"
)

type recordRow struct {
	dns.Record
	Details   dns.RecordDetails `json:"details,omitempty"`
	Addresses []dns.Address     `json:"addresses,omitempty"`
}

func matchRecords(items []dns.Record, owner string) []recordRow {
	rows := make([]recordRow, 0, len(items))
	for _, item := range items {
		if owner == "" || sameName(item.AbsoluteName, owner) {
			rows = append(rows, recordRow{Record: item, Details: item.Details})
		}
	}
	return rows
}

func (o *options) listRecords(cmd *cobra.Command, api *session, zone dns.Zone, items []dns.Record, owner string) error {
	rows := matchRecords(items, owner)
	if owner != "" {
		result, err := api.readDomain(cmd.Context(), zone, owner, rows)
		if o.json {
			return errors.Join(emit(cmd, o, rows), err)
		}
		return errors.Join(o.observation.record(rows), o.writeDomainReport(cmd, result), err)
	}
	if o.json {
		return emit(cmd, o, rows)
	}
	if err := o.observation.record(rows); err != nil {
		return err
	}
	var report strings.Builder
	fmt.Fprintf(&report, "DNS 区域  %s（视图 %d）\n", consoleText(zone.AbsoluteName), zone.View.ID)
	if len(rows) == 0 {
		report.WriteString("此区域暂无 DNS 记录。\n")
	}
	for _, row := range rows {
		value, kind := recordValue(row.Record)
		fmt.Fprintf(&report, "  %s  %s  %s\n", consoleText(row.AbsoluteName), kind, value)
		appendRecordMetadata(&report, row.ID, row.TTL)
	}
	return writeReport(cmd.OutOrStdout(), &report)
}

func (o *options) writeDomainReport(cmd *cobra.Command, result domainLookup) error {
	var report strings.Builder
	if o.detail {
		o.appendDomainViews(&report, []domainLookup{result})
	} else {
		result.appendReport(&report, false)
	}
	return writeReport(cmd.OutOrStdout(), &report)
}

func appendRecordMetadata(report *strings.Builder, id int64, ttl *int64) {
	label := "继承"
	if ttl != nil {
		label = fmt.Sprintf("%d 秒", *ttl)
	}
	fmt.Fprintf(report, "    记录 ID %d · TTL %s\n", id, label)
}

func recordValue(row dns.Record) (value, kind string) {
	switch item := row.Details.(type) {
	case *dns.GenericDetails:
		return consoleText(item.RData), item.RecordType
	case *dns.TXTDetails:
		return strconv.QuoteToGraphic(item.Text), "TXT"
	case *dns.AliasDetails:
		return recordTarget(item.LinkedRecord), "CNAME"
	case *dns.MXDetails:
		return fmt.Sprintf("%d %s", item.Priority, recordTarget(item.LinkedRecord)), "MX"
	case *dns.SRVDetails:
		return fmt.Sprintf("%d %d %d %s", item.Priority, item.Weight, item.Port, recordTarget(item.LinkedRecord)), "SRV"
	case *dns.HostDetails:
		return recordAddresses(item.Addresses), "Host"
	default:
		return "", consoleText(row.Type)
	}
}

func recordAddresses(addresses []dns.Address) string {
	if len(addresses) == 0 {
		return ""
	}
	values := make([]string, 0, len(addresses))
	for _, item := range addresses {
		if item.Address.IsValid() {
			values = append(values, item.Address.String())
		}
	}
	return strings.Join(values, "、")
}

func recordTarget(target dns.RecordTarget) string {
	if target.AbsoluteName != "" {
		return consoleText(target.AbsoluteName)
	}
	if target.ID > 0 {
		return fmt.Sprintf("记录 ID %d", target.ID)
	}
	return "目标未知"
}

func consoleText(text string) string {
	quoted := strconv.QuoteToGraphic(text)
	return quoted[1 : len(quoted)-1]
}
