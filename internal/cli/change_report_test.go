package cli

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/gatework/bam/ipam"
)

func TestDeployStatusCommandUsesInvocationAndConfiguration(t *testing.T) {
	for _, tc := range []struct{ bin, config, want string }{
		{"./bam", "", "./bam deploy status 42"},
		{"bam", "prod.yml", "bam deploy status 42 --config prod.yml"},
		{"/My Tools/bam", "it's prod.yml", `'/My Tools/bam' deploy status 42 --config 'it'\''s prod.yml'`},
		{"bam", "bad\npath", ""},
	} {
		if got := deployStatusCommand(tc.bin, tc.config, 42); got != tc.want {
			t.Errorf("status command for %q, %q = %q, want %q", tc.bin, tc.config, got, tc.want)
		}
	}
}

func TestFixedBindingReport(t *testing.T) {
	t.Parallel()
	mac, err := ipam.ParseMAC("02:00:00:00:00:20")
	if err != nil {
		t.Fatal(err)
	}
	result := changeResult{
		State: "submitted",
		Steps: []step{{Action: "fix_reservation", State: "complete", Result: ipam.Address{
			Address: netip.MustParseAddr("192.0.2.20"), State: ipam.StateDHCPReserved,
			MACAddress: &ipam.MACAddress{Address: mac},
		}}},
		Deployments: []deploymentResult{{ServerID: 200, TaskID: 42, State: "RUNNING"}},
	}
	var out strings.Builder
	if err := writeChangeReport(&out, result); err != nil {
		t.Fatal(err)
	}
	if want := "192.0.2.20 已固化 · MAC 02:00:00:00:00:20\nDHCP 部署执行中 · 任务 42\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
	out.Reset()
	result.State = "partial"
	result.Deployments[0].State = "FAILED"
	result.Deployments[0].Message = "DHCP - Role is not defined"
	if err := writeChangeReport(&out, result); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "192.0.2.20 已固化") || !strings.Contains(out.String(), "BAM 目标 ID 200") ||
		!strings.Contains(out.String(), "任务 42") || !strings.Contains(out.String(), "DHCP - Role is not defined") {
		t.Fatalf("missing deployment failure details: %s", &out)
	}
}
