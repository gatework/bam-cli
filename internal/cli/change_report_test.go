package cli

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/deployment"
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

func BenchmarkDeploymentTargetInventory(b *testing.B) {
	const count = 1024
	interfaces := make([]deployment.Interface, 0, 2*count)
	servers := make([]deployment.Server, count)
	for i := range servers {
		id := int64(i + 1)
		servers[i].ID = id
		entry := deployment.Interface{Server: bam.Reference{ID: id}, ManagementAddress: netip.AddrFrom4([4]byte{10, 1, byte(i >> 8), byte(i)})}
		interfaces = append(interfaces, entry, entry)
	}
	for b.Loop() {
		addresses := managementAddresses(interfaces, len(servers))
		for _, server := range servers {
			if targetForServer(server, addresses[server.ID]).ServerIP == "" {
				b.Fatal("missing management address")
			}
		}
	}
}

func TestDeploymentManagementAddressConsensus(t *testing.T) {
	var entries []deployment.Interface
	for i, addrs := range [][]string{{"192.0.2.10", "::ffff:192.0.2.10"}, {"::", "192.0.2.20", "192.0.2.21", "192.0.2.20"}, {"0.0.0.0", "::"}} {
		for _, raw := range addrs {
			entries = append(entries, deployment.Interface{Server: bam.Reference{ID: int64(i + 1)}, ManagementAddress: netip.MustParseAddr(raw)})
		}
	}
	addresses := managementAddresses(entries, 3)
	if addresses[1].String() != "192.0.2.10" || addresses[2].IsValid() || addresses[3].IsValid() {
		t.Fatalf("unexpected addresses: %v", addresses)
	}
}
