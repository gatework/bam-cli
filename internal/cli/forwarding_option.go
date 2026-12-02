package cli

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

type forwardingScope struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
}

type forwardingOption struct {
	Source        forwardingScope `json:"source"`
	Addresses     []netip.Addr    `json:"addresses,omitempty"`
	BlockChildren bool            `json:"disable_for_child_zones,omitempty"`
	ServerID      int64           `json:"server_id,omitempty"`
}

type dnsOptionDocument struct {
	dns.Option
	Links parentLinks `json:"_links"`
}

func (q *domainQuery) lookupForwardingOptions(ctx context.Context, zone dns.Zone, view int64) ([]forwardingOption, error) {
	scopes := []forwardingScope{
		{Kind: "zones", ID: zone.ID},
		{Kind: "views", ID: view},
		{Kind: "configurations", ID: q.api.settings.BAM.ConfigurationID},
	}
	for _, scope := range scopes {
		if scope.ID == 0 {
			continue
		}
		rows, err := q.fetchForwardingOptions(ctx, scope, view)
		if err != nil {
			return nil, err
		}
		if len(rows) != 0 {
			return rows, nil
		}
	}
	return nil, nil
}

func (q *domainQuery) deploymentOptions(ctx context.Context, scope forwardingScope) ([]dnsOptionDocument, error) {
	if cached, ok := q.options[scope]; ok {
		return cached.rows, cached.err
	}
	options := bam.ChildCollection[dnsOptionDocument](q.api.client, scope.Kind, scope.ID, "deploymentOptions")
	rows, err := collect(options.All(ctx, bam.ListOptions{Where: bam.Match("name", "forwarding")}))
	q.options[scope] = optionRead{rows: rows, err: err}
	return rows, err
}

type optionRead struct {
	rows []dnsOptionDocument
	err  error
}

func (q *domainQuery) fetchForwardingOptions(ctx context.Context, scope forwardingScope, view int64) ([]forwardingOption, error) {
	options, err := q.deploymentOptions(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("读取 DNS 转发选项失败：%w", err)
	}
	var found []forwardingOption
	for _, option := range options {
		if option.Type != "DNSOption" || option.Name != "forwarding" {
			continue
		}
		source, err := option.source(q.api, scope, view)
		if err != nil {
			return nil, err
		}
		decoded, err := decodeForwardingOption(option, source)
		if err != nil {
			return nil, err
		}
		found = append(found, decoded)
	}
	return found, nil
}

func decodeForwardingOption(option dnsOptionDocument, source forwardingScope) (forwardingOption, error) {
	result := forwardingOption{Source: source}
	if option.ServerScope != nil {
		result.ServerID = option.ServerScope.ID
	}
	var values []string
	if err := option.Value.Decode(&values); err != nil || len(values) == 0 {
		return result, fmt.Errorf("DNS 转发选项 %d 的值无法识别", option.ID)
	}
	switch values[0] {
	case "yes":
		result.BlockChildren = true
	case "no":
	default:
		return result, fmt.Errorf("DNS 转发选项 %d 的继承标志无法识别", option.ID)
	}
	for _, value := range values[1:] {
		addr, err := netip.ParseAddr(value)
		if err != nil {
			return result, fmt.Errorf("DNS 转发选项 %d 包含无法识别的地址", option.ID)
		}
		result.Addresses = append(result.Addresses, addr.Unmap())
	}
	return result, nil
}

func (option dnsOptionDocument) source(api *session, scope forwardingScope, view int64) (forwardingScope, error) {
	configuration := api.settings.BAM.ConfigurationID
	if option.Configuration.ID != 0 && option.Configuration.ID != configuration {
		return forwardingScope{}, fmt.Errorf("DNS 选项 ID %d 属于其他 BAM 配置", option.ID)
	}
	if option.Links.Up == nil {
		return scope, nil
	}
	kind, id, err := api.parentResource(option.Links.Up)
	if err != nil {
		return forwardingScope{}, fmt.Errorf("DNS 选项 ID %d 的来源无法确认：%w", option.ID, err)
	}
	if kind == "zones" && scope.Kind == "zones" || kind == "views" && view == id && scope.Kind != "configurations" ||
		kind == "configurations" && id == configuration {
		return forwardingScope{Kind: kind, ID: id}, nil
	}
	return forwardingScope{}, fmt.Errorf("DNS 选项 ID %d 的来源与所选视图或配置不符", option.ID)
}

func (r domainLookup) appendForwardingOptions(report *strings.Builder) {
	for _, option := range r.ForwardingOptions {
		switch source := option.Source; {
		case source.Kind == "views" && source.ID == r.ViewID:
			fmt.Fprintf(report, "  选项来源  视图 %s\n", r.viewLabel())
		case source.Kind == "zones" && source.ID == r.ZoneID:
			fmt.Fprintf(report, "  选项来源  区域 %s（ID %d）\n", consoleText(r.Zone), source.ID)
		case source.Kind == "zones":
			fmt.Fprintf(report, "  选项来源  上级区域（ID %d）\n", source.ID)
		case source.Kind == "configurations":
			fmt.Fprintf(report, "  选项来源  BAM 配置（ID %d）\n", source.ID)
		}
		if option.ServerID > 0 {
			fmt.Fprintf(report, "  适用服务器  ID %d\n", option.ServerID)
		}
		if option.BlockChildren {
			report.WriteString("  子区域转发  禁用\n")
		}
		var addresses []string
		for _, addr := range option.Addresses {
			label := addr.String()
			if addr.IsLoopback() {
				label += "（本机回环）"
			}
			addresses = append(addresses, label)
		}
		if len(addresses) > 0 {
			fmt.Fprintf(report, "  转发选项地址  %s\n", strings.Join(addresses, "、"))
		}
	}
}
