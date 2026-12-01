package cli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

func (p *recordPreview) appendPreview(out *strings.Builder, steps []step, detail bool) {
	title := "A 记录补充"
	switch {
	case p.record.kind == "CNAME":
		title = "CNAME 记录设置"
	case p.replace:
		title = "A 记录替换"
	}
	fmt.Fprintf(out, "%s · %s预览 · %d 个视图", p.record.name, title, len(p.views))
	if !detail && len(p.views) == 1 {
		fmt.Fprintf(out, " · %s", p.views[0].label())
	}
	out.WriteByte('\n')
	byView := make(map[int64][]step, len(p.views))
	for _, s := range steps {
		byView[s.ViewID] = append(byView[s.ViewID], s)
	}
	for _, v := range p.views {
		v.sort()
		if detail {
			p.appendViewDetail(out, v, byView[v.viewID])
		}
	}
	if !detail {
		p.appendGroups(out, byView)
	}
}

func (p *recordPreview) appendGroups(out *strings.Builder, steps map[int64][]step) {
	type viewGroup struct {
		sample *recordViewPreview
		labels []string
	}
	var groups []viewGroup
	var unchanged []string
	for _, view := range p.views {
		if len(steps[view.viewID]) == 0 {
			unchanged = append(unchanged, view.label())
			continue
		}
		i := slices.IndexFunc(groups, func(group viewGroup) bool { return view.sameChange(group.sample) })
		if i < 0 {
			groups = append(groups, viewGroup{sample: view})
			i = len(groups) - 1
		}
		groups[i].labels = append(groups[i].labels, view.label())
	}
	for _, group := range groups {
		if len(group.labels) != len(p.views) {
			fmt.Fprintf(out, "视图  %s\n", strings.Join(group.labels, "、"))
		}
		p.appendDiff(out, group.sample)
	}
	if len(unchanged) > 0 {
		fmt.Fprintf(out, "  配置已一致  %d 个视图", len(unchanged))
		if len(unchanged) != len(p.views) {
			fmt.Fprintf(out, " · %s", strings.Join(unchanged, "、"))
		}
		out.WriteByte('\n')
	}
}

func (p *recordPreview) appendDiff(out *strings.Builder, v *recordViewPreview) {
	if p.record.kind == "A" {
		v.appendAddresses(out)
	} else if len(v.before) == 0 || v.relink {
		if v.relinksSameName() {
			fmt.Fprintf(out, "  重新关联 CNAME  %s · 目标记录 ID %s\n", v.after[0].value, v.targetIDs())
		} else {
			fmt.Fprintf(out, "  CNAME  %s → %s\n", v.before.describe(false), v.after.describe(false))
		}
	}
	oldTTL, newTTL := v.currentTTL(), v.after.ttlLabel()
	if oldTTL != newTTL && (len(v.before) != 0 || v.hostID > 0 || p.explicitTTL) {
		fmt.Fprintf(out, "  TTL  %s → %s\n", oldTTL, newTTL)
	}
	for _, effect := range v.effects {
		fmt.Fprintf(out, "  %s\n", effect)
	}
}

func (values previewValues) counts() map[string]int {
	counts := make(map[string]int, len(values))
	for _, item := range values {
		counts[item.value]++
	}
	return counts
}

func (v *recordViewPreview) appendAddresses(out *strings.Builder) {
	before, after := v.before.counts(), v.after.counts()
	var removed, added, duplicates []string
	for i, item := range v.after {
		if before[item.value] == 0 && (i == 0 || item.value != v.after[i-1].value) {
			added = append(added, item.value)
		}
	}
	for _, item := range v.before {
		switch n := before[item.value]; {
		case n == 0:
			continue
		case after[item.value] == 0:
			value := item.value
			if n > 1 && v.hostID == 0 {
				value = fmt.Sprintf("%s（%d 条记录）", value, n)
			}
			removed = append(removed, value)
		case n > after[item.value]:
			duplicates = append(duplicates, fmt.Sprintf("%s（保留该地址，清理 %d 条）", item.value, n-after[item.value]))
		}
		delete(before, item.value)
	}
	if len(removed) > 0 {
		fmt.Fprintf(out, "  移除  %s\n", strings.Join(removed, "、"))
	}
	if len(added) > 0 {
		fmt.Fprintf(out, "  新增  %s\n", strings.Join(added, "、"))
	}
	if len(duplicates) > 0 {
		fmt.Fprintf(out, "  清理重复记录  %s\n", strings.Join(duplicates, "、"))
	}
}

func (p *recordPreview) appendViewDetail(out *strings.Builder, v *recordViewPreview, steps []step) {
	fmt.Fprintf(out, "视图  %s\n", v.label())
	if v.zoneID > 0 {
		fmt.Fprintf(out, "  区域  %s（ID %d）\n", consoleText(v.zoneName), v.zoneID)
	}
	fmt.Fprintf(out, "  当前 %s  %s\n", p.record.kind, v.before.describe(true))
	fmt.Fprintf(out, "  计划 %s  %s\n", p.record.kind, v.after.describe(false))
	oldTTL, newTTL := v.currentTTL(), v.after.ttlLabel()
	if oldTTL == newTTL {
		fmt.Fprintf(out, "  TTL  %s\n", newTTL)
	} else {
		fmt.Fprintf(out, "  TTL  %s → %s\n", oldTTL, newTTL)
	}
	if v.hostID > 0 && len(v.before) == 0 {
		fmt.Fprintf(out, "  Host 记录 ID %d\n", v.hostID)
	}
	if len(v.ipv6) > 0 {
		addresses := make([]string, 0, len(v.ipv6))
		for _, addr := range v.ipv6 {
			addresses = append(addresses, addr.String())
		}
		fmt.Fprintf(out, "  保留 AAAA  %s\n", strings.Join(addresses, "、"))
	}
	if v.oldTargetID > 0 || v.targetID > 0 {
		fmt.Fprintf(out, "  目标记录 ID  %s\n", v.targetIDs())
	}
	for _, effect := range v.effects {
		fmt.Fprintf(out, "  %s\n", effect)
	}
	if len(steps) == 0 {
		out.WriteString("  配置已一致\n")
		return
	}
	out.WriteString("  执行步骤\n")
	appendPreviewSteps(out, steps)
}

func (v *recordViewPreview) targetIDs() string {
	oldID, newID := "未提供", "待创建"
	if v.oldTargetID > 0 {
		oldID = strconv.FormatInt(v.oldTargetID, 10)
	}
	if v.targetID > 0 {
		newID = strconv.FormatInt(v.targetID, 10)
	}
	if oldID == newID {
		return newID
	}
	return oldID + " → " + newID
}
