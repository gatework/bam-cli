package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

type clientMatch struct {
	OptionID int64    `json:"option_id"`
	ServerID int64    `json:"server_id,omitempty"`
	Entries  []string `json:"entries"`
}

func (q *domainQuery) viewClientMatches(ctx context.Context, viewID int64, full bool) ([]clientMatch, error) {
	query := bam.ListOptions{Where: bam.Match("name", "match-clients")}
	if !full {
		query.Fields = []string{"id", "type", "name"}
	}
	collection := bam.ChildCollection[dns.Option](q.api.client, "views", viewID, "deploymentOptions")
	options, err := collect(collection.All(ctx, query))
	if err != nil {
		return nil, err
	}
	var matches []clientMatch
	for _, option := range options {
		if option.Type != "DNSOption" || option.Name != "match-clients" {
			continue
		}
		match := clientMatch{OptionID: option.ID}
		if option.ServerScope != nil {
			match.ServerID = option.ServerScope.ID
		}
		if full {
			if err := option.Value.Decode(&match.Entries); err != nil {
				return matches, fmt.Errorf("客户端匹配选项 %d 的规则无法读取：%w", option.ID, err)
			}
		}
		matches = append(matches, match)
	}
	return matches, nil
}

func (r domainLookup) appendClientMatches(report *strings.Builder, showRules bool) {
	if showRules {
		for _, match := range r.ClientMatches {
			fmt.Fprintf(report, "  客户端匹配  %s", r.viewLabel())
			if match.ServerID > 0 {
				fmt.Fprintf(report, " · 服务器 ID %d", match.ServerID)
			}
			fmt.Fprintf(report, " · 选项 ID %d · %d 条（按配置顺序）\n", match.OptionID, len(match.Entries))
			for i, entry := range match.Entries {
				fmt.Fprintf(report, "    %d. %s\n", i+1, consoleText(entry))
			}
		}
	}
	if r.ClientMatchError != "" {
		fmt.Fprintf(report, "  客户端匹配未查全  %s · %s\n", r.viewLabel(), consoleText(r.ClientMatchError))
	}
}
