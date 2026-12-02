package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dhcp"
	"github.com/gatework/bam/ipam"
)

const defaultPoolDNS = "10.250.101.243"

type poolRequest struct {
	rangeInput
	gateway string
	dns     []string
	server  string
	update  bool
	rangeID int64
}

type poolOutput struct {
	poolReport
	terminalProgress
}

func poolCommand(o *options) *cobra.Command {
	query := o.operation(o.showPool)
	root := command("dhcp-pool <cidr>", "查看、开通或更新 DHCP 地址池", 1, query)
	show := command("show <cidr>", "查看网段和地址池", 1, query)
	root.PreRunE = validatePoolCIDR
	show.PreRunE = validatePoolCIDR
	root.AddCommand(show,
		poolWriteCommand(o, "add"), poolWriteCommand(o, "update"))
	root.Example = helpExamples(
		helpExample{"bam dhcp-pool 192.0.2.0/24", "查看网段和池"},
		helpExample{"bam dhcp-pool add 192.0.2.0/24", "开通地址池"},
		helpExample{"bam dhcp-pool add 192.0.2.0/24 --server dhcp-a --dry-run", "预览网段角色和地址池"},
		helpExample{"bam dhcp-pool update 192.0.2.0/24 --dns 192.0.2.53", "更新网段 DNS"},
	)
	return root
}

func validatePoolCIDR(_ *cobra.Command, args []string) error {
	_, err := prefix4(args[0])
	return err
}

func poolWriteCommand(o *options, action string) *cobra.Command {
	input := poolRequest{update: action == "update"}
	description := "开通地址池，可同时设置网段网关和 DNS"
	if input.update {
		description = "更新网段网关、DNS、地址池范围或 DHCP 主服务器"
	}
	cmd := command(action+" <cidr>", description, 1, o.operation(func(cmd *cobra.Command, args []string, api *session) error {
		if cmd.Flags().Changed("gateway") && input.gateway == "" ||
			cmd.Flags().Changed("dns") && len(input.dns) == 0 ||
			cmd.Flags().Changed("start") && (input.start == "" || input.end == "") {
			return invalid("网关、DNS 或地址池端点不能为空")
		}
		task := *o
		task.poolOutput = &poolOutput{terminalProgress: newTerminalProgress(cmd, o.quiet)}
		defer task.poolOutput.clear()
		task.poolOutput.stage("核对 DHCP 地址池")
		plan, err := planPool(cmd.Context(), api, &task, args[0], input)
		if err != nil {
			return err
		}
		task.poolOutput.poolReport = poolReport{scope: plan.scope, input: input, current: plan.before, targets: plan.targets, configPath: o.path}
		if task.dryRun && !task.json {
			task.preview = &task.poolOutput.poolReport
		}
		return plan.apply(cmd, &task, api)
	}))
	flags := cmd.Flags()
	flags.StringVar(&input.gateway, "gateway", "", "网段网关，新网段默认最后一个可用地址")
	flags.StringSliceVar(&input.dns, "dns", nil, "网段 DNS，多个地址用逗号分隔，新网段默认 "+defaultPoolDNS)
	flags.StringVar(&input.start, "start", "", "地址池起始 IPv4 地址")
	flags.StringVar(&input.end, "end", "", "地址池结束 IPv4 地址")
	flags.Func("server", "指定 DHCP 主服务器 `BDDS`（名称、管理/服务 IP 或服务器 ID），缺少角色时在本网段创建 PRIMARY 角色", func(value string) error {
		if input.server != "" {
			return errors.New("--server 只能指定一次")
		}
		if input.server = strings.TrimSpace(value); input.server == "" {
			return errors.New("--server 不能为空")
		}
		_, err := parsePoolServerSelector(input.server)
		return err
	})
	cmd.MarkFlagsRequiredTogether("start", "end")
	if input.update {
		flags.Int64Var(&input.rangeID, "range-id", 0, "修改范围时指定地址池 ID")
		cmd.MarkFlagsOneRequired("gateway", "dns", "start", "server")
	}
	cmd.PreRunE = func(cmd *cobra.Command, args []string) error {
		if err := validatePoolCIDR(cmd, args); err != nil {
			return err
		}
		if cmd.Flags().Changed("range-id") && (input.rangeID <= 0 || !cmd.Flags().Changed("start")) {
			return invalid("--range-id 必须是正整数，并与 --start 和 --end 同时使用")
		}
		return nil
	}
	o.writeFlags(cmd)
	flags.BoolVar(&o.detail, "detail", false, "展开变更步骤和资源 ID，预览时同时显示完整前后值")
	return cmd
}

type poolStatus struct {
	Network ipam.Network  `json:"network"`
	Ranges  []dhcp.Range  `json:"ranges"`
	Options []dhcp.Option `json:"network_options"`
}

func (o *options) showPool(cmd *cobra.Command, args []string, api *session) error {
	prefix, err := prefix4(args[0])
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	network, err := api.networkByCIDR(ctx, prefix)
	if errors.Is(err, bam.ErrNotFound) {
		return fmt.Errorf("网段 %s 尚未在 BAM 中配置：%w", prefix, err)
	}
	if err != nil {
		return err
	}
	ranges, err := api.networkRanges(ctx, network)
	if err != nil {
		return err
	}
	options, err := api.networkPoolOptions(ctx, network.ID)
	if err != nil {
		return err
	}
	return emit(cmd, o, poolStatus{Network: network, Ranges: ranges, Options: options})
}

func writePoolStatus(w io.Writer, status poolStatus) error {
	var report strings.Builder
	fmt.Fprintf(&report, "%s · DHCP 地址池\n", namedNetwork(status.Network))
	appendGateway(&report, status.Network)
	for _, option := range status.Options {
		label := "下发 DNS"
		if option.Code == 3 {
			label = "下发网关"
		}
		if option.ServerScope != nil {
			label += fmt.Sprintf("（服务器范围 %d）", option.ServerScope.ID)
		}
		var values []string
		if err := option.Value.Decode(&values); err != nil {
			return fmt.Errorf("读取网段 DHCP Option %d：%w", option.Code, err)
		}
		fmt.Fprintf(&report, "  %s  %s\n", label, strings.Join(values, "、"))
	}
	if len(status.Options) == 0 {
		report.WriteString("  网段未单独配置 DHCP 网关或 DNS 选项。\n")
	}
	return errors.Join(writeReport(w, &report), writeRanges(w, status.Ranges))
}

func planPool(ctx context.Context, api *session, o *options, raw string, input poolRequest) (poolPlan, error) {
	prefix, err := prefix4(raw)
	if err != nil {
		return poolPlan{}, err
	}
	network, err := api.networkByCIDR(ctx, prefix)
	newNetwork := errors.Is(err, bam.ErrNotFound)
	if err != nil && (!newNetwork || input.update) {
		return poolPlan{}, err
	}
	gateway, dns, err := input.values(prefix, newNetwork)
	if err != nil {
		return poolPlan{}, err
	}
	var entries []dhcp.Range
	var options []dhcp.Option
	if !newNetwork {
		entries, err = api.networkRanges(ctx, network)
		if err != nil {
			return poolPlan{}, err
		}
		options, err = api.networkPoolOptions(ctx, network.ID)
		if err != nil {
			return poolPlan{}, err
		}
	}
	if err := verifyPoolGateway(ctx, api, network, gateway, entries); err != nil {
		return poolPlan{}, err
	}
	plan := poolPlan{networkPlan: existingNetworkPlan(network), before: poolStatus{Network: network, Ranges: entries, Options: options}}
	if newNetwork {
		plan.networkPlan, err = o.planNetwork(ctx, api, prefix, networkInput{gateway: gateway.String()})
		if err != nil {
			return poolPlan{}, err
		}
	}
	if input.server != "" {
		if err := plan.bindServer(ctx, api, o, input.server); err != nil {
			return poolPlan{}, err
		}
	}
	if !newNetwork && gateway.IsValid() && (network.Gateway == nil || gateway != *network.Gateway) {
		plan.steps = append(plan.steps, step{Action: "update_network", ObjectID: network.ID, Detail: gateway, Apply: func(ctx context.Context) (any, error) {
			return ipam.New(api.client).GlobalNetworks().Update(ctx, network.ID, ipam.NetworkChanges{Gateway: bam.Set(gateway)}, o.writeOptions()...)
		}})
	}
	var protected []netip.Addr
	if input.start != "" || !input.update && len(entries) == 0 {
		protected, err = poolRouters(network, gateway, options)
		if err != nil {
			return poolPlan{}, err
		}
	}
	rangeChange, err := input.planRange(api, o, prefix, entries, protected, plan.network)
	if err != nil {
		return poolPlan{}, err
	}
	settings, err := poolOptionSteps(api, o, plan.network, options, gateway, dns)
	if err != nil {
		return poolPlan{}, err
	}
	plan.steps = append(plan.steps, settings...)
	if rangeChange.Apply != nil {
		plan.steps = append(plan.steps, rangeChange)
	}
	return plan, nil
}

func (input poolRequest) planRange(api *session, o *options, prefix netip.Prefix, entries []dhcp.Range, gateways []netip.Addr, network *ipam.Network) (step, error) {
	if input.update {
		return input.updateRange(api, o, prefix, entries, gateways, network)
	}
	interval, add, err := poolInterval(prefix, input.rangeInput, entries, gateways)
	if err != nil || !add {
		return step{}, err
	}
	return step{Action: "create_range", Detail: interval.String(), Apply: func(ctx context.Context) (any, error) {
		return api.createRange(ctx, network.ID, interval, bam.Field[string]{}, o.writeOptions()...)
	}}, nil
}

func (input poolRequest) updateRange(api *session, o *options, prefix netip.Prefix, entries []dhcp.Range, gateways []netip.Addr, network *ipam.Network) (step, error) {
	if len(entries) == 0 {
		return step{}, invalid("网段尚未配置地址池，请先用 dhcp-pool add 开通")
	}
	if input.start == "" {
		return step{}, nil
	}
	if input.rangeID == 0 && len(entries) != 1 {
		return step{}, invalid("此网段有多个地址池，请用 --range-id 指定要更新的池")
	}
	entry, err := identify(entries, func(item dhcp.Range) bool { return input.rangeID == 0 || item.ID == input.rangeID })
	if err != nil {
		return step{}, err
	}
	interval, err := input.interval(prefix, nil)
	if err != nil {
		return step{}, err
	}
	if err := validatePoolResize(entry, entries, interval, gateways); err != nil {
		return step{}, err
	}
	current, err := parsePoolRange(entry.Range)
	if err != nil {
		return step{}, err
	}
	if interval == current {
		return step{}, nil
	}
	return o.updateRangeStep(api, *network, entry.ID, interval, bam.Field[string]{}), nil
}

func validatePoolResize(entry dhcp.Range, entries []dhcp.Range, interval ipam.AddressRange, gateways []netip.Addr) error {
	if _, err := checkOverlap(entries, interval, entry.ID); err != nil {
		return err
	}
	if err := validatePoolExclusions(entry, interval); err != nil {
		return usageError{err}
	}
	return excludePoolRouters(interval, gateways)
}

func excludePoolRouters(interval ipam.AddressRange, gateways []netip.Addr) error {
	if slices.ContainsFunc(gateways, interval.Contains) {
		return invalid("地址池范围包含网关地址")
	}
	return nil
}

func validatePoolExclusions(entry dhcp.Range, interval ipam.AddressRange) error {
	for _, value := range entry.ExclusionRanges {
		exclusion, err := parsePoolRange(value)
		if err != nil || !interval.Contains(exclusion.Start) || !interval.Contains(exclusion.End) {
			return errors.New("新范围无法保留现有排除地址，请核对池的排除范围")
		}
	}
	return nil
}

func (input poolRequest) values(prefix netip.Prefix, newNetwork bool) (netip.Addr, []netip.Addr, error) {
	var gateway netip.Addr
	if input.gateway != "" {
		var err error
		gateway, err = ipv4(input.gateway)
		if err != nil || !usable(prefix, gateway) {
			return gateway, nil, invalid("网关必须是网段内可用的 IPv4 地址")
		}
	} else if newNetwork {
		gateway = lastIP(prefix).Prev()
		if !usable(prefix, gateway) {
			return gateway, nil, invalid("网段没有可用的网关地址")
		}
	}
	servers := input.dns
	if servers == nil && newNetwork {
		servers = []string{defaultPoolDNS}
	}
	var dns []netip.Addr
	for _, server := range servers {
		addr, err := ipv4(strings.TrimSpace(server))
		if err != nil || !addr.IsGlobalUnicast() {
			return gateway, nil, invalid("DNS 必须是一个或多个有效的单播 IPv4 地址")
		}
		if !slices.Contains(dns, addr) {
			dns = append(dns, addr)
		}
	}
	return gateway, dns, nil
}

func poolInterval(prefix netip.Prefix, input rangeInput, entries []dhcp.Range, gateways []netip.Addr) (ipam.AddressRange, bool, error) {
	if len(entries) > 0 && input.start == "" && input.end == "" {
		return ipam.AddressRange{}, false, nil
	}
	interval, err := input.interval(prefix, nil)
	if err != nil {
		return interval, false, err
	}
	exact, err := checkOverlap(entries, interval, 0)
	if err != nil || exact != nil {
		return interval, false, err
	}
	if input.start == "" {
		routers := make(map[netip.Addr]bool, len(gateways))
		for _, gateway := range gateways {
			routers[gateway] = true
		}
		for routers[interval.Start] && interval.Start.Compare(interval.End) <= 0 {
			interval.Start = interval.Start.Next()
		}
		for routers[interval.End] && interval.Start.Compare(interval.End) <= 0 {
			interval.End = interval.End.Prev()
		}
	}
	if interval.Validate() != nil || slices.ContainsFunc(gateways, interval.Contains) {
		return interval, false, invalid("地址池范围包含网关，请指定避开网关的 --start 和 --end")
	}
	return interval, true, nil
}

func verifyPoolGateway(ctx context.Context, api *session, network ipam.Network, gateway netip.Addr, entries []dhcp.Range) error {
	if !gateway.IsValid() || network.ID == 0 || network.Gateway != nil && gateway == *network.Gateway {
		return nil
	}
	for _, entry := range entries {
		inside, err := poolContains(entry.Range, gateway)
		if err != nil {
			return err
		}
		if !inside {
			continue
		}
		excluded := false
		for _, value := range entry.ExclusionRanges {
			match, err := poolContains(value, gateway)
			if err != nil {
				return err
			}
			excluded = excluded || match
		}
		if !excluded {
			return invalid(fmt.Sprintf("网关 %s 落入现有地址池 %s 的可分配范围", gateway, entry.Range))
		}
	}
	address, err := api.address(ctx, gateway)
	if errors.Is(err, bam.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if address.State != ipam.StateUnassigned && address.State != ipam.StateDHCPFree {
		return invalid(fmt.Sprintf("网关 %s 已被占用，状态为 %s", gateway, address.State))
	}
	return nil
}

func poolContains(raw string, address netip.Addr) (bool, error) {
	interval, err := parsePoolRange(raw)
	if err != nil {
		return false, err
	}
	return interval.Contains(address), nil
}

func (api *session) rangeGateways(ctx context.Context, network ipam.Network) ([]netip.Addr, error) {
	options, err := api.networkPoolOptions(ctx, network.ID)
	if err != nil {
		return nil, err
	}
	return poolRouters(network, netip.Addr{}, options)
}

// An explicit gateway replaces the network gateway and the unscoped Option 3.
// Server-specific options keep their own router addresses.
func poolRouters(network ipam.Network, gateway netip.Addr, options []dhcp.Option) ([]netip.Addr, error) {
	var result []netip.Addr
	if gateway.IsValid() {
		result = append(result, gateway)
	} else if network.Gateway != nil {
		result = append(result, *network.Gateway)
	}
	for _, option := range options {
		if option.Type != "DHCPv4ClientOption" || option.Code != 3 {
			continue
		}
		if gateway.IsValid() && option.ServerScope == nil {
			continue
		}
		values, err := poolOptionAddresses(option.Value)
		if err != nil {
			return nil, fmt.Errorf("无法读取现有 DHCP 网关：%w", err)
		}
		result = append(result, values...)
	}
	return result, nil
}

func poolOptionAddresses(value bam.Value) ([]netip.Addr, error) {
	var values []netip.Addr
	if err := value.Decode(&values); err != nil {
		return nil, err
	}
	if values == nil || slices.ContainsFunc(values, func(addr netip.Addr) bool { return !addr.Is4() }) {
		return nil, errors.New("DHCPv4 选项需要 IPv4 地址列表")
	}
	return values, nil
}

func poolOptionSteps(api *session, o *options, network *ipam.Network, options []dhcp.Option, gateway netip.Addr, dns []netip.Addr) ([]step, error) {
	inputs := []struct {
		build func(...netip.Addr) (dhcp.ClientOptionSpec, error)
		args  []netip.Addr
	}{{dhcp.Routers, nil}, {dhcp.DNSServers, dns}}
	if gateway.IsValid() {
		inputs[0].args = []netip.Addr{gateway}
	}
	var steps []step
	for _, input := range inputs {
		if len(input.args) == 0 {
			continue
		}
		spec, err := input.build(input.args...)
		if err != nil {
			return nil, err
		}
		change, needed, err := poolOptionStep(api, o, network, options, spec, input.args)
		if err != nil {
			return nil, err
		}
		if needed {
			steps = append(steps, change)
		}
	}
	return steps, nil
}

func poolOptionStep(api *session, o *options, network *ipam.Network, options []dhcp.Option, spec dhcp.ClientOptionSpec, wanted []netip.Addr) (step, bool, error) {
	current, err := localPoolOption(options, spec.Code)
	if errors.Is(err, bam.ErrNotFound) {
		return step{Action: "create_dhcp_option", Detail: spec, Apply: func(ctx context.Context) (any, error) {
			return api.writePoolOption(ctx, network.ID, 0, spec, wanted, o.writeOptions()...)
		}}, true, nil
	}
	if err != nil {
		return step{}, false, err
	}
	var values []netip.Addr
	if err := current.Value.Decode(&values); err != nil {
		return step{}, false, fmt.Errorf("无法读取 DHCP Option %d：%w", spec.Code, err)
	}
	return step{Action: "update_dhcp_option", ObjectID: current.ID, Detail: spec, Apply: func(ctx context.Context) (any, error) {
		return api.writePoolOption(ctx, network.ID, current.ID, spec, wanted, o.writeOptions()...)
	}}, !slices.Equal(values, wanted), nil
}

func localPoolOption(options []dhcp.Option, code uint8) (dhcp.Option, error) {
	return identify(options, func(item dhcp.Option) bool {
		return item.Type == "DHCPv4ClientOption" && item.Code == code && item.ServerScope == nil
	})
}
