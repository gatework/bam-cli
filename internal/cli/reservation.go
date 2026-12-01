package cli

import (
	"context"
	"errors"
	"net/netip"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dhcp"
	"github.com/gatework/bam/ipam"
)

type reservationInput struct{ network, mac, name string }

func reservations(o *options) *cobra.Command {
	root := &cobra.Command{Use: "reservation", Short: "管理 DHCPv4 固定地址绑定"}
	var input reservationInput
	for _, action := range []string{"list", "get", "add", "update", "delete", "fix"} {
		use, argc := action+" <ip>", 1
		if action == "list" {
			use, argc = action, 0
		}
		cmd := command(use, "查询或变更 DHCP 固定地址", argc, o.operation(func(cmd *cobra.Command, args []string, api *session) error {
			return o.reservationAction(cmd, api, action, args, input)
		}))
		switch action {
		case "list":
			cmd.Flags().StringVar(&input.network, "network", "", "所属网段的 CIDR")
			_ = cmd.MarkFlagRequired("network")
		case "add", "update":
			cmd.Flags().StringVar(&input.mac, "mac", "", "48 位 MAC 地址")
			cmd.Flags().StringVar(&input.name, "name", "", "固定地址绑定名称")
			if action == "add" {
				_ = cmd.MarkFlagRequired("mac")
			} else {
				cmd.MarkFlagsOneRequired("name", "mac")
			}
			o.writeFlags(cmd)
		case "delete", "fix":
			o.writeFlags(cmd)
		}
		root.AddCommand(cmd)
	}
	return root
}

func ipAssignCommand(o *options) *cobra.Command {
	cmd := &cobra.Command{Use: "ip-assign <IP地址> [MAC]", Short: "固化地址绑定，默认使用当前 MAC"}
	cmd.Args = func(_ *cobra.Command, args []string) error {
		if len(args) < 1 || len(args) > 2 {
			return invalid("请指定 IPv4 地址，可在其后指定 MAC 地址")
		}
		if _, err := ipv4(args[0]); err != nil {
			return err
		}
		if len(args) == 2 {
			_, err := parseMAC(args[1])
			return err
		}
		return nil
	}
	cmd.RunE = o.operation(func(cmd *cobra.Command, args []string, api *session) error {
		if len(args) == 1 {
			return o.reservationAction(cmd, api, "fix", args, reservationInput{})
		}
		return o.reservationAction(cmd, api, "add", args, reservationInput{mac: args[1]})
	})
	cmd.Flags().BoolVar(&o.detail, "detail", false, "已有绑定时显示网段利用率和租约详情")
	cmd.Example = helpExamples(
		helpExample{"bam ip-assign 192.0.2.20", "固化当前 MAC"},
		helpExample{"bam ip-assign 192.0.2.21 02:00:00:00:00:21", "为指定 MAC 绑定地址"},
	)
	o.writeFlags(cmd)
	return cmd
}

func parseMAC(raw string) (ipam.MAC, error) {
	if len(raw) == 12 {
		var parts []string
		for i := 0; i < len(raw); i += 2 {
			parts = append(parts, raw[i:i+2])
		}
		raw = strings.Join(parts, ":")
	}
	mac, err := ipam.ParseMAC(raw)
	if err != nil {
		return mac, usageError{err}
	}
	return mac, nil
}

func (o *options) reservationAction(cmd *cobra.Command, api *session, action string, args []string, input reservationInput) error {
	ctx := cmd.Context()
	client := dhcp.New(api.client)
	if action == "list" {
		p, err := prefix4(input.network)
		if err != nil {
			return err
		}
		network, err := api.networkByCIDR(ctx, p)
		if err != nil {
			return err
		}
		values, err := collect(client.Reservations(network.ID).All(ctx, bam.ListOptions{}))
		if err != nil {
			return err
		}
		return emit(cmd, o, values)
	}
	ip, err := ipv4(args[0])
	if err != nil {
		return err
	}
	network, err := api.networkByIP(ctx, ip)
	if err != nil {
		return err
	}
	reservations := client.Reservations(network.ID)
	if action == "add" {
		return o.addReservation(cmd, api, reservations, network, ip, input)
	}
	if action == "fix" {
		return o.fixReservation(cmd, api, network, ip)
	}
	item, err := reservations.FindByIP(ctx, ip)
	if err != nil {
		return err
	}
	if item.Address != ip || item.ID <= 0 || item.Configuration.ID != api.settings.BAM.ConfigurationID {
		return errors.New("固定地址绑定不属于选定网段")
	}
	return o.existingReservation(cmd, api, reservations, item, networkScope(network), action, input)
}

func (o *options) existingReservation(cmd *cobra.Command, api *session, reservations dhcp.Reservations, item ipam.Address, scope dhcpScope, action string, input reservationInput) error {
	switch action {
	case "get":
		return emit(cmd, o, item)
	case "delete":
		return o.applyDHCP(cmd, api, scope, deleteStep("delete_reservation", item.ID, func(ctx context.Context) error {
			return reservations.Delete(ctx, item.ID, o.writeOptions()...)
		}))
	default:
		changes := dhcp.ReservationChanges{Name: changed(cmd, "name", input.name)}
		if cmd.Flags().Changed("mac") {
			mac, err := parseMAC(input.mac)
			if err != nil {
				return err
			}
			changes.MAC = bam.Set(ipam.MACReference{Address: mac})
		}
		return o.applyDHCP(cmd, api, scope, step{Action: "update_reservation", ObjectID: item.ID, apply: func(ctx context.Context) (any, error) {
			return reservations.Update(ctx, item.ID, changes, o.writeOptions()...)
		}})
	}
}

func reserveAddress(network ipam.Network, ip netip.Addr) error {
	prefix, err := netip.ParsePrefix(network.Range)
	if err != nil || !usable(prefix, ip) || network.Gateway != nil && *network.Gateway == ip {
		return invalid("请选择网段内的可用地址，并避开网关")
	}
	return nil
}

func (o *options) addReservation(cmd *cobra.Command, api *session, reservations dhcp.Reservations, network ipam.Network, ip netip.Addr, input reservationInput) error {
	if err := reserveAddress(network, ip); err != nil {
		return err
	}
	mac, err := parseMAC(input.mac)
	if err != nil {
		return err
	}
	current, err := api.address(cmd.Context(), ip)
	if err != nil && !errors.Is(err, bam.ErrNotFound) {
		return err
	}
	if err == nil {
		if current.State == ipam.StateDHCPReserved {
			if current.MACAddress == nil || current.MACAddress.Address != mac {
				return errors.Join(o.showExistingBinding(cmd, network, current, "conflict"), invalid("该 IP 已有固定绑定，请核对当前 MAC"))
			}
			if cmd.Flags().Changed("name") && input.name != current.Name {
				return errors.New("此地址已有相同 MAC 的绑定，但名称不同，请用 dhcp reservation update 修改")
			}
			return o.existingFixedBinding(cmd, api, network, current)
		}
		if current.MACAddress != nil && current.MACAddress.Address == mac &&
			(current.State == ipam.StateDHCPAllocated || current.State == ipam.StateDHCPLeased) {
			return o.planFixedBinding(cmd, api, networkScope(network), current, mac)
		}
		if current.State != ipam.StateUnassigned && current.State != ipam.StateDHCPFree {
			return errors.New("地址已分配。固化当前 MAC 时请省略 ip-assign 的 MAC 参数")
		}
	}
	spec := dhcp.ReservationSpec{Name: input.name, Address: ip, MAC: ipam.MACReference{Address: mac}}
	return o.applyDHCP(cmd, api, networkScope(network), step{Action: "create_reservation", Detail: ip, apply: func(ctx context.Context) (any, error) {
		return reservations.Create(ctx, spec, o.writeOptions()...)
	}})
}

func (o *options) fixReservation(cmd *cobra.Command, api *session, network ipam.Network, ip netip.Addr) error {
	if err := reserveAddress(network, ip); err != nil {
		return err
	}
	item, err := api.address(cmd.Context(), ip)
	if err != nil {
		return err
	}
	if item.State == ipam.StateDHCPReserved {
		return o.existingFixedBinding(cmd, api, network, item)
	}
	if item.MACAddress == nil || !item.MACAddress.Address.IsValid() {
		return errors.New("BAM 未记录该地址的有效 MAC")
	}
	switch item.State { //nolint:exhaustive // Only these source states can be converted.
	case ipam.StateDHCPAllocated, ipam.StateDHCPLeased, ipam.StateStatic, ipam.StateReserved:
	default:
		return errors.New("当前地址状态无法转换为固定地址绑定")
	}
	return o.planFixedBinding(cmd, api, networkScope(network), item, item.MACAddress.Address)
}

func (o *options) existingFixedBinding(cmd *cobra.Command, api *session, network ipam.Network, address ipam.Address) error {
	if o.deploy {
		return o.applyDHCP(cmd, api, networkScope(network))
	}
	return o.showExistingBinding(cmd, network, address, "unchanged")
}

func (o *options) showExistingBinding(cmd *cobra.Command, network ipam.Network, address ipam.Address, state string) error {
	return emit(cmd, o, changeResult{
		State: state, Binding: &addressLookup{Address: &address, Network: network, IP: address.Address, Detail: o.detail},
	})
}

func (o *options) planFixedBinding(cmd *cobra.Command, api *session, scope dhcpScope, item ipam.Address, mac ipam.MAC) error {
	ip := item.Address
	changes := ipam.AddressChanges{State: bam.Set(ipam.StateDHCPReserved), MACAddress: bam.Set(ipam.MACReference{Address: mac})}
	return o.applyDHCP(cmd, api, scope, step{Action: "fix_reservation", ObjectID: item.ID, Detail: ip, apply: func(ctx context.Context) (any, error) {
		result, err := ipam.New(api.client).GlobalAddresses().Update(ctx, item.ID, changes, o.writeOptions()...)
		if err == nil && (result.ID != item.ID || result.Address != ip || result.State != ipam.StateDHCPReserved || result.MACAddress == nil || result.MACAddress.Address != mac) {
			err = errors.New("BAM 返回的地址 ID、MAC 或固定绑定状态与预期不符")
		}
		return result, err
	}})
}
