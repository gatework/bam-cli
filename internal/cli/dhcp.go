package cli

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dhcp"
	"github.com/gatework/bam/ipam"
)

func dhcpCommands(o *options) *cobra.Command {
	root := &cobra.Command{Use: "dhcp", Short: "管理 DHCPv4 地址池和固定地址"}
	root.AddCommand(ranges(o), reservations(o))
	return root
}

type rangeInput struct{ network, start, end, name string }

func ranges(o *options) *cobra.Command {
	root := &cobra.Command{Use: "range", Short: "管理 DHCPv4 地址池"}
	var input rangeInput
	root.PersistentFlags().StringVar(&input.network, "network", "", "所属网段的 CIDR")
	for _, action := range []string{"list", "get", "add", "update", "delete"} {
		use, argc := action+" <range-id>", 1
		if action == "list" {
			use, argc = action, 0
		}
		if action == "add" {
			use = action + " <cidr>"
		}
		cmd := command(use, "查询或变更 DHCPv4 地址池", argc, o.operation(func(cmd *cobra.Command, args []string, api *session) error {
			return o.rangeAction(cmd, api, action, args, input)
		}))
		if action == "add" || action == "update" {
			cmd.Flags().StringVar(&input.start, "start", "", "地址池起始 IPv4 地址")
			cmd.Flags().StringVar(&input.end, "end", "", "地址池结束 IPv4 地址")
			cmd.Flags().StringVar(&input.name, "name", "", "地址池名称")
			cmd.MarkFlagsRequiredTogether("start", "end")
			if action == "update" {
				cmd.MarkFlagsOneRequired("name", "start")
			}
			o.writeFlags(cmd)
		}
		if action == "delete" {
			o.writeFlags(cmd)
		}
		root.AddCommand(cmd)
	}
	return root
}

func (o *options) rangeAction(cmd *cobra.Command, api *session, action string, args []string, input rangeInput) error {
	ctx := cmd.Context()
	if cmd.Flags().Changed("start") && (input.start == "" || input.end == "") {
		return invalid("地址池的起始和结束地址不能为空")
	}
	if action == "add" {
		if input.network != "" {
			return invalid("新增地址池时，请通过位置参数指定网段 CIDR")
		}
		return o.addRange(cmd, api, args[0], input)
	}
	prefix, err := prefix4(input.network)
	if err != nil {
		return err
	}
	network, err := api.networkByCIDR(ctx, prefix)
	if err != nil {
		return err
	}
	ranges := dhcp.New(api.client).Ranges(network.ID)
	entries, err := networkRanges(ctx, api.client, network.ID)
	if err != nil {
		return err
	}
	if action == "list" {
		return emit(cmd, o, entries)
	}
	id, err := idArg(args[0])
	if err != nil {
		return err
	}
	item, err := identify(entries, func(r dhcp.Range) bool { return r.ID == id })
	if err != nil {
		return err
	}
	switch action {
	case "get":
		return emit(cmd, o, item)
	case "delete":
		return o.applyDHCP(cmd, api, networkScope(network), deleteStep("delete_range", id, func(ctx context.Context) error { return ranges.Delete(ctx, id, o.writeOptions()...) }))
	default:
		changes := dhcp.RangeChanges{Name: changed(cmd, "name", input.name)}
		if input.start != "" {
			interval, err := input.interval(prefix, network.Gateway)
			if err != nil {
				return err
			}
			if _, err := checkOverlap(entries, interval, id); err != nil {
				return err
			}
			changes.Range = bam.Set(dhcp.Between(interval.Start, interval.End))
		}
		return o.applyDHCP(cmd, api, networkScope(network), step{Action: "update_range", ObjectID: id, Apply: func(ctx context.Context) (any, error) {
			return ranges.Update(ctx, id, changes, o.writeOptions()...)
		}})
	}
}

func networkRanges(ctx context.Context, client *bam.Client, networkID int64) ([]dhcp.Range, error) {
	// BAM 9.6 rejects type filters on this child endpoint.
	collection := bam.ChildCollection[dhcp.Range](client, "networks", networkID, "ranges")
	entries, err := collect(collection.All(ctx, bam.ListOptions{}))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(entries, func(entry dhcp.Range) bool { return entry.Type != "IPv4DHCPRange" }), nil
}

func (o *options) addRange(cmd *cobra.Command, api *session, cidr string, input rangeInput) error {
	ctx := cmd.Context()
	prefix, err := prefix4(cidr)
	if err != nil {
		return err
	}
	existing, err := api.networkByCIDR(ctx, prefix)
	plan := existingNetworkPlan(existing)
	if errors.Is(err, bam.ErrNotFound) {
		if _, err := input.interval(prefix, nil); err != nil {
			return err
		}
		plan, err = o.planNetwork(ctx, api, prefix, networkInput{})
	}
	if err != nil {
		return err
	}
	gateway := existing.Gateway
	if existing.ID == 0 {
		value := lastIP(prefix).Prev()
		gateway = &value
	}
	interval, err := input.interval(prefix, gateway)
	if err != nil {
		return err
	}
	client := dhcp.New(api.client)
	if existing.ID > 0 {
		entries, err := networkRanges(ctx, api.client, existing.ID)
		if err != nil {
			return err
		}
		unchanged, err := checkOverlap(entries, interval, 0)
		if err != nil {
			return err
		}
		if unchanged {
			if cmd.Flags().Changed("name") {
				for _, entry := range entries {
					if entry.Range == interval.String() && entry.Name != input.name {
						return errors.New("地址池已存在且名称不同，请用 dhcp range update 修改")
					}
				}
			}
			return o.applyDHCP(cmd, api, plan.scope)
		}
	}
	spec := dhcp.RangeSpec{Name: input.name, Range: dhcp.Between(interval.Start, interval.End)}
	network := plan.network
	plan.steps = append(plan.steps, step{Action: "create_range", Detail: interval.String(), Apply: func(ctx context.Context) (any, error) {
		return client.Ranges(network.ID).Create(ctx, spec, o.writeOptions()...)
	}})
	return o.applyDHCP(cmd, api, plan.scope, plan.steps...)
}

func (r rangeInput) interval(p netip.Prefix, gateway *netip.Addr) (ipam.AddressRange, error) {
	result := ipam.AddressRange{Start: p.Addr().Next(), End: offset(lastIP(p), -55)}
	if r.start != "" || r.end != "" {
		var err error
		result.Start, err = ipv4(r.start)
		if err != nil {
			return result, err
		}
		result.End, err = ipv4(r.end)
		if err != nil {
			return result, err
		}
	}
	if result.Validate() != nil || !usable(p, result.Start) || !usable(p, result.End) {
		return result, invalid("地址池必须位于网段的可用地址范围内。默认范围不适用时，请指定 --start 和 --end")
	}
	if gateway != nil && result.Contains(*gateway) {
		return result, invalid("地址池范围包含网关地址")
	}
	return result, nil
}

func checkOverlap(entries []dhcp.Range, interval ipam.AddressRange, skip int64) (bool, error) {
	exact := false
	for _, item := range entries {
		if item.ID == skip {
			continue
		}
		current, err := parsePoolRange(item.Range)
		if err != nil {
			return false, err
		}
		if skip == 0 && current == interval && !exact {
			exact = true
			continue
		}
		if interval.Start.Compare(current.End) <= 0 && current.Start.Compare(interval.End) <= 0 {
			return false, errors.New("指定范围与现有 DHCP 地址池重叠")
		}
	}
	return exact, nil
}

func parsePoolRange(raw string) (ipam.AddressRange, error) {
	first, last, found := strings.Cut(raw, "-")
	if !found {
		last = first
	}
	start, startErr := netip.ParseAddr(strings.TrimSpace(first))
	end, endErr := netip.ParseAddr(strings.TrimSpace(last))
	interval := ipam.AddressRange{Start: start, End: end}
	if startErr != nil || endErr != nil || !start.Is4() || interval.Validate() != nil {
		return interval, errors.New("BAM 返回了无效的地址池范围")
	}
	return interval, nil
}
