package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam/deployment"
	"github.com/gatework/netops/v2/term"
)

// bddsDevice follows BAM's embedded server and interface relationships.
type bddsDevice struct {
	deployment.Server
	Embedded struct {
		Interfaces []deployment.Interface `json:"interfaces"`
		Members    []bddsDevice           `json:"servers"`
	} `json:"_embedded"`
}

func bddsCommand(o *options) *cobra.Command {
	cmd := command("bdds", "列出当前 BAM 配置的 BDDS 服务器、地址和接口 ID", 0, o.operation(func(cmd *cobra.Command, _ []string, api *session) error {
		devices, err := api.bddsInventory(cmd.Context(), o.detail)
		if err != nil {
			return err
		}
		rows := make([]bddsServerRow, 0, len(devices))
		for i := range devices {
			rows = append(rows, devices[i].report(o.detail))
		}
		return emit(cmd, o, rows)
	}))
	cmd.Flags().BoolVar(&o.detail, "detail", false, "显示接口名称和 xHA 物理成员")
	cmd.Example = helpExamples(
		helpExample{"bam bdds", "查看 BDDS 服务器及其接口地址"},
		helpExample{"bam bdds --detail", "查看接口名称和各 xHA 的物理成员"},
		helpExample{"bam bdds --json --quiet", "以 JSON 数组输出设备清单"},
	)
	return cmd
}

func (api *session) bddsInventory(ctx context.Context, detail bool) ([]bddsDevice, error) {
	return api.serverInventory(ctx, detail, false)
}

func (api *session) serverInventory(ctx context.Context, detail, requireBDDS bool) ([]bddsDevice, error) {
	configurationID := api.settings.BAM.ConfigurationID
	servers := bam.ChildCollection[bddsDevice](api.client, "configurations", configurationID, "servers")
	fields := []string{"id", "type", "name", "profile", "configuration.id", "embed(interfaces)", "_embedded.interfaces"}
	if detail {
		fields = append(fields, "embed(servers.interfaces)", "_embedded.servers.id", "_embedded.servers.type",
			"_embedded.servers.name", "_embedded.servers.configuration.id", "_embedded.servers._embedded.interfaces")
	}
	var devices []bddsDevice
	interfaceOwners := make(map[int64]int64)
	for device, err := range servers.All(ctx, bam.ListOptions{Fields: fields}) {
		if err != nil {
			return nil, err
		}
		if !isBDDS(device.Server) {
			if requireBDDS {
				return nil, fmt.Errorf("BAM configuration contains an unclassified server %d", device.ID)
			}
			continue
		}
		if err := device.checkInterfaces(configurationID, interfaceOwners); err != nil {
			return nil, err
		}
		if detail && device.Type == "HAServer" {
			if err := device.checkMembers(configurationID, interfaceOwners); err != nil {
				return nil, err
			}
		} else {
			device.Embedded.Members = nil
		}
		devices = append(devices, device)
	}
	slices.SortFunc(devices, compareBDDS)
	return devices, nil
}

func isBDDS(server deployment.Server) bool {
	if server.Type != "Server" && server.Type != "HAServer" {
		return false
	}
	switch server.Profile {
	case "BLUECAT_ENTERPRISE", "BLUECAT_CORE", "BLUECAT_BRANCH_H", "BLUECAT_BRANCH_L", "LEGACY":
		return true
	default:
		return strings.HasPrefix(server.Profile, "DNS_DHCP_") || strings.HasPrefix(server.Profile, "ADONIS_")
	}
}

func compareBDDS(a, b bddsDevice) int {
	return cmp.Or(strings.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
}

func (d *bddsDevice) checkInterfaces(configurationID int64, owners map[int64]int64) error {
	if d.ID <= 0 || d.Configuration.ID != configurationID {
		return fmt.Errorf("无法确认 BDDS 服务器 ID %d 属于当前 BAM 配置 %d", d.ID, configurationID)
	}
	for _, iface := range d.Embedded.Interfaces {
		if iface.ID <= 0 || iface.Server.ID != d.ID || iface.Configuration.ID != 0 && iface.Configuration.ID != configurationID {
			return fmt.Errorf("无法确认接口 ID %d 属于当前配置的 BDDS 服务器 ID %d", iface.ID, d.ID)
		}
		if iface.Type != "NetworkInterface" && iface.Type != "PublishedInterface" {
			return fmt.Errorf("BDDS 接口 ID %d 的类型无法识别", iface.ID)
		}
		if owner, ok := owners[iface.ID]; ok && owner != d.ID {
			return fmt.Errorf("BDDS 接口 ID %d 同时出现在服务器 ID %d 和 %d 下", iface.ID, owner, d.ID)
		}
		owners[iface.ID] = d.ID
	}
	slices.SortFunc(d.Embedded.Interfaces, func(a, b deployment.Interface) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return nil
}

func (d *bddsDevice) checkMembers(configurationID int64, owners map[int64]int64) error {
	for i := range d.Embedded.Members {
		member := &d.Embedded.Members[i]
		if member.ID == d.ID || member.Type != "Server" {
			return fmt.Errorf("无法确认服务器 ID %d 是 xHA 服务器 ID %d 的物理成员", member.ID, d.ID)
		}
		if err := member.checkInterfaces(configurationID, owners); err != nil {
			return err
		}
		member.Embedded.Members = nil
	}
	slices.SortFunc(d.Embedded.Members, compareBDDS)
	return nil
}

type bddsServerRow struct {
	ServerID   int64              `json:"server_id"`
	Name       string             `json:"name"`
	Type       string             `json:"type"`
	Profile    string             `json:"profile,omitempty"`
	Interfaces []bddsInterfaceRow `json:"interfaces"`
	Members    []bddsServerRow    `json:"members,omitzero"`
}

type bddsInterfaceRow struct {
	InterfaceID  int64    `json:"interface_id"`
	Name         string   `json:"name,omitempty"`
	Type         string   `json:"type"`
	ManagementIP string   `json:"management_ip,omitempty"`
	ServiceIPs   []string `json:"service_ips,omitempty"`
	PublishedIPs []string `json:"published_ips,omitempty"`
}

func (d *bddsDevice) report(detail bool) bddsServerRow {
	row := bddsServerRow{ServerID: d.ID, Name: d.Name, Type: d.Type, Profile: d.Profile,
		Interfaces: make([]bddsInterfaceRow, 0, len(d.Embedded.Interfaces))}
	for _, iface := range d.Embedded.Interfaces {
		entry := bddsInterfaceRow{
			InterfaceID: iface.ID, Type: iface.Type, ManagementIP: bddsIP(iface.ManagementAddress),
			ServiceIPs:   bddsIPs(iface.ServicesIPv4Address, iface.ServicesIPv6Address),
			PublishedIPs: bddsIPs(iface.PrimaryAddress, iface.SecondaryAddress),
		}
		if detail {
			entry.Name = iface.Name
		}
		row.Interfaces = append(row.Interfaces, entry)
	}
	if detail && d.Type == "HAServer" {
		row.Members = make([]bddsServerRow, 0, len(d.Embedded.Members))
		for i := range d.Embedded.Members {
			row.Members = append(row.Members, d.Embedded.Members[i].report(detail))
		}
	}
	return row
}

func bddsIP(address netip.Addr) string {
	address = address.Unmap()
	if !address.IsValid() || address.IsUnspecified() {
		return ""
	}
	return address.String()
}

func bddsIPs(addresses ...netip.Addr) []string {
	var ips []string
	for _, address := range addresses {
		if ip := bddsIP(address); ip != "" && !slices.Contains(ips, ip) {
			ips = append(ips, ip)
		}
	}
	return ips
}

func writeBDDS(w io.Writer, rows []bddsServerRow, detail bool) error {
	if len(rows) == 0 {
		_, err := fmt.Fprintln(w, "当前 BAM 配置中未找到 BDDS 服务器。")
		return err
	}
	header := []string{"服务器名称", "类型", "管理 IP", "服务 / 发布 IP", "BAM 服务器 ID", "接口 ID"}
	if detail {
		header = append(header, "接口名称")
	}
	servers := term.NewTable(header...)
	members := term.NewTable("物理成员名称", "所属 xHA", "管理 IP", "服务 / 发布 IP", "成员服务器 ID", "接口 ID", "接口名称")
	for _, row := range rows {
		kind := "BDDS 单机"
		if row.Type == "HAServer" {
			kind = "xHA 逻辑服务器"
		}
		row.addInterfaces(servers, kind, detail)
		for _, member := range row.Members {
			member.addInterfaces(members, fmt.Sprintf("%s（ID %d）", row.Name, row.ServerID), true)
		}
	}
	if _, err := servers.Render(w, 0); err != nil || members.Len() == 0 {
		return err
	}
	if _, err := fmt.Fprintln(w, "\nxHA 物理成员（部署使用所属 xHA 的 BAM 服务器 ID）"); err != nil {
		return err
	}
	_, err := members.Render(w, 0)
	return err
}

func (r bddsServerRow) addInterfaces(table *term.Table, description string, detail bool) {
	interfaces := r.Interfaces
	if len(interfaces) == 0 {
		interfaces = []bddsInterfaceRow{{}}
	}
	for _, iface := range interfaces {
		var interfaceID string
		if iface.InterfaceID > 0 {
			interfaceID = strconv.FormatInt(iface.InterfaceID, 10)
		}
		ips := strings.Join(slices.Concat(iface.ServiceIPs, iface.PublishedIPs), "、")
		cells := []string{consoleText(r.Name), consoleText(description), iface.ManagementIP, ips, strconv.FormatInt(r.ServerID, 10), interfaceID}
		if detail {
			cells = append(cells, consoleText(iface.Name))
		}
		table.Add(cells...)
	}
}
