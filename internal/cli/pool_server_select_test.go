package cli

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/gatework/bam/deployment"
)

func TestSelectPoolServerFromInventory(t *testing.T) {
	iface := deployment.Interface{ID: 12, Type: "NetworkInterface", Name: "ha.lab.test", ManagementAddress: netip.MustParseAddr("192.0.2.10"),
		ServicesIPv4Address: netip.MustParseAddr("192.0.2.11"), ServicesIPv6Address: netip.MustParseAddr("2001:db8::11")}
	published := deployment.Interface{ID: 13, Type: "PublishedInterface", Name: "public.lab.test", PrimaryAddress: netip.MustParseAddr("203.0.113.1")}
	cluster := bddsDevice{Server: deployment.Server{ID: 10, Name: "ha", Type: "HAServer"}}
	cluster.Embedded.Interfaces = []deployment.Interface{iface, published}
	member := bddsDevice{Server: deployment.Server{ID: 14, Name: "node-a", Type: "Server"}}
	member.Embedded.Interfaces = []deployment.Interface{{ID: 15, Type: "NetworkInterface", Name: "node-a.lab.test",
		ManagementAddress: netip.MustParseAddr("192.0.2.14"), ServicesIPv4Address: iface.ServicesIPv4Address}}
	cluster.Embedded.Members = []bddsDevice{member}

	newRole := func(raw string, devices []bddsDevice) (deployment.Server, deployment.Interface, error) {
		device, err := choosePoolServer(raw, devices)
		if err != nil {
			return deployment.Server{}, deployment.Interface{}, err
		}
		entry, err := device.roleInterface()
		return device.Server, entry, err
	}
	for _, selector := range []string{"10", " HA ", "HA.LAB.TEST.", "192.0.2.10", "::ffff:192.0.2.11", "2001:0db8::0011"} {
		server, entry, err := newRole(selector, []bddsDevice{cluster})
		if err != nil || server.ID != cluster.ID || entry.ID != iface.ID {
			t.Errorf("selector %q got %d/%d, err %v", selector, server.ID, entry.ID, err)
		}
	}

	other := cluster
	other.Server = deployment.Server{ID: 20, Name: "ha", Type: "Server"}
	other.Embedded.Members = nil
	extra := iface
	extra.ID, extra.Name, extra.ManagementAddress = 22, "second.lab.test", netip.MustParseAddr("192.0.2.22")
	multi := cluster
	multi.Embedded.Interfaces = []deployment.Interface{iface, extra}
	for _, selector := range []string{"second.lab.test", "192.0.2.22"} {
		_, entry, err := newRole(selector, []bddsDevice{multi})
		if err != nil || entry.ID != extra.ID {
			t.Errorf("interface selector %q got %d, err %v", selector, entry.ID, err)
		}
	}
	for _, tc := range []struct {
		raw     string
		devices []bddsDevice
		want    string
	}{
		{"not-in-inventory", []bddsDevice{cluster}, "bam bdds"},
		{"12", []bddsDevice{cluster}, "服务器 ID"},
		{"node-a", []bddsDevice{cluster}, "ha（服务器 ID 10）"},
		{"14", []bddsDevice{cluster}, "xHA"},
		{"192.0.2.14", []bddsDevice{cluster}, "xHA"},
		{"public.lab.test", []bddsDevice{cluster}, "bam bdds"},
		{"203.0.113.1", []bddsDevice{cluster}, "bam bdds"},
		{"ha", []bddsDevice{cluster, other}, "多台"},
		{"192.0.2.10", []bddsDevice{cluster, other}, "多台"},
		{"10", []bddsDevice{multi}, "多个"},
		{"192.0.2.11", []bddsDevice{multi}, "多个"},
		{"ha", []bddsDevice{{Server: cluster.Server}}, "网络接口"},
		{"0.0.0.0", []bddsDevice{cluster}, "IP"},
		{"0", []bddsDevice{cluster}, "ID"},
		{"", []bddsDevice{cluster}, "--server"},
	} {
		server, entry, err := newRole(tc.raw, tc.devices)
		if err == nil || !strings.Contains(err.Error(), tc.want) || entry.ID != 0 {
			t.Errorf("selector %q expected %q, got %d/%d, err %v", tc.raw, tc.want, server.ID, entry.ID, err)
		}
	}
}
