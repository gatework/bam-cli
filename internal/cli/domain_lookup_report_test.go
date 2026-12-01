package cli

import (
	"net/netip"
	"strings"
	"testing"
)

func TestDefaultDomainReportPrefersDirectConfiguration(t *testing.T) {
	t.Parallel()
	rows := []domainLookup{
		{Name: "app.example.test", ViewID: 10, Kind: "本地记录", Records: []domainRecord{{Kind: "A", Value: "192.0.2.10"}}},
		{Name: "app.example.test", ViewID: 11, Kind: "自定义转发", Zone: "example.test", Forwarders: []netip.Addr{netip.MustParseAddr("192.0.2.53")}},
		{Name: "app.example.test", ViewID: 12, Kind: "无直接记录 · 继承转发选项", Zone: "example.test",
			ForwardingOptions: []forwardingOption{{Source: forwardingScope{Kind: "views", ID: 12}}}},
	}
	var report strings.Builder
	opts := options{}
	opts.appendDomainViews(&report, rows)
	if !strings.Contains(report.String(), "192.0.2.10") || strings.Contains(report.String(), "ID 11") || strings.Contains(report.String(), "ID 12") {
		t.Fatalf("unexpected default output:\n%s", &report)
	}
	report.Reset()
	opts.detail = true
	opts.appendDomainViews(&report, rows)
	if !strings.Contains(report.String(), "ID 11") || !strings.Contains(report.String(), "ID 12") {
		t.Fatalf("missing inherited detail:\n%s", &report)
	}
	report.Reset()
	opts = options{}
	opts.appendDomainViews(&report, rows[1:])
	if !strings.Contains(report.String(), "192.0.2.53") {
		t.Fatalf("missing fallback for a domain without direct configuration:\n%s", &report)
	}
}
