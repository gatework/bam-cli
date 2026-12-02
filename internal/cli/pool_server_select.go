package cli

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/gatework/bam"
	"github.com/gatework/bam/deployment"
)

func (api *session) selectPoolServer(ctx context.Context, raw string) (poolServerChoice, error) {
	devices, err := api.bddsInventory(ctx, true)
	if err != nil {
		return poolServerChoice{}, err
	}
	return choosePoolServer(raw, devices)
}

type poolServerSelector struct {
	name    string
	address netip.Addr
	id      int64
}

type poolServerChoice struct {
	bddsDevice
	selector poolServerSelector
}

func parsePoolServerSelector(value string) (poolServerSelector, error) {
	raw := strings.TrimSpace(value)
	if raw == "" || raw == "." {
		return poolServerSelector{}, invalid("--server 需要 BDDS 名称、管理或服务 IP、或 BAM 服务器 ID")
	}
	if address, err := netip.ParseAddr(raw); err == nil {
		address = address.Unmap()
		if address.IsUnspecified() || address.Zone() != "" {
			return poolServerSelector{}, invalid("--server 需要清单中明确的管理或服务 IP")
		}
		return poolServerSelector{address: address}, nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err == nil && id > 0 {
		return poolServerSelector{id: id}, nil
	}
	if err == nil || errors.Is(err, strconv.ErrRange) {
		return poolServerSelector{}, invalid("--server 的 BAM 服务器 ID 必须是正整数")
	}
	return poolServerSelector{name: raw}, nil
}

func (s poolServerSelector) matchesInterface(iface deployment.Interface) bool {
	if iface.Type != "NetworkInterface" {
		return false
	}
	if s.address.IsValid() {
		return s.address == iface.ManagementAddress.Unmap() || s.address == iface.ServicesIPv4Address.Unmap() ||
			s.address == iface.ServicesIPv6Address.Unmap()
	}
	return s.name != "" && sameName(s.name, iface.Name)
}

func (s poolServerSelector) matches(device bddsDevice) bool {
	if s.id > 0 {
		return device.ID == s.id
	}
	return s.name != "" && sameName(s.name, device.Name) || slices.ContainsFunc(device.Embedded.Interfaces, s.matchesInterface)
}

func choosePoolServer(raw string, devices []bddsDevice) (poolServerChoice, error) {
	s, err := parsePoolServerSelector(raw)
	if err != nil {
		return poolServerChoice{}, err
	}
	selected, err := identify(devices, func(device bddsDevice) bool {
		return s.matches(device) || slices.ContainsFunc(device.Embedded.Members, s.matches)
	})
	if errors.Is(err, bam.ErrAmbiguous) {
		return poolServerChoice{}, fmt.Errorf("%s 匹配多台 BDDS，请从 bam bdds 选用唯一的服务器 ID", consoleText(raw))
	}
	if err != nil {
		return poolServerChoice{}, fmt.Errorf("未找到 BDDS %s，请用 bam bdds 查看可选的名称、管理或服务 IP 和服务器 ID", consoleText(raw))
	}
	if !s.matches(selected) {
		return poolServerChoice{}, fmt.Errorf("%s 是 xHA 物理成员，请使用逻辑服务器 %s（服务器 ID %d）",
			consoleText(raw), consoleText(selected.Name), selected.ID)
	}
	return poolServerChoice{bddsDevice: selected, selector: s}, nil
}

// A name or server ID can reuse an assigned interface on a multihomed BDDS.
// A specific interface address or FQDN must agree with the effective role.
func (device poolServerChoice) matchesAssignedInterface(assigned []deployment.Interface) bool {
	if device.selectedByServer() {
		return true
	}
	iface, err := device.roleInterface()
	return err == nil && slices.ContainsFunc(assigned, func(active deployment.Interface) bool {
		return active.Server.ID == device.ID && active.ID == iface.ID && device.selector.matchesInterface(active)
	})
}

func (device poolServerChoice) selectedByServer() bool {
	return device.selector.id > 0 || device.selector.name != "" && sameName(device.selector.name, device.Name)
}

func (device poolServerChoice) currentInterface(ctx context.Context, api *session, id int64) (deployment.Interface, error) {
	iface, err := api.readInterfaceByID(ctx, id)
	if err != nil {
		return deployment.Interface{}, err
	}
	if iface.Type != "NetworkInterface" || iface.Server.ID != device.ID ||
		!device.selectedByServer() && !device.selector.matchesInterface(iface) {
		return deployment.Interface{}, fmt.Errorf("接口 ID %d 的归属、名称或地址与所选 BDDS %s 不符", id, consoleText(device.Name))
	}
	return iface, nil
}

func (device poolServerChoice) roleInterface() (deployment.Interface, error) {
	match := func(iface deployment.Interface) bool { return iface.Type == "NetworkInterface" }
	if slices.ContainsFunc(device.Embedded.Interfaces, device.selector.matchesInterface) {
		match = device.selector.matchesInterface
	}
	entry, err := identify(device.Embedded.Interfaces, match)
	if errors.Is(err, bam.ErrAmbiguous) {
		return deployment.Interface{}, fmt.Errorf("BDDS %s 匹配多个网络接口，请用 bam bdds --detail 查看，并指定接口唯一的管理或服务 IP", consoleText(device.Name))
	}
	if err != nil {
		return deployment.Interface{}, fmt.Errorf("BDDS %s 没有可分配 DHCP 角色的网络接口，请用 bam bdds --detail 核对", consoleText(device.Name))
	}
	return entry, nil
}
