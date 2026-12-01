package cli

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dhcp"
	"github.com/gatework/bam/ipam"
)

type poolReport struct {
	scope      dhcpScope
	input      poolRequest
	current    poolStatus
	targets    []deploymentTarget
	configPath string
}

func (p poolReport) appendPreview(out *strings.Builder, steps []step, detail bool) {
	fmt.Fprintf(out, "%s · DHCP 地址池变更预览", p.scope.cidr)
	if detail && p.current.Network.ID > 0 {
		fmt.Fprintf(out, "（网段 ID %d）", p.current.Network.ID)
	}
	out.WriteByte('\n')
	if len(steps) == 0 {
		out.WriteString("  配置已一致，无需写入。\n")
		if !detail {
			return
		}
	}

	gateway := poolField{label: "网段网关", before: "未配置"}
	if current := p.current.Network.Gateway; current != nil && current.IsValid() {
		gateway.before = current.String()
	}
	routers := p.optionField("DHCP 下发网关（网段 Option 3）", 3)
	dns := p.optionField("DHCP 下发 DNS（网段 Option 6）", 6)
	var rangeChange step
	for _, s := range steps {
		switch v := s.Detail.(type) {
		case netip.Prefix:
			fmt.Fprintf(out, "  新建地址块  %s\n", v)
		case ipam.NetworkSpec:
			fmt.Fprintf(out, "  新建网段  %s", v.Range)
			if detail && p.scope.id > 0 {
				fmt.Fprintf(out, "（上级地址块 ID %d）", p.scope.id)
			}
			out.WriteByte('\n')
			if v.Gateway != nil {
				gateway.after = v.Gateway.String()
				gateway.defaulted = p.input.gateway == ""
			}
		case netip.Addr:
			gateway.after = v.String()
		case poolRoleBinding:
			fmt.Fprintf(out, "  %s  %s\n", actionLabel(s.Action), v.describe())
		case dhcp.ClientOptionSpec:
			switch v.Code {
			case 3:
				routers.after = poolOptionValue(v.Value)
				routers.defaulted = p.input.gateway == ""
			case 6:
				dns.after = poolOptionValue(v.Value)
				dns.defaulted = p.input.dns == nil
			}
		case string:
			rangeChange = s
		}
	}
	p.appendRanges(out, rangeChange, detail)
	gateway.append(out, detail)
	routers.append(out, detail)
	dns.append(out, detail)
	if detail && len(steps) != 0 {
		out.WriteString("  执行步骤\n")
		appendPreviewSteps(out, steps)
	}
}

type poolField struct {
	label, before, after string
	id                   int64
	defaulted            bool
}

func (f poolField) append(out *strings.Builder, detail bool) {
	if f.after == "" && !detail {
		return
	}
	fmt.Fprintf(out, "  %s", f.label)
	if detail && f.id > 0 {
		fmt.Fprintf(out, "（ID %d）", f.id)
	}
	fmt.Fprintf(out, "  %s → %s", f.before, cmp.Or(f.after, f.before))
	if f.defaulted {
		out.WriteString("（默认）")
	}
	out.WriteByte('\n')
}

func (p poolReport) optionField(label string, code uint8) poolField {
	field := poolField{label: label}
	option, err := localPoolOption(p.current.Options, code)
	switch {
	case errors.Is(err, bam.ErrNotFound):
		field.before = "网段未单独配置"
	case err != nil:
		field.before = "网段存在多个同类选项"
	default:
		field.id = option.ID
		field.before = poolOptionValue(option.Value)
	}
	return field
}

func poolOptionValue(value bam.Value) string {
	var values []netip.Addr
	if err := value.Decode(&values); err != nil || values == nil {
		return "BAM 选项值无法识别"
	}
	if len(values) == 0 {
		return "空列表"
	}
	addresses := make([]string, len(values))
	for i, addr := range values {
		if !addr.Is4() {
			return "BAM 选项值无法识别"
		}
		addresses[i] = addr.String()
	}
	return strings.Join(addresses, "、")
}

func (p poolReport) appendRanges(out *strings.Builder, change step, detail bool) {
	after, _ := change.Detail.(string)
	if change.Action == "create_range" {
		poolField{label: "新建地址池范围", before: "未创建", after: after, defaulted: p.input.start == ""}.append(out, detail)
		return
	}
	if after == "" && !detail {
		return
	}
	for _, entry := range p.current.Ranges {
		if p.input.rangeID > 0 && entry.ID != p.input.rangeID || change.ObjectID > 0 && entry.ID != change.ObjectID {
			continue
		}
		before := "BAM 范围无法识别"
		if current, err := parsePoolRange(entry.Range); err == nil {
			before = current.String()
		}
		// An idempotent add with explicit endpoints selected exactly this range.
		if !p.input.update && p.input.start != "" && before != p.input.start+"-"+p.input.end {
			continue
		}
		label := "地址池范围"
		if detail || len(p.current.Ranges) > 1 || p.input.rangeID > 0 {
			label = fmt.Sprintf("地址池 ID %d 范围", entry.ID)
		}
		poolField{label: label, before: before, after: after}.append(out, detail)
	}
}
