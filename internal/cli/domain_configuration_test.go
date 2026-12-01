package cli

import (
	"net/netip"
	"testing"
)

func TestClassifyForwardingUsesConfiguredAddresses(t *testing.T) {
	t.Parallel()
	domestic := netip.MustParseAddr("223.5.5.5")
	international := netip.MustParseAddr("8.8.8.8")
	groups := map[string][]netip.Addr{"local": {domestic}, "global": {international}}
	for _, test := range []struct {
		label string
		addrs []netip.Addr
	}{
		{"国内转发", []netip.Addr{domestic}},
		{"国际转发", []netip.Addr{international}},
		{"混合转发", []netip.Addr{domestic, international}},
		{"自定义转发", []netip.Addr{domestic, netip.MustParseAddr("192.0.2.10")}},
	} {
		t.Run(test.label, func(t *testing.T) {
			t.Parallel()
			if got := classifyForwarderAddresses(groups, test.addrs); got != test.label {
				t.Fatalf("分组 %q，期望 %q", got, test.label)
			}
		})
	}
}
