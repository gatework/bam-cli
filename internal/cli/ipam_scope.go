package cli

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/gatework/bam"
	"github.com/gatework/bam/ipam"
)

// BAM represents IPv4 blocks with either a prefix or an inclusive address range.
func blockRange(raw string) (ipam.AddressRange, error) {
	if !strings.Contains(raw, "/") {
		return parsePoolRange(raw)
	}
	prefix, err := prefix4(raw)
	if err != nil {
		return ipam.AddressRange{}, err
	}
	return ipam.AddressRange{Start: prefix.Addr(), End: lastIP(prefix)}, nil
}

func containsIPv4Range(parent, child string) bool {
	outer, err := blockRange(parent)
	if err != nil {
		return false
	}
	inner, err := blockRange(child)
	return err == nil && outer.Contains(inner.Start) && outer.Contains(inner.End)
}

func matchesBlockPrefix(raw string, prefix netip.Prefix) bool {
	interval, err := blockRange(raw)
	return err == nil && interval.Start == prefix.Addr() && interval.End == lastIP(prefix)
}

type parentLinks struct {
	Up *bam.Link `json:"up"`
}

// BAM normally returns origin-relative links and may also return absolute URLs.
func (api *session) parentResource(link *bam.Link) (string, int64, error) {
	if link == nil {
		return "", 0, errors.New("BAM 未返回父资源链接")
	}
	u, err := url.Parse(link.Href)
	if err != nil || u.User != nil || u.RawPath != "" || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", 0, errors.New("BAM 返回的父资源链接无效")
	}
	if u.IsAbs() || u.Host != "" {
		base, err := url.Parse(api.settings.BAM.URL)
		if err != nil || u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) {
			return "", 0, errors.New("父资源链接不属于当前 BAM")
		}
	}
	path, ok := strings.CutPrefix(u.Path, "/api/v2/")
	kind, raw, _ := strings.Cut(path, "/")
	id, err := strconv.ParseInt(raw, 10, 64)
	if !ok || err != nil || id <= 0 || raw != strconv.FormatInt(id, 10) {
		return "", 0, errors.New("BAM 未返回可确认的父资源链接")
	}
	return kind, id, nil
}

// A scoped collection establishes the parent. Check any additional ownership
// fields BAM includes before using the returned ID for a dependent write.
func (api *session) belongsToParent(configuration int64, links parentLinks, collection string, id int64) bool {
	if configuration != 0 && configuration != api.settings.BAM.ConfigurationID {
		return false
	}
	if links.Up == nil {
		return true
	}
	kind, owner, err := api.parentResource(links.Up)
	return err == nil && kind == collection && owner == id
}

func (api *session) createIPv4Network(ctx context.Context, block int64, spec ipam.NetworkSpec, options ...bam.WriteOption) (ipam.Network, error) {
	type networkDocument struct {
		ipam.Network
		Links parentLinks `json:"_links"`
	}
	networks := bam.ChildCollection[networkDocument](api.client, "blocks", block, "networks")
	n, err := networks.Create(ctx, spec, options...)
	if err == nil && (n.Type != "IPv4Network" || n.Range != "" && n.Range != spec.Range.String() ||
		!api.belongsToParent(n.Configuration.ID, n.Links, "blocks", block)) {
		err = fmt.Errorf("BAM 返回的新建网段 ID %d 与计划的范围 %s 或父地址块 %d 不符，请核对该资源", n.ID, spec.Range, block)
	}
	return n.Network, err
}

func (api *session) createIPv4Block(ctx context.Context, spec ipam.BlockSpec, options ...bam.WriteOption) (ipam.Block, error) {
	type blockDocument struct {
		ipam.Block
		Links parentLinks `json:"_links"`
	}
	configuration := api.settings.BAM.ConfigurationID
	blocks := bam.ChildCollection[blockDocument](api.client, "configurations", configuration, "blocks")
	b, err := blocks.Create(ctx, spec, options...)
	if err == nil && (b.Type != "IPv4Block" || b.Range != "" && !matchesBlockPrefix(b.Range, spec.Range) ||
		!api.belongsToParent(b.Configuration.ID, b.Links, "configurations", configuration)) {
		err = fmt.Errorf("BAM 返回的新建地址块 ID %d 与计划的范围 %s 或配置 %d 不符，请核对该资源", b.ID, spec.Range, configuration)
	}
	return b.Block, err
}
