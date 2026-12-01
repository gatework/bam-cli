package cli

import (
	"strings"
	"testing"

	"github.com/gatework/bam/dns"
)

func TestRemovedContentIncludesNestedRecordsAcrossViews(t *testing.T) {
	child := zoneInspection{Zone: dns.Zone{AbsoluteName: "www.example.test"}, Records: []dns.Record{{AbsoluteName: "www.example.test", Details: &dns.GenericDetails{RecordType: "A", RData: "192.0.2.1"}}}}
	z := zoneInspection{Children: []zoneInspection{child}, Options: []dns.Option{{Name: "forwarding-policy"}}}
	var b strings.Builder
	appendRemovalImpact(&b, []zoneInspection{z, z, {}})
	for _, want := range []string{"将删除的子区域  www.example.test（2 个视图）", "将删除的本地记录  www.example.test A 192.0.2.1（2 个视图）", "将移除的原区域选项  转发策略（2 个视图）"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in %s", want, b.String())
		}
	}
}
