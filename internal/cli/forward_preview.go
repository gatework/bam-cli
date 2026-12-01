package cli

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gatework/bam/dns"
)

// Summarize what will change once per view, irrespective of how many roles it needs.
func (f *forwardOutput) appendForwardPreview(b *strings.Builder, r changeResult) {
	if len(r.RecheckViews) > 0 {
		fmt.Fprintf(b, "  父区域重建后，将重新核对并配置 %d 个视图的转发\n", len(r.RecheckViews))
	}
	byView := map[int64]string{}
	var removed []zoneInspection
	for _, s := range r.Steps {
		switch {
		case s.Action == "delete_zone":
			byView[s.ViewID] = "重建"
			if z, ok := s.Detail.(zoneInspection); ok {
				removed = append(removed, z)
			}
		case byView[s.ViewID] == "重建":
			continue
		case s.Action == "create_zone":
			byView[s.ViewID] = "新建"
		case byView[s.ViewID] == "":
			byView[s.ViewID] = "更新"
		}
	}
	var addresses []string
	for _, s := range r.Steps {
		role, ok := s.Detail.(dns.RoleSpec)
		if !ok || (role.RoleType != dns.RolePrimary && role.RoleType != dns.RoleSecondary) {
			continue
		}
		for _, ref := range role.Interfaces {
			address := forwardDNSAddress(f.metadata.interfaces[ref.ID])
			if address.IsValid() && !slices.Contains(addresses, address.String()) {
				addresses = append(addresses, address.String())
			}
		}
	}
	for _, action := range []string{"重建", "新建", "更新"} {
		n := 0
		for _, v := range byView {
			if v == action {
				n++
			}
		}
		if n > 0 {
			fmt.Fprintf(b, "  将在 %d 个视图%s转发配置", n, action)
			if len(addresses) > 0 {
				fmt.Fprintf(b, "，转发到 %s", strings.Join(addresses, "、"))
			}
			b.WriteByte('\n')
		}
	}
	appendRemovalImpact(b, removed)
}

type removedContent struct{ zones, records, options map[string]int }

func newRemovedContent() removedContent {
	return removedContent{map[string]int{}, map[string]int{}, map[string]int{}}
}

func (c removedContent) collect(z zoneInspection) {
	for _, r := range z.Records {
		value, kind := recordValue(r)
		owner := r.AbsoluteName
		if owner == "" {
			owner = r.Name
		}
		c.records[strings.TrimSpace(consoleText(owner)+" "+consoleText(kind)+" "+value)] = 1
	}
	for _, opt := range z.Options {
		name := consoleText(opt.Name)
		switch name {
		case "forwarding":
			name = "转发服务器"
		case "forwarding-policy":
			name = "转发策略"
		}
		c.options[name] = 1
	}
	for _, child := range z.Children {
		c.zones[consoleText(child.Zone.AbsoluteName)] = 1
		c.collect(child)
	}
}

func appendRemovalImpact(b *strings.Builder, zones []zoneInspection) {
	if len(zones) == 0 {
		return
	}
	total := newRemovedContent()
	for _, z := range zones {
		view := newRemovedContent()
		view.collect(z)
		for k := range view.zones {
			total.zones[k]++
		}
		for k := range view.records {
			total.records[k]++
		}
		for k := range view.options {
			total.options[k]++
		}
	}
	appendImpactNames(b, "将删除的子区域", total.zones, len(zones))
	appendImpactNames(b, "将删除的本地记录", total.records, len(zones))
	appendImpactNames(b, "将移除的原区域选项", total.options, len(zones))
}

func appendImpactNames(b *strings.Builder, label string, counts map[string]int, views int) {
	if len(counts) == 0 {
		return
	}
	names := slices.Sorted(maps.Keys(counts))
	shown := slices.Clone(names[:min(len(names), 4)])
	for i, name := range shown {
		if counts[name] < views {
			shown[i] = fmt.Sprintf("%s（%d 个视图）", name, counts[name])
		}
	}
	fmt.Fprintf(b, "  %s  %s", label, strings.Join(shown, "、"))
	if len(names) > len(shown) {
		fmt.Fprintf(b, " 等 %d 项", len(names))
	}
	b.WriteByte('\n')
}

func appendInspectionDetail(b *strings.Builder, z zoneInspection) {
	fmt.Fprintf(b, "\n    区域 %s", consoleText(z.Zone.AbsoluteName))
	for _, r := range z.Records {
		v, k := recordValue(r)
		fmt.Fprintf(b, "\n      记录  %s %s %s", consoleText(r.AbsoluteName), consoleText(k), v)
	}
	for _, r := range z.Roles {
		fmt.Fprintf(b, "\n      部署角色  %s（ID %d）", consoleText(string(r.Type)), r.ID)
	}
	for _, opt := range z.Options {
		raw, err := json.Marshal(opt.Value)
		if err == nil {
			fmt.Fprintf(b, "\n      区域选项  %s  %s", consoleText(opt.Name), raw)
		}
	}
	for _, child := range z.Children {
		appendInspectionDetail(b, child)
	}
}
