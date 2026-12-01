package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/bam-cli/internal/config"
)

const productionViews = "production"

type dnsScope struct {
	view  int64
	group string
}

type selectedViews struct {
	ids     []int64
	grouped bool
}

func (o *options) dnsFlags(cmd *cobra.Command, inherited, group bool) {
	flags := cmd.Flags()
	if inherited {
		flags = cmd.PersistentFlags()
	}
	flags.Int64Var(&o.scope.view, "view", 0, "指定一个 DNS 视图 ID，必须为正整数")
	if group {
		flags.StringVar(&o.scope.group, "view-group", "", "指定 dns.view_groups 中已配置的视图组名称")
		cmd.MarkFlagsMutuallyExclusive("view", "view-group")
	}
}

func (s dnsScope) validate(hasView, hasGroup bool) error {
	switch {
	case hasView && hasGroup:
		return invalid("视图 ID 和视图组只能选择一项")
	case hasView && s.view <= 0:
		return invalid("DNS 视图 ID 必须是正整数")
	case hasGroup && strings.TrimSpace(s.group) == "":
		return invalid("DNS 视图组名称不能为空")
	}
	return nil
}

func (s dnsScope) resolve(settings config.DNS, fallbackGroup string) (selectedViews, error) {
	if s.view > 0 {
		return selectedViews{ids: []int64{s.view}}, nil
	}
	if s.group == "" && len(settings.ViewGroups[fallbackGroup]) > 0 {
		s.group = fallbackGroup
	}
	if s.group != "" {
		ids := settings.ViewGroups[s.group]
		if len(ids) == 0 {
			return selectedViews{}, invalid(fmt.Sprintf("dns.view_groups 中找不到视图组 %q", s.group))
		}
		return selectedViews{ids: ids, grouped: true}, nil
	}
	if settings.DefaultView <= 0 {
		return selectedViews{}, invalid("请用 --view 指定视图 ID，或配置 dns.default_view")
	}
	return selectedViews{ids: []int64{settings.DefaultView}}, nil
}

func (o *options) dnsOperation(fallbackGroup string, run func(*cobra.Command, []string, *session, selectedViews) error) commandFunc {
	return func(cmd *cobra.Command, args []string) error {
		settings, _, err := load(cmd, o)
		if err != nil {
			return err
		}
		views, scopeErr := o.scope.resolve(settings.DNS, fallbackGroup)
		if scopeErr != nil && o.scope.group != "" {
			return scopeErr
		}
		return withSession(cmd, settings, func(api *session) error {
			// With no explicit scope, report credential errors before a missing default view.
			if scopeErr != nil {
				return scopeErr
			}
			return run(cmd, args, api, views)
		})
	}
}
