package cli

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/gatework/bam-cli/internal/config"
)

const defaultForwardProfile = "local"

func forwardCommand(o *options) *cobra.Command {
	p := preset{forward: true}
	cmd := forwardSetCommand(o, &p, "forward")
	o.dnsFlags(cmd, false, true)
	return cmd
}

func forwardSetCommand(o *options, p *preset, use string) *cobra.Command {
	var file string
	var legacyReplace, noFollowCNAME bool
	followCNAME := true
	cmd := &cobra.Command{Use: use + " <fqdn>...", Short: "为一个或多个域名配置 DNS 转发"}
	cmd.RunE = func(cmd *cobra.Command, args []string) (err error) {
		names, err := domainInputs(args, file)
		if err != nil {
			return err
		}
		single := file == "" && len(names) == 1
		if single {
			if _, err := domain(names[0], false); err != nil {
				return err
			}
		}
		settings, _, err := load(cmd, o)
		if err != nil {
			return err
		}
		plan, err := p.forwardPlan(settings.DNS, o.scope)
		if err != nil {
			return err
		}
		plan.replace = p.replace || legacyReplace
		o.forwardOutput = newForwardOutput(cmd, o, plan.profile)
		defer o.forwardOutput.clear()
		connection := commandSession{settings: settings, forward: true}
		defer func() { err = errors.Join(err, connection.close(cmd.Context())) }()
		tasks := domainTasks("forward", names)
		for i := range tasks {
			tasks[i].Force = plan.replace
		}
		if plan.profile == "global" && followCNAME && !noFollowCNAME {
			o.forwardOutput.stage("检查 CNAME")
			tasks, err = discoverForwardTasks(cmd, &connection, tasks)
			if err != nil {
				return err
			}
		}
		return runForwardTasks(cmd, o, &connection, plan, tasks, single)
	}
	cmd.Long = "按转发方案配置域名。默认使用国内转发，优先选择 production 视图组，未配置该组时使用 dns.default_view。批量写入完成后合并提交 DNS 部署。强制重建会删除精确匹配的区域及其内容，建议先预检。"
	cmd.Example = helpExamples(
		helpExample{"bam forward app.example.com", "配置国内转发"},
		helpExample{"bam forward app.example.com api.example.com --profile global", "批量配置国际转发"},
		helpExample{"bam forward --file domains.txt --force --dry-run", "预检批量强制重建"},
	)
	flags := cmd.Flags()
	flags.BoolVar(&o.detail, "detail", false, "显示逐视图变更和部署任务明细")
	flags.StringVarP(&file, "file", "f", "", "从文本文件读取域名，每行一个，支持空行和 # 注释")
	flags.StringVar(&p.profile, "profile", "", "转发方案，默认为国内（local），国际使用 global")
	flags.BoolVar(&followCNAME, "follow-cname", true, "国际转发时递归追踪 CNAME；用 --follow-cname=false 关闭")
	flags.BoolVar(&noFollowCNAME, "no-follow-cname", false, "关闭本次国际转发的 CNAME 追踪")
	cmd.MarkFlagsMutuallyExclusive("follow-cname", "no-follow-cname")
	flags.BoolVar(&p.replace, "force", false, "删除精确匹配的 DNS 区域及其内容，再按转发方案重建")
	if use == "set" {
		flags.BoolVar(&legacyReplace, "replace-zone", false, "删除并重建精确匹配的整个 DNS 区域")
	}
	o.writeFlags(cmd)
	return cmd
}

func (p preset) forwardPlan(settings config.DNS, scope dnsScope) (preset, error) {
	views, err := scope.resolve(settings, productionViews)
	if err != nil {
		return preset{}, err
	}
	if p.profile == "" {
		p.profile = defaultForwardProfile
	}
	if _, ok := settings.ForwardProfiles[p.profile]; !ok {
		return preset{}, invalid("找不到指定的转发方案，请核对 --profile 和配置中的 dns.forward_profiles")
	}
	p.views = views.ids
	return p, nil
}

func runForwardTasks(cmd *cobra.Command, o *options, connection *commandSession, plan preset, tasks []domainTask, single bool) error {
	o.forwardOutput.stage("核对视图")
	if single && len(tasks) == 1 {
		return runSingleForward(cmd, o, connection, plan, tasks[0])
	}
	return runForwardGroup(cmd, o, connection, plan, tasks)
}

func runSingleForward(cmd *cobra.Command, o *options, connection *commandSession, plan preset, task domainTask) error {
	return connection.run(cmd.Context(), func(api *session) error {
		o.forwardOutput.metadata = api.forward
		opts := *o
		row := domainTaskResult{Name: task.Name}
		opts.capture = func(v any) { row.Result = v }
		err := plan.set(cmd, &opts, api, row.Name)
		if row.Result == nil {
			return err
		}
		if o.json {
			return errors.Join(emit(cmd, o, row.Result), err)
		}
		row.State = taskState(row.Result, err)
		row.Error = ""
		if err != nil {
			row.Error = displayError(err)
		}
		o.forwardOutput.clear()
		return o.forwardOutput.report(cmd, []domainTaskResult{row}, o.detail, err)
	})
}
