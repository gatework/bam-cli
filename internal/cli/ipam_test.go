package cli

import (
	"net/netip"
	"testing"

	"github.com/gatework/bam/dhcp"
)

func TestRubyRangeBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ cidr, block, last string }{
		{"192.0.2.0/24", "192.0.0.0/16", "192.0.2.200"},
		{"192.0.2.0/26", "192.0.2.0/24", "192.0.2.8"},
		{"192.0.2.0/27", "192.0.2.0/24", ""},
	} {
		t.Run(tc.cidr, func(t *testing.T) {
			t.Parallel()
			prefix := netip.MustParsePrefix(tc.cidr)
			block, err := legacyBlock(prefix)
			if err != nil || block.String() != tc.block {
				t.Fatalf("block %s, error %v", block, err)
			}
			span, err := (rangeInput{}).interval(prefix, nil)
			if tc.last == "" {
				if err == nil {
					t.Fatalf("accepted %s", span)
				}
				return
			}
			if err != nil || span.Start.String() != "192.0.2.1" || span.End.String() != tc.last {
				t.Fatalf("span %s, error %v", span, err)
			}
			if _, err := checkOverlap([]dhcp.Range{{ID: 1, Range: "192.0.2.3-192.0.2.9"}}, span, 0); err == nil {
				t.Fatal("overlap not rejected")
			}
		})
	}
}

func TestDefaultPoolSkipsConsecutiveRouterAddresses(t *testing.T) {
	t.Parallel()
	prefix := netip.MustParsePrefix("192.0.2.0/24")
	router := func(octet byte) netip.Addr { return netip.AddrFrom4([4]byte{192, 0, 2, octet}) }
	gateways := []netip.Addr{router(2), router(199), router(1), router(200)}
	span, add, err := poolInterval(prefix, rangeInput{}, nil, gateways)
	if err != nil || !add || span.Start != router(3) || span.End != router(198) {
		t.Fatalf("default span %v, add %t, err %v", span, add, err)
	}
}
