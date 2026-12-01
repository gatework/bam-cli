package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gatework/bam/dhcp"
	"github.com/gatework/bam/ipam"
)

func writeAddressLookup(w io.Writer, row addressLookup) error {
	var report strings.Builder
	if row.Address == nil {
		fmt.Fprintf(&report, "%s · 未找到分配记录\n", row.IP)
	} else {
		appendAddress(&report, *row.Address)
	}
	fmt.Fprintf(&report, "  所属网段  %s\n", namedNetwork(row.Network))
	appendGateway(&report, row.Network)
	if row.Detail {
		appendUsage(&report, row.Network)
		if row.Address != nil && row.Address.LeaseDateTime != "" {
			fmt.Fprintf(&report, "  租约开始  %s\n", leaseTime(row.Address.LeaseDateTime))
		}
	}
	return writeReport(w, &report)
}

func writeAddresses(w io.Writer, rows []ipam.Address) error {
	var report strings.Builder
	if len(rows) == 0 {
		report.WriteString("未找到关联的 IP 地址。\n")
	}
	for _, row := range rows {
		appendAddress(&report, row)
	}
	return writeReport(w, &report)
}

func appendAddress(report *strings.Builder, address ipam.Address) {
	fmt.Fprintf(report, "%s · %s\n", address.Address, allocationLabel(address.State))
	if address.Name != "" {
		fmt.Fprintf(report, "  主机名    %s\n", address.Name)
	}
	if address.MACAddress != nil && address.MACAddress.Address.IsValid() {
		mac := strings.ReplaceAll(address.MACAddress.Address.String(), "-", ":")
		fmt.Fprintf(report, "  MAC 地址  %s\n", mac)
	}
	if expiry := address.LeaseExpirationDateTime; expiry != "" {
		fmt.Fprintf(report, "  租约到期  %s\n", leaseTime(expiry))
	}
}

func leaseTime(raw string) string {
	if instant, err := time.Parse(time.RFC3339, raw); err == nil {
		return instant.Local().Format("2006-01-02 15:04:05 (UTC-07:00)")
	}
	return raw
}

func allocationLabel(state ipam.State) string {
	switch state {
	case ipam.StateDHCPFree:
		return "DHCP 空闲（非当前绑定）"
	case ipam.StateUnassigned, ipam.StateDHCPUnassigned:
		return "未分配"
	case ipam.StateStatic:
		return "静态地址"
	case ipam.StateReserved:
		return "保留地址"
	case ipam.StateGateway:
		return "网关地址"
	case ipam.StateDHCPReserved:
		return "DHCP 固定绑定"
	case ipam.StateDHCPAllocated, ipam.StateDHCPLeased:
		return "DHCP 动态分配"
	case ipam.StateDHCPAbandoned:
		return "DHCP 已弃用"
	case ipam.StateDHCPExcluded:
		return "DHCP 排除地址"
	case ipam.StateRestricted:
		return "受限地址"
	case "":
		return "分配状态未知"
	default:
		return fmt.Sprintf("未知分配状态（%s）", state)
	}
}

func writeNetworks(w io.Writer, rows []ipam.Network) error {
	var report strings.Builder
	if len(rows) == 0 {
		report.WriteString("未找到 IPv4 网段。\n")
	}
	for _, row := range rows {
		fmt.Fprintln(&report, namedNetwork(row))
		appendGateway(&report, row)
		appendUsage(&report, row)
	}
	return writeReport(w, &report)
}

func appendUsage(report *strings.Builder, row ipam.Network) {
	assigned, hasAssigned := row.Usage["assigned"]
	total, hasTotal := row.Usage["total"]
	if hasAssigned && hasTotal {
		fmt.Fprintf(report, "  地址用量  已分配 %d / %d", assigned, total)
		if total > 0 {
			fmt.Fprintf(report, "（%.1f%%）", 100*float64(assigned)/float64(total))
		}
		report.WriteByte('\n')
	}
	if unassigned, ok := row.Usage["unassigned"]; ok {
		fmt.Fprintf(report, "  未分配    %d 个地址\n", unassigned)
	}
}

func namedNetwork(row ipam.Network) string {
	if row.Name != "" {
		return row.Range + " · " + row.Name
	}
	return row.Range
}

func appendGateway(report *strings.Builder, row ipam.Network) {
	if row.Gateway != nil && row.Gateway.IsValid() {
		fmt.Fprintf(report, "  网关      %s\n", row.Gateway)
	}
}

func writeRanges(w io.Writer, rows []dhcp.Range) error {
	var report strings.Builder
	if len(rows) == 0 {
		report.WriteString("该网段未配置 DHCP 地址池。\n")
	}
	for _, row := range rows {
		fmt.Fprintf(&report, "%s · 地址池 ID %d", row.Range, row.ID)
		if row.Name != "" {
			fmt.Fprintf(&report, " · %s", row.Name)
		}
		report.WriteByte('\n')
		if len(row.ExclusionRanges) > 0 {
			fmt.Fprintf(&report, "  排除范围  %s\n", strings.Join(row.ExclusionRanges, "、"))
		}
	}
	return writeReport(w, &report)
}
