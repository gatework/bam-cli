package cli

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/gatework/bam/dns"
)

// recordPreview uses the values the planner actually read and retained in each view.
type recordPreview struct {
	record      *dnsRecordSummary
	replace     bool
	explicitTTL bool
	views       []*recordViewPreview
}

type recordViewPreview struct {
	viewID, zoneID        int64
	viewName, zoneName    string
	before, after         previewValues
	ipv6                  []netip.Addr
	effects               []string
	hostID                int64
	hostTTL               string
	oldTargetID, targetID int64
	relink                bool
	unknownTarget         bool
}

type previewValue struct {
	value, ttl string
	id         int64
	address    netip.Addr
}

type previewValues []previewValue

func (p *recordPreview) addView(view dns.View) *recordViewPreview {
	if p == nil {
		return nil
	}
	entry := &recordViewPreview{viewID: view.ID, viewName: view.Name}
	p.views = append(p.views, entry)
	return entry
}

func (v *recordViewPreview) inZone(zone dns.Zone) {
	if v != nil {
		v.zoneID, v.zoneName = zone.ID, zone.AbsoluteName
	}
}

func (values previewValues) with(value string, ttl *int64, id int64) previewValues {
	addr, _ := netip.ParseAddr(value)
	return append(values, previewValue{value: value, ttl: previewTTL(ttl), id: id, address: addr})
}

func previewTTL(ttl *int64) string {
	if ttl == nil {
		return "继承"
	}
	return strconv.FormatInt(*ttl, 10) + " 秒"
}

func (v *recordViewPreview) host(id int64, before, after []netip.Addr, oldTTL, newTTL *int64) {
	v.hostID, v.hostTTL = id, previewTTL(oldTTL)
	for _, addr := range before {
		if addr.Is4() {
			v.before = v.before.with(addr.String(), oldTTL, id)
		} else {
			v.ipv6 = append(v.ipv6, addr)
		}
	}
	for _, addr := range after {
		if addr.Is4() {
			v.after = v.after.with(addr.String(), newTTL, id)
		}
	}
}

func (v *recordViewPreview) alias(old *dns.Record, linked dns.RecordTarget, wanted string, ttl *int64, sameTarget bool) {
	if v == nil {
		return
	}
	var id int64
	if old != nil {
		id = old.ID
		current := recordTarget(linked)
		if linked.AbsoluteName == "" && sameTarget {
			// The target lookup verified this ID at the requested name.
			current = wanted
		}
		v.oldTargetID, v.relink = linked.ID, !sameTarget
		v.unknownTarget = linked.ID <= 0 && linked.AbsoluteName == ""
		v.before = v.before.with(current, old.TTL, id)
	}
	v.after = v.after.with(wanted, ttl, id)
}

func (v *recordViewPreview) zoneEffects(zone dns.Zone, created bool, old []zoneRole, changes []step) {
	if created {
		v.effects = append(v.effects, "新建独立权威区域  "+consoleText(zone.AbsoluteName))
	}
	for _, change := range changes {
		var before, after string
		for _, role := range old {
			if change.ObjectID > 0 && role.ID == change.ObjectID {
				before = previewRole(role.Type, role.Interfaces)
				break
			}
		}
		if spec, ok := change.Detail.(dns.RoleSpec); ok {
			after = previewRole(spec.RoleType, spec.Interfaces)
		}
		value := before + after
		if before != "" && after != "" {
			value = before + " → " + after
		}
		v.effects = append(v.effects, actionLabel(change.Action)+"  "+value)
	}
}

func previewRole(kind dns.RoleType, interfaces []dns.RoleInterface) string {
	name := string(kind)
	switch kind { //nolint:exhaustive // Other roles can be shown with their BAM name.
	case dns.RolePrimary:
		name = "主角色"
	case dns.RoleSecondary:
		name = "辅助角色"
	}
	return fmt.Sprintf("%s（接口 ID %d）", name, interfaces[0].ID)
}

func (v *recordViewPreview) sort() {
	sortValues := func(values previewValues) {
		slices.SortFunc(values, func(a, b previewValue) int {
			return cmp.Or(a.address.Compare(b.address), strings.Compare(a.value, b.value), strings.Compare(a.ttl, b.ttl), cmp.Compare(a.id, b.id))
		})
	}
	sortValues(v.before)
	sortValues(v.after)
	slices.SortFunc(v.ipv6, netip.Addr.Compare)
}

func (v *recordViewPreview) sameChange(other *recordViewPreview) bool {
	equal := func(a, b previewValue) bool { return sameName(a.value, b.value) && a.ttl == b.ttl }
	if v.unknownTarget || other.unknownTarget {
		return false
	}
	if v.relinksSameName() && (v.oldTargetID != other.oldTargetID || v.targetID != other.targetID) {
		return false
	}
	return slices.EqualFunc(v.before, other.before, equal) && slices.EqualFunc(v.after, other.after, equal) &&
		(v.hostID > 0) == (other.hostID > 0) && slices.Equal(v.ipv6, other.ipv6) &&
		slices.Equal(v.effects, other.effects) && v.relink == other.relink &&
		(len(v.before) > 0 || v.currentTTL() == other.currentTTL()) && sameName(v.zoneName, other.zoneName)
}

func (v *recordViewPreview) relinksSameName() bool {
	return v.relink && len(v.before) == 1 && len(v.after) == 1 && sameName(v.before[0].value, v.after[0].value)
}

func (values previewValues) describe(withIDs bool) string {
	if len(values) == 0 {
		return "未配置"
	}
	text := make([]string, 0, len(values))
	for _, item := range values {
		value := item.value
		if withIDs && item.id > 0 {
			value += fmt.Sprintf("（记录 ID %d）", item.id)
		}
		text = append(text, value)
	}
	return strings.Join(text, "、")
}

func (values previewValues) ttlLabel() string {
	if len(values) == 0 {
		return "未配置"
	}
	first := values[0].ttl
	if !slices.ContainsFunc(values, func(v previewValue) bool { return v.ttl != first }) {
		return first
	}
	labels := make([]string, 0, len(values))
	for _, item := range values {
		labels = append(labels, item.value+"="+item.ttl)
	}
	return strings.Join(slices.Compact(labels), "、")
}

func (v *recordViewPreview) currentTTL() string {
	if len(v.before) == 0 && v.hostID > 0 {
		return v.hostTTL
	}
	return v.before.ttlLabel()
}

func (v *recordViewPreview) label() string {
	return dnsViewLabel(v.viewID, v.viewName)
}
