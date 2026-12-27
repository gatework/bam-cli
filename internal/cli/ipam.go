package cli

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"iter"
	"net/netip"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam/ipam"
	ncli "github.com/gatework/netops/v2/cli"
)

func ipv4(raw string) (netip.Addr, error) {
	addr, err := netip.ParseAddr(raw)
	if err != nil || !addr.Is4() {
		return netip.Addr{}, invalid("请输入有效的 IPv4 地址")
	}
	return addr, nil
}

func prefix4(raw string) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(raw)
	if err != nil || !prefix.Addr().Is4() || prefix != prefix.Masked() {
		return netip.Prefix{}, invalid("请输入标准 IPv4 网段 CIDR，主机位须为零")
	}
	return prefix, nil
}

func offset(ip netip.Addr, n int64) netip.Addr {
	bytes := ip.As4()
	value := int64(binary.BigEndian.Uint32(bytes[:])) + n
	if value < 0 || value > 0xffffffff {
		return netip.Addr{}
	}
	binary.BigEndian.PutUint32(bytes[:], uint32(value))
	return netip.AddrFrom4(bytes)
}

func lastIP(prefix netip.Prefix) netip.Addr {
	return offset(prefix.Addr(), (int64(1)<<(32-prefix.Bits()))-1)
}

func usable(prefix netip.Prefix, addr netip.Addr) bool {
	return prefix.Contains(addr) && addr != prefix.Addr() && addr != lastIP(prefix)
}

func (api *session) networkByIP(ctx context.Context, addr netip.Addr) (ipam.Network, error) {
	client := ipam.New(api.client)
	networks := client.NetworksContaining(ctx, api.settings.BAM.ConfigurationID, addr, bam.ListOptions{})
	return oneIPAMMatch(networks, func(n ipam.Network) bool {
		p, err := prefix4(n.Range)
		return err == nil && n.Type == "IPv4Network" && p.Contains(addr) && n.Configuration.ID == api.settings.BAM.ConfigurationID && n.ID > 0
	})
}

func (api *session) networkByCIDR(ctx context.Context, p netip.Prefix) (ipam.Network, error) {
	filters := bam.ListOptions{Where: bam.And(bam.MatchID("configuration.id", api.settings.BAM.ConfigurationID), bam.Match("range", p.String()), bam.Match("type", "IPv4Network"))}
	networks := ipam.New(api.client).GlobalNetworks().All(ctx, filters)
	return oneIPAMMatch(networks, func(n ipam.Network) bool {
		return n.Type == "IPv4Network" && n.Range == p.String() && n.Configuration.ID == api.settings.BAM.ConfigurationID && n.ID > 0
	})
}

// One match needs the whole collection. Two prove ambiguity immediately.
func oneIPAMMatch[T any](rows iter.Seq2[T, error], matches func(T) bool) (T, error) {
	var match, zero T
	var found bool
	for row, err := range rows {
		if err != nil {
			return zero, err
		}
		if !matches(row) {
			continue
		}
		if found {
			return zero, bam.ErrAmbiguous
		}
		match, found = row, true
	}
	if !found {
		return zero, bam.ErrNotFound
	}
	return match, nil
}

func ipamCommands(o *options) *cobra.Command {
	root := &cobra.Command{Use: "ipam", Short: "管理 IPv4 网段并查询地址分配"}
	root.AddCommand(networkCommands(o), addressCommands(o))
	return root
}

func addressCommands(o *options) *cobra.Command {
	root := &cobra.Command{Use: "address", Short: "查询 IP 地址和 MAC 绑定"}
	get := command("get <IPv4>", "查询指定 IPv4 地址", 1, o.registeredAddress)
	get.PreRunE = func(_ *cobra.Command, args []string) error {
		if _, err := ipv4(args[0]); err != nil {
			return ncli.WithIssue(err, "target", "invalid_value")
		}
		return nil
	}
	get.Flags().BoolVar(&o.detail, "detail", false, "联机查询 IPv4 时，在文本中显示网段利用率和租约详情")
	root.AddCommand(get)
	var mac string
	list := command("list", "列出指定 MAC 关联的 IP 地址", 0, o.operation(func(cmd *cobra.Command, _ []string, api *session) error {
		return o.getMACAddresses(cmd, api, mac)
	}))
	list.Flags().StringVar(&mac, "mac", "", "48 位 MAC 地址")
	_ = list.MarkFlagRequired("mac")
	root.AddCommand(list)
	return root
}

func ipCommand(o *options) *cobra.Command {
	cmd := command("ip <IPv4或MAC>", "按 IP 或 MAC 查询地址分配", 1, o.registeredAddress)
	cmd.Args = func(cmd *cobra.Command, args []string) error {
		if len(args) > 1 {
			return invalid("一次查询一个 IP 或 MAC。绑定 MAC 请用 bam ip-assign <IPv4> [MAC]")
		}
		return argsCount(1)(cmd, args)
	}
	cmd.Example = helpExamples(
		helpExample{"bam ip 192.0.2.20", "查询地址分配"},
		helpExample{"bam ip 02:00:00:00:00:20", "查询 MAC 关联的地址"},
		helpExample{"bam ip 192.0.2.20 --detail", "查看网段利用率和租约"},
	)
	cmd.Flags().BoolVar(&o.detail, "detail", false, "联机查询 IPv4 时，在文本中显示网段利用率和租约详情")
	return cmd
}

func (o *options) getMACAddresses(cmd *cobra.Command, api *session, raw string) error {
	mac, err := parseMAC(raw)
	if err != nil {
		return ncli.WithIssue(invalid("请输入有效的 IPv4 或 MAC 地址"), "target", "invalid_value")
	}
	items, err := api.addressesForMAC(cmd.Context(), mac)
	return emitCheckedRows(cmd, o, items, err)
}

func (api *session) addressesForMAC(ctx context.Context, mac ipam.MAC) ([]ipam.Address, error) {
	client := ipam.New(api.client)
	configuration := api.settings.BAM.ConfigurationID
	device, err := client.LookupMAC(ctx, configuration, mac)
	if errors.Is(err, bam.ErrNotFound) {
		return []ipam.Address{}, nil
	}
	if err != nil {
		return nil, err
	}
	if device.ID <= 0 || device.Type != "MACAddress" || device.Address != mac ||
		device.Configuration.ID != 0 && device.Configuration.ID != configuration {
		return nil, errors.New("返回的 MAC 资源与所查硬件地址或当前配置不符")
	}
	rows := client.AddressesForMAC(device.ID).All(ctx, bam.ListOptions{})
	return checkedRows(rows, func(a ipam.Address) (ipam.Address, error) {
		if a.ID <= 0 || a.Configuration.ID != 0 && a.Configuration.ID != configuration ||
			!(a.Type == "IPv4Address" && a.Address.Is4() || a.Type == "IPv6Address" && a.Address.Is6()) {
			return a, fmt.Errorf("MAC 关联地址 ID %d 的类型、地址或配置不符", a.ID)
		}
		// Historic leases may omit the current MAC, and links may carry
		// only an ID. Any supplied identity must agree with the parent.
		if link := a.MACAddress; link != nil && (link.ID != 0 && link.ID != device.ID ||
			link.Type != "" && link.Type != device.Type ||
			link.Configuration.ID != 0 && link.Configuration.ID != configuration ||
			link.Address.IsValid() && link.Address != mac) {
			return a, fmt.Errorf("地址 ID %d 的 MAC 关联与查询目标不符", a.ID)
		}
		return a, nil
	})
}

// A partial page is useful for diagnostics, but cannot be published as a complete lookup.
func checkedRows[T, R any](rows iter.Seq2[T, error], check func(T) (R, error)) ([]R, error) {
	items := []R{}
	for item, err := range rows {
		if err != nil {
			return items, err
		}
		result, err := check(item)
		if err != nil {
			return items, err
		}
		items = append(items, result)
	}
	return items, nil
}

func emitIPAMList[T, R any](cmd *cobra.Command, o *options, rows iter.Seq2[T, error], check func(T) (R, error)) error {
	items, err := checkedRows(rows, check)
	return emitCheckedRows(cmd, o, items, err)
}

func emitCheckedRows[T any](cmd *cobra.Command, o *options, items []T, err error) error {
	if err != nil && len(items) == 0 {
		return err
	}
	return errors.Join(emit(cmd, o, items), err)
}

type addressLookup struct {
	Address *ipam.Address `json:"address,omitempty"`
	Network ipam.Network  `json:"network"`
	IP      netip.Addr    `json:"-"`
	Detail  bool          `json:"-"`
}

func (api *session) lookupAddress(ctx context.Context, addr netip.Addr) (addressLookup, error) {
	network, err := api.networkByIP(ctx, addr)
	if err != nil {
		return addressLookup{}, err
	}
	a, err := api.address(ctx, addr)
	if err != nil && !errors.Is(err, bam.ErrNotFound) {
		return addressLookup{}, err
	}
	result := addressLookup{IP: addr, Network: network}
	if err == nil {
		result.Address = &a
	}
	return result, nil
}

func (api *session) address(ctx context.Context, addr netip.Addr) (ipam.Address, error) {
	a, err := ipam.New(api.client).LookupIP(ctx, api.settings.BAM.ConfigurationID, addr)
	if err == nil && (a.Type != "IPv4Address" || a.Address != addr || a.Configuration.ID != api.settings.BAM.ConfigurationID || a.ID <= 0) {
		err = errors.New("返回的地址不在所选作用域内")
	}
	return a, err
}

type networkInput struct {
	name, gateway string
	block         int64
}

func networkCommands(o *options) *cobra.Command {
	root := &cobra.Command{Use: "network", Short: "管理 IPv4 网段"}
	var input networkInput
	for _, action := range []string{"list", "get", "add", "update", "delete"} {
		use, argc := action+" <cidr>", 1
		if action == "list" {
			use, argc = action, 0
		}
		if action == "get" {
			use = action + " <cidr-or-ip>"
		}
		cmd := command(use, "查询或变更 IPv4 网段", argc, o.operation(func(cmd *cobra.Command, args []string, api *session) error {
			return o.networkAction(cmd, api, action, args, input)
		}))
		switch action {
		case "add", "update":
			cmd.Flags().StringVar(&input.name, "name", "", "网段名称")
			cmd.Flags().StringVar(&input.gateway, "gateway", "", "IPv4 网关地址")
			if action == "add" {
				cmd.Flags().Int64Var(&input.block, "block-id", 0, "上级地址块 ID")
			} else {
				cmd.MarkFlagsOneRequired("name", "gateway")
			}
			o.writeFlags(cmd)
		case "delete":
			o.writeFlags(cmd)
		}
		root.AddCommand(cmd)
	}
	return root
}

func (o *options) networkAction(cmd *cobra.Command, api *session, action string, args []string, input networkInput) error {
	ctx := cmd.Context()
	client := ipam.New(api.client)
	if action == "list" {
		configuration := api.settings.BAM.ConfigurationID
		filter := bam.And(bam.MatchID("configuration.id", configuration), bam.Match("type", "IPv4Network"))
		return emitIPAMList(cmd, o, client.GlobalNetworks().All(ctx, bam.ListOptions{Where: filter}), func(n ipam.Network) (ipam.Network, error) {
			if _, err := prefix4(n.Range); err != nil || n.Type != "IPv4Network" || n.ID <= 0 || n.Configuration.ID != configuration {
				return n, fmt.Errorf("网段 ID %d 的类型、范围或配置与查询不符", n.ID)
			}
			return n, nil
		})
	}
	if action == "get" && !strings.Contains(args[0], "/") {
		addr, err := ipv4(args[0])
		if err != nil {
			return err
		}
		network, err := api.networkByIP(ctx, addr)
		if err != nil {
			return err
		}
		return emit(cmd, o, network)
	}
	prefix, err := prefix4(args[0])
	if err != nil {
		return err
	}
	network, err := api.networkByCIDR(ctx, prefix)
	if action == "add" && errors.Is(err, bam.ErrNotFound) {
		plan, err := o.planNetwork(ctx, api, prefix, input)
		if err != nil {
			return err
		}
		return o.applyDHCP(cmd, api, plan.scope, plan.steps...)
	}
	if err != nil {
		return err
	}
	return o.existingNetwork(cmd, api, network, prefix, action, input)
}

func (o *options) existingNetwork(cmd *cobra.Command, api *session, network ipam.Network, prefix netip.Prefix, action string, input networkInput) error {
	switch action {
	case "get":
		return emit(cmd, o, network)
	case "add":
		return errors.New("网段已存在")
	case "delete":
		if slices.Contains(api.settings.IPAM.ProtectedNetworkIDs, network.ID) {
			return errors.New("该网段受保护，无法删除")
		}
		entry := deleteStep("delete_network", network.ID, network, func(ctx context.Context) error {
			return api.deleteNetwork(ctx, network, o.writeOptions()...)
		})
		entry.Detail = network
		return o.applyDHCP(cmd, api, networkScope(network), entry)
	default:
		if cmd.Flags().Changed("gateway") && input.gateway == "" {
			return invalid("请指定网关地址")
		}
		spec, err := input.spec(prefix)
		if err != nil {
			return err
		}
		changes := ipam.NetworkChanges{Name: changed(cmd, "name", input.name)}
		if spec.Gateway != nil && input.gateway != "" {
			if network.Gateway == nil || *network.Gateway != *spec.Gateway {
				ranges, err := api.networkRanges(cmd.Context(), network)
				if err != nil {
					return err
				}
				if err := verifyPoolGateway(cmd.Context(), api, network, *spec.Gateway, ranges); err != nil {
					return err
				}
			}
			changes.Gateway = bam.Set(*spec.Gateway)
		}
		return o.applyDHCP(cmd, api, networkScope(network), step{Action: "update_network", ObjectID: network.ID, Apply: func(ctx context.Context) (any, error) {
			return api.updateNetwork(ctx, network, changes, o.writeOptions()...)
		}})
	}
}

func (i networkInput) spec(prefix netip.Prefix) (ipam.NetworkSpec, error) {
	spec := ipam.NetworkSpec{Range: prefix, Name: i.name}
	gateway := lastIP(prefix).Prev()
	if i.gateway != "" {
		var err error
		gateway, err = ipv4(i.gateway)
		if err != nil {
			return spec, err
		}
		if !usable(prefix, gateway) {
			return spec, invalid("网关必须是此网段内的可用地址")
		}
	}
	if usable(prefix, gateway) {
		spec.Gateway = &gateway
	}
	return spec, nil
}

// Steps creating options or ranges share the network populated by the create step.
type networkPlan struct {
	network *ipam.Network
	scope   dhcpScope
	steps   []step
}

func existingNetworkPlan(network ipam.Network) networkPlan {
	return networkPlan{network: &network, scope: networkScope(network)}
}

func (o *options) planNetwork(ctx context.Context, api *session, prefix netip.Prefix, input networkInput) (networkPlan, error) {
	spec, err := input.spec(prefix)
	if err != nil {
		return networkPlan{}, err
	}
	client := ipam.New(api.client)
	block, steps, err := o.planBlock(ctx, api, client, prefix, input.block)
	if err != nil {
		return networkPlan{}, err
	}
	var network ipam.Network
	steps = append(steps, step{Action: "create_network", Detail: spec, Apply: func(ctx context.Context) (any, error) {
		result, err := api.createIPv4Network(ctx, block.ID, spec, o.writeOptions()...)
		if err == nil {
			network = result
		}
		return result, err
	}})
	return networkPlan{network: &network, steps: steps, scope: dhcpScope{cidr: prefix.String(), collection: "blocks", id: block.ID}}, nil
}

func legacyBlock(prefix netip.Prefix) (netip.Prefix, error) {
	if prefix.Bits() < 8 {
		return netip.Prefix{}, invalid("自动选择上级地址块要求 IPv4 前缀长度至少为 8")
	}
	bits := max(8, (prefix.Bits()-1)/8*8)
	return netip.PrefixFrom(prefix.Addr(), bits).Masked(), nil
}

func (o *options) planBlock(ctx context.Context, api *session, client *ipam.Client, prefix netip.Prefix, id int64) (*ipam.Block, []step, error) {
	configuration := api.settings.BAM.ConfigurationID
	if id != 0 {
		if id < 0 {
			return nil, nil, invalid("地址块 ID 必须是正整数")
		}
		block, err := client.GlobalBlocks().Get(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		if block.Type != "IPv4Block" || block.ID != id || block.Configuration.ID != configuration || !containsIPv4Range(block.Range, prefix.String()) {
			return nil, nil, errors.New("地址块不属于当前 Configuration，或未覆盖目标网段")
		}
		return &block, nil, nil
	}
	parent, err := legacyBlock(prefix)
	if err != nil {
		return nil, nil, err
	}
	listed := client.GlobalBlocks().All(ctx, bam.ListOptions{Where: bam.And(
		bam.MatchID("configuration.id", configuration), bam.Match("range", parent.String()), bam.Match("type", "IPv4Block"),
	)})
	block, err := oneIPAMMatch(listed, func(entry ipam.Block) bool {
		return entry.Type == "IPv4Block" && matchesBlockPrefix(entry.Range, parent) && entry.Configuration.ID == configuration && entry.ID > 0
	})
	if err == nil {
		return &block, nil, nil
	}
	if !errors.Is(err, bam.ErrNotFound) {
		return nil, nil, err
	}
	creation := step{Action: "create_block", Detail: parent, Apply: func(ctx context.Context) (any, error) {
		result, err := api.createIPv4Block(ctx, ipam.BlockSpec{Range: parent}, o.writeOptions()...)
		if err == nil {
			block = result
		}
		return result, err
	}}
	return &block, []step{creation}, nil
}
