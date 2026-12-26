package cli

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam/dhcp"
	"github.com/gatework/bam/ipam"
)

// The SDK reads the complete document, calls edit, then issues its PUT.
// A read or validation failure means this step issued no mutation.
func updateDHCPItem[T any](
	ctx context.Context,
	items bam.Collection[T],
	id int64,
	edit func(bam.Document) error,
	opts ...bam.WriteOption,
) (T, error) {
	var readyToWrite bool
	result, err := items.Update(ctx, id, func(doc bam.Document) error {
		err := edit(doc)
		readyToWrite = err == nil
		return err
	}, opts...)
	if err != nil && !readyToWrite {
		return result, workflow.VerificationError{BeforeWrite: true, Err: err}
	}
	return result, err
}

type rangeDocument struct {
	dhcp.Range
	Links parentLinks `json:"_links"`
}

func (r rangeDocument) checkNetwork(api *session, network ipam.Network) error {
	rangeEntry := r.Range
	if rangeEntry.Type != "IPv4DHCPRange" || rangeEntry.ID <= 0 ||
		!api.belongsToParent(rangeEntry.Configuration.ID, r.Links, "networks", network.ID) ||
		!containsIPv4Range(network.Range, rangeEntry.Range) {
		return fmt.Errorf("DHCP 地址池 %d 的归属或范围与所选网段 %s 不符", rangeEntry.ID, network.Range)
	}
	return nil
}

func (api *session) networkRanges(ctx context.Context, network ipam.Network) ([]dhcp.Range, error) {
	// BAM 9.6 rejects type filters on this child endpoint.
	ranges := bam.ChildCollection[rangeDocument](api.client, "networks", network.ID, "ranges")
	entries := []dhcp.Range{}
	for item, err := range ranges.All(ctx, bam.ListOptions{}) {
		if err != nil {
			return nil, err
		}
		if item.Type != "IPv4DHCPRange" {
			continue
		}
		if err := item.checkNetwork(api, network); err != nil {
			return nil, err
		}
		entries = append(entries, item.Range)
	}
	return entries, nil
}

// Item mutations use global IDs. Verify the representation about to be edited
// or deleted against the network selected during preflight.
func (api *session) deleteRange(ctx context.Context, network ipam.Network, expected dhcp.Range, opts ...bam.WriteOption) error {
	ranges := bam.NewCollection[rangeDocument](api.client, "ranges")
	current, err := ranges.Get(ctx, expected.ID)
	if err == nil {
		err = current.checkNetwork(api, network)
		if err == nil && (current.Range.Range != expected.Range || current.Name != expected.Name || !slices.Equal(current.ExclusionRanges, expected.ExclusionRanges)) {
			err = errors.New("DHCP 地址池内容已变化，请重新预览")
		}
	}
	if err != nil {
		return workflow.VerificationError{BeforeWrite: true, Err: err}
	}
	return ranges.Delete(ctx, expected.ID, opts...)
}

func (api *session) createRange(ctx context.Context, networkID int64, interval ipam.AddressRange, name bam.Field[string], opts ...bam.WriteOption) (dhcp.Range, error) {
	label, _ := name.Value()
	ranges := bam.ChildCollection[bam.Document](api.client, "networks", networkID, "ranges")
	reply, err := ranges.Create(ctx, dhcp.RangeSpec{Name: label, Range: dhcp.Between(interval.Start, interval.End)}, opts...)
	if err != nil {
		return dhcp.Range{}, err
	}
	return api.rangeReceipt(reply, networkID, interval, name)
}

func (api *session) rangeReceipt(doc bam.Document, networkID int64, interval ipam.AddressRange, name bam.Field[string]) (dhcp.Range, error) {
	var result rangeDocument
	if err := doc.Decode(&result); err != nil {
		return result.Range, err
	}
	if result.Type != "IPv4DHCPRange" || !api.belongsToParent(result.Configuration.ID, result.Links, "networks", networkID) {
		return result.Range, fmt.Errorf("BAM 返回的地址池 ID %d 与所选网段 ID %d 不符", result.ID, networkID)
	}
	if _, present := doc["range"]; present {
		actual, err := parsePoolRange(result.Range.Range)
		if err != nil || actual != interval {
			return result.Range, fmt.Errorf("BAM 返回的地址池 ID %d 与计划范围 %s 不符", result.ID, interval)
		}
	}
	if wanted, set := name.Value(); set && doc["name"] != nil && result.Name != wanted {
		return result.Range, fmt.Errorf("BAM 返回的地址池 ID %d 与计划名称不符", result.ID)
	}
	return result.Range, nil
}

func (o *options) updateRangeStep(api *session, network ipam.Network, id int64, interval ipam.AddressRange, name bam.Field[string]) step {
	entry := step{Action: "update_range", ObjectID: id}
	changes := dhcp.RangeChanges{Name: name}
	if interval.Start.IsValid() {
		entry.Detail = interval.String()
		changes.Range = bam.Set(dhcp.Between(interval.Start, interval.End))
	}
	entry.Apply = func(ctx context.Context) (any, error) {
		ranges := bam.NewCollection[bam.Document](api.client, "ranges")
		wanted := interval
		reply, err := updateDHCPItem(ctx, ranges, id, func(doc bam.Document) error {
			var current rangeDocument
			if err := doc.Decode(&current); err != nil {
				return err
			}
			if err := current.checkNetwork(api, network); err != nil {
				return err
			}
			if interval.Start.IsValid() {
				if err := validatePoolExclusions(current.Range, interval); err != nil {
					return err
				}
			} else {
				var err error
				wanted, err = parsePoolRange(current.Range.Range)
				if err != nil {
					return err
				}
			}
			return changes.Apply(doc)
		}, o.writeOptions()...)
		if err != nil {
			return nil, err
		}
		return api.rangeReceipt(reply, network.ID, wanted, name)
	}
	return entry
}

type poolOptionDocument struct {
	dhcp.Option
	Links parentLinks `json:"_links"`
}

func (o poolOptionDocument) checkNetwork(api *session, networkID int64) error {
	if o.ID <= 0 || !api.belongsToParent(o.Configuration.ID, o.Links, "networks", networkID) {
		return fmt.Errorf("DHCP 选项 %d 的归属与所选网段 ID %d 不符", o.ID, networkID)
	}
	return nil
}

func (api *session) networkPoolOptions(ctx context.Context, id int64) ([]dhcp.Option, error) {
	options := bam.ChildCollection[poolOptionDocument](api.client, "networks", id, "deploymentOptions")
	entries := []dhcp.Option{}
	for option, err := range options.All(ctx, bam.ListOptions{}) {
		if err != nil {
			return nil, err
		}
		if option.Type != "DHCPv4ClientOption" || option.Code != 3 && option.Code != 6 {
			continue
		}
		if err := option.checkNetwork(api, id); err != nil {
			return nil, err
		}
		entries = append(entries, option.Option)
	}
	return entries, nil
}

func (api *session) writePoolOption(ctx context.Context, networkID, id int64, spec dhcp.ClientOptionSpec, wanted []netip.Addr, opts ...bam.WriteOption) (dhcp.Option, error) {
	options := bam.ChildCollection[bam.Document](api.client, "networks", networkID, "deploymentOptions")
	var reply bam.Document
	var err error
	if id == 0 {
		reply, err = options.Create(ctx, spec, opts...)
	} else {
		reply, err = updateDHCPItem(ctx, options, id, func(doc bam.Document) error {
			var current poolOptionDocument
			if err := doc.Decode(&current); err != nil {
				return err
			}
			if err := current.checkNetwork(api, networkID); err != nil {
				return err
			}
			if current.Type != "DHCPv4ClientOption" || current.Code != spec.Code || current.ServerScope != nil {
				return errors.New("DHCP 选项类型、编号或服务器作用域已变化，请重新预览")
			}
			return (dhcp.OptionChanges{Value: bam.Set(spec.Value)}).Apply(doc)
		}, opts...)
	}
	if err != nil {
		return dhcp.Option{}, err
	}
	var result poolOptionDocument
	if err := reply.Decode(&result); err != nil {
		return result.Option, err
	}
	if err := result.checkNetwork(api, networkID); err != nil {
		return result.Option, err
	}
	if result.Type != "DHCPv4ClientOption" || result.ServerScope != nil || reply["code"] != nil && result.Code != spec.Code {
		return result.Option, fmt.Errorf("BAM 返回的 DHCP 选项 ID %d 与网段 Option %d 不符", result.ID, spec.Code)
	}
	if !result.Value.IsZero() {
		actual, err := poolOptionAddresses(result.Value)
		if err != nil || !slices.Equal(actual, wanted) {
			return result.Option, fmt.Errorf("BAM 返回的 DHCP Option %d（ID %d）与计划地址列表不符", spec.Code, result.ID)
		}
	}
	return result.Option, nil
}

type reservationDocument struct {
	ipam.Address
	Links parentLinks `json:"_links"`
}

func (api *session) networkReservations(id int64) bam.Collection[reservationDocument] {
	return bam.ChildCollection[reservationDocument](api.client, "networks", id, "addresses").
		WithFilter(bam.And(bam.Match("type", "IPv4Address"), bam.Match("state", string(ipam.StateDHCPReserved))))
}

func (r reservationDocument) checkNetwork(api *session, networkID int64) error {
	a := r.Address
	if a.ID <= 0 || a.Type != "IPv4Address" || a.State != ipam.StateDHCPReserved || !a.Address.Is4() ||
		!api.belongsToParent(a.Configuration.ID, r.Links, "networks", networkID) {
		return fmt.Errorf("固定地址绑定 ID %d 的状态、地址或归属与所选网段 ID %d 不符", a.ID, networkID)
	}
	return nil
}

func (r reservationDocument) checkCurrent(api *session, networkID int64, expected ipam.Address) error {
	if err := r.checkNetwork(api, networkID); err != nil {
		return err
	}
	// A global item path alone cannot establish its configuration.
	if r.Address.Address != expected.Address || r.Configuration.ID == 0 && r.Links.Up == nil {
		return errors.New("无法确认固定绑定的地址、网段或配置与预览一致")
	}
	if !sameReservationClient(expected.MACAddress, r.MACAddress) {
		return errors.New("固定地址绑定的 MAC 已变化，请重新核对")
	}
	return nil
}

func sameReservationClient(before, now *ipam.MACAddress) bool {
	if before == nil || now == nil {
		return before == now
	}
	return before.Address == now.Address && (before.ID == 0 || now.ID == 0 || before.ID == now.ID)
}

func (api *session) deleteReservation(ctx context.Context, networkID int64, expected ipam.Address, opts ...bam.WriteOption) error {
	addresses := bam.NewCollection[reservationDocument](api.client, "addresses")
	current, err := addresses.Get(ctx, expected.ID)
	if err == nil {
		err = current.checkCurrent(api, networkID, expected)
	}
	if err != nil {
		return workflow.VerificationError{BeforeWrite: true, Err: err}
	}
	return addresses.Delete(ctx, expected.ID, opts...)
}

func (api *session) updateReservation(ctx context.Context, networkID int64, expected ipam.Address, changes dhcp.ReservationChanges, opts ...bam.WriteOption) (ipam.Address, error) {
	addresses := bam.NewCollection[ipam.Address](api.client, "addresses")
	return updateDHCPItem(ctx, addresses, expected.ID, func(doc bam.Document) error {
		var current reservationDocument
		if err := doc.Decode(&current); err != nil {
			return err
		}
		if err := current.checkCurrent(api, networkID, expected); err != nil {
			return err
		}
		return changes.Apply(doc)
	}, opts...)
}

func (api *session) createReservation(ctx context.Context, networkID int64, spec dhcp.ReservationSpec, opts ...bam.WriteOption) (ipam.Address, error) {
	addresses := api.networkReservations(networkID)
	result, err := addresses.Create(ctx, spec, opts...)
	item := result.Address
	if err != nil {
		return item, err
	}
	wrongIP := item.Address.IsValid() && item.Address != spec.Address
	wrongMAC := item.MACAddress != nil && item.MACAddress.Address.IsValid() && item.MACAddress.Address != spec.MAC.Address
	if item.Type != "IPv4Address" || item.State != ipam.StateDHCPReserved || wrongIP || wrongMAC ||
		!api.belongsToParent(item.Configuration.ID, result.Links, "networks", networkID) {
		return item, fmt.Errorf("BAM 返回的固定绑定 ID %d 与计划的网段、地址、MAC 或状态不符，请核对该资源", item.ID)
	}
	return item, nil
}
